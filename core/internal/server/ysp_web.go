package server

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

const (
	yspWebHost       = "https://www.yangshipin.cn"
	yspWebPlayerURL  = "https://player-api.yangshipin.cn/v1/player/"
	yspWebOpenToken  = "https://h5access.yangshipin.cn/web/open/token"
	yspWebKeygenURL  = "https://s.yangshipin.cn/CCTVVideo/cctvh5-openapicore/keygen_bg.wasm"
	yspWebAppID      = "519748109"
	yspWebPlatform   = "5910204"
	yspWebAppVersion = "V1.0.0"
	yspWebAuthSalt   = "n@7QKk%YeSjfw%22"
	yspWebReqSalt    = "0f$IVHi9Qno?G"
	yspWebMaxWASM    = 100 << 10
	yspWebWASMCache  = 24 * time.Hour
	yspWebUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/148.0.0.0 Safari/537.36"
	yspWebTicketKey  = "6a70e9ac007ccc384c28a88dfd2211decb66494bca83bd6178f85732b2eacc9594e4e5ab720ec3a43e87b3c72b86192ff0dfea8fa8f47794d8792668438c"
)

var (
	yspWebAESKey = mustYSPHex("48e5918a74ae21c972b90cce8af6c8be")
	yspWebAESIV  = mustYSPHex("9a7e7d23610266b1d9fbf98581384d92")
)

func (r *yspResolver) resolveWeb(ctx context.Context, pid, cnlid string) (yspStream, error) {
	return r.resolveWebDefinition(ctx, pid, cnlid, "fhd")
}

func (r *yspResolver) resolveWebDefinition(ctx context.Context, pid, cnlid, definition string) (yspStream, error) {
	if !yspChannelIDPattern.MatchString(pid) || !yspChannelIDPattern.MatchString(cnlid) {
		return yspStream{}, errors.New("invalid Yangshipin channel id")
	}
	if !validYSPWebDefinition(definition) {
		return yspStream{}, errors.New("invalid Yangshipin web definition")
	}
	wasmBytes, err := r.yspWebKeygen(ctx)
	if err != nil {
		return yspStream{}, err
	}
	client, err := newYSPWebClient(r.client)
	if err != nil {
		return yspStream{}, err
	}
	defer client.CloseIdleConnections()

	guidSuffix, err := yspRandomText(11)
	if err != nil {
		return yspStream{}, errors.New("Yangshipin web playback initialization failed")
	}
	guid := strconv.FormatInt(time.Now().UnixMilli(), 36) + "_" + guidSuffix
	cookies := []*http.Cookie{
		{Name: "guid", Value: guid, Domain: ".yangshipin.cn", Path: "/"},
		{Name: "versionName", Value: "99.99.99", Domain: ".yangshipin.cn", Path: "/"},
		{Name: "versionCode", Value: "999999", Domain: ".yangshipin.cn", Path: "/"},
		{Name: "vplatform", Value: "109", Domain: ".yangshipin.cn", Path: "/"},
		{Name: "platformVersion", Value: "Chrome", Domain: ".yangshipin.cn", Path: "/"},
		{Name: "deviceModel", Value: "148", Domain: ".yangshipin.cn", Path: "/"},
		{Name: "newLogin", Value: "1", Domain: ".yangshipin.cn", Path: "/"},
		{Name: "nseqId", Value: "1", Domain: ".yangshipin.cn", Path: "/"},
	}
	client.Jar.SetCookies(mustYSPURL(yspWebHost), cookies)

	signer, err := newYSPWebSigner(ctx, wasmBytes)
	if err != nil {
		return yspStream{}, err
	}
	defer signer.close()

	authNonce, err := yspRandomText(10)
	if err != nil {
		return yspStream{}, err
	}
	authParams := map[string]string{
		"pid": pid, "guid": guid, "appid": "ysp_pc", "rand_str": authNonce,
	}
	authParams["signature"] = yspWebSignature(authParams, yspWebAuthSalt)
	authURL, _ := url.Parse(yspWebPlayerURL + "auth")
	authForm := url.Values{}
	for key, value := range authParams {
		authForm.Set(key, value)
	}
	authHeaders := yspWebHeaders()
	authHeaders.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	authPayload, err := yspWebRequest(ctx, client, http.MethodPost, authURL, authHeaders, strings.NewReader(authForm.Encode()))
	if err != nil {
		return yspStream{}, fmt.Errorf("Yangshipin web playback authorization failed: %w", err)
	}
	authData := yspMap(authPayload["data"])
	token := firstString(authData, "token")
	authTimestamp := firstString(authData, "ts")
	if yspNumber(authPayload["code"]) != 0 || token == "" || authTimestamp == "" {
		return yspStream{}, errors.New("Yangshipin web playback authorization was rejected")
	}

	nowMS := strconv.FormatInt(time.Now().UnixMilli(), 10)
	state := map[string]string{
		"guid": guid, "token": "", "input": "", "yspappid": yspWebAppID,
		"ts": nowMS, "version": "v1", "query": "object",
	}
	tokenRandom, err := signer.call("get_token_rnd", state)
	if err != nil {
		return yspStream{}, err
	}
	tokenURL, _ := url.Parse(yspWebOpenToken)
	tokenQuery := tokenURL.Query()
	tokenQuery.Set("yspappid", yspWebAppID)
	tokenQuery.Set("guid", guid)
	tokenQuery.Set("vappid", "59306155")
	tokenQuery.Set("vsecret", "b42702bf7309a179d102f3d51b1add2fda0bc7ada64cb801")
	tokenQuery.Set("raw", "1")
	tokenQuery.Set("version", "v1")
	tokenQuery.Set("ts", nowMS)
	tokenQuery.Set("rnd", tokenRandom)
	tokenURL.RawQuery = tokenQuery.Encode()
	tokenPayload, err := yspWebRequest(ctx, client, http.MethodGet, tokenURL, yspWebHeaders(), nil)
	if err != nil {
		return yspStream{}, fmt.Errorf("Yangshipin web signing authorization failed: %w", err)
	}
	openToken := firstString(yspMap(tokenPayload["data"]), "token")
	if openToken == "" {
		return yspStream{}, errors.New("Yangshipin web signing authorization was rejected")
	}

	timestamp := strconv.FormatInt((time.Now().UnixMilli()+500)/1000, 10)
	params := map[string]string{
		"cnlid": cnlid, "livepid": pid, "stream": "2", "guid": guid,
		"cKey": yspWebCKey(cnlid, timestamp, guid), "adjust": "1",
		"sphttps": "1", "platform": yspWebPlatform, "cmd": "2",
		"encryptVer": "8.1", "dtype": "1", "devid": "devid", "otype": "ojson",
		"appVer": yspWebAppVersion, "app_version": yspWebAppVersion,
		"channel": "ysp_tx", "defn": definition,
	}
	input := yspWebMD5(yspWebCanonicalQuery(params))
	requestIDSuffix, err := yspRandomText(10)
	if err != nil {
		return yspStream{}, err
	}
	requestID := "999999" + requestIDSuffix + strconv.FormatInt(time.Now().UnixMilli(), 10)
	composite := input + "-" + guid + "-1-" + requestID
	state["token"] = openToken
	state["input"] = composite
	state["ts"] = nowMS
	state["version"] = "v1"
	state["query"] = "object"
	signature, err := signer.call("get_signature", state)
	if err != nil {
		return yspStream{}, err
	}
	requestSignatureParams := make(map[string]string, len(params)+2)
	for key, value := range params {
		requestSignatureParams[key] = value
	}
	randomString, err := yspRandomText(10)
	if err != nil {
		return yspStream{}, err
	}
	requestSignatureParams["rand_str"] = randomString
	requestSignatureParams["signature"] = yspWebSignature(requestSignatureParams, yspWebReqSalt)
	requestParams := make(map[string]interface{}, len(params)+2)
	for key, value := range params {
		requestParams[key] = value
	}
	// The official page signs "adjust=1" but sends adjust as a JSON number.
	requestParams["adjust"] = 1
	requestParams["rand_str"] = randomString
	requestParams["signature"] = requestSignatureParams["signature"]

	requestBody, err := json.Marshal(requestParams)
	if err != nil {
		return yspStream{}, errors.New("Yangshipin web playback request could not be created")
	}
	playHeaders := yspWebHeaders()
	playHeaders.Set("Content-Type", "application/json;charset=UTF-8")
	playHeaders.Set("yspsdkinput", input)
	playHeaders.Set("yspsdksign", signature+"-"+composite)
	playHeaders.Set("seqId", "1")
	playHeaders.Set("request-id", requestID)
	playHeaders.Set("yspappid", yspWebAppID)
	playHeaders.Set("yspPlayerToken", token)
	playHeaders.Set("yspticket", yspWebTicket(pid, authTimestamp, guid))
	playURL, _ := url.Parse(yspWebPlayerURL + "get_live_info")
	payload, err := yspWebRequest(ctx, client, http.MethodPost, playURL, playHeaders, bytes.NewReader(requestBody))
	if err != nil {
		return yspStream{}, fmt.Errorf("Yangshipin web playback address failed: %w", err)
	}
	if yspNumber(payload["code"]) != 0 {
		return yspStream{}, fmt.Errorf("Yangshipin web playback address was rejected (code=%v, message=%q)", payload["code"], firstString(payload, "msg", "message"))
	}
	data := yspMap(payload["data"])
	if value, exists := data["iretcode"]; exists && yspNumber(value) != 0 {
		return yspStream{}, errors.New("Yangshipin web channel is unavailable")
	}
	candidates := yspWebLocationCandidates(data)
	var mediaURL string
	for _, candidate := range candidates {
		if validateYSPAppPlaybackURL(candidate) == nil {
			mediaURL = candidate
			break
		}
	}
	if mediaURL == "" {
		return yspStream{}, errors.New("Yangshipin web API did not return a usable HLS address")
	}
	if extension := yspString(data["extended_param"]); extension != "" {
		if !strings.HasPrefix(extension, "&") || strings.ContainsAny(extension, "\r\n\x00") {
			return yspStream{}, errors.New("Yangshipin web playback parameters were invalid")
		}
		if strings.Contains(mediaURL, "?") {
			mediaURL += extension
		} else {
			mediaURL += "?" + strings.TrimPrefix(extension, "&")
		}
	}
	mediaHeaders := yspWebHeaders()
	return yspStream{url: mediaURL, headers: mediaHeaders, expires: time.Now().Add(time.Minute)}, nil
}

func validYSPWebDefinition(definition string) bool {
	return definition == "fhd" || definition == "shd" || definition == "sfhd"
}

func (r *yspResolver) yspWebKeygen(ctx context.Context) ([]byte, error) {
	r.webMu.Lock()
	defer r.webMu.Unlock()
	if time.Now().Before(r.webWASMExpires) && validYSPWebWASM(r.webWASM) {
		return append([]byte(nil), r.webWASM...), nil
	}
	requestCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, yspWebKeygenURL, nil)
	if err != nil {
		return nil, errors.New("Yangshipin web signature module request could not be created")
	}
	request.Header.Set("User-Agent", yspWebUserAgent)
	response, err := r.client.Do(request)
	if err != nil {
		return nil, errors.New("Yangshipin web signature module request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Yangshipin web signature module returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, yspWebMaxWASM+1))
	if err != nil || !validYSPWebWASM(body) {
		return nil, errors.New("Yangshipin web signature module was invalid")
	}
	r.webWASM = append(r.webWASM[:0], body...)
	r.webWASMExpires = time.Now().Add(yspWebWASMCache)
	return append([]byte(nil), body...), nil
}

func validYSPWebWASM(data []byte) bool {
	return len(data) >= 20<<10 && len(data) <= yspWebMaxWASM &&
		bytes.Equal(data[:4], []byte{0x00, 0x61, 0x73, 0x6d})
}

func newYSPWebClient(base *http.Client) (*http.Client, error) {
	if base == nil {
		return nil, errors.New("Yangshipin web client is unavailable")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, errors.New("Yangshipin web cookie store could not be created")
	}
	client := *base
	client.Jar = jar
	client.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if request.URL.Scheme != "https" || !validYSPWebHost(request.URL.Hostname()) || len(via) >= 5 {
			return http.ErrUseLastResponse
		}
		return nil
	}
	return &client, nil
}

func validYSPWebHost(host string) bool {
	host = strings.ToLower(host)
	return host == "yangshipin.cn" || strings.HasSuffix(host, ".yangshipin.cn") ||
		host == "ysp.cctv.cn" || strings.HasSuffix(host, ".ysp.cctv.cn")
}

func yspWebHeaders() http.Header {
	headers := make(http.Header)
	headers.Set("Origin", yspWebHost)
	headers.Set("Referer", yspWebHost+"/")
	headers.Set("User-Agent", yspWebUserAgent)
	headers.Set("yspappid", yspWebAppID)
	headers.Set("sec-ch-ua", `"Chromium";v="148", "Not=A?Brand";v="24"`)
	headers.Set("sec-ch-ua-mobile", "?0")
	headers.Set("sec-ch-ua-platform", `"Windows"`)
	return headers
}

func yspWebRequest(ctx context.Context, client *http.Client, method string, endpoint *url.URL, headers http.Header, body io.Reader) (map[string]interface{}, error) {
	requestCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, method, endpoint.String(), body)
	if err != nil {
		return nil, errors.New("request could not be created")
	}
	request.Header = headers.Clone()
	response, err := client.Do(request)
	if err != nil {
		if requestCtx.Err() != nil {
			return nil, requestCtx.Err()
		}
		return nil, fmt.Errorf("upstream request to %s failed: %w", endpoint.Hostname(), err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("upstream returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, errors.New("upstream response was incomplete or too large")
	}
	var payload map[string]interface{}
	if json.Unmarshal(data, &payload) != nil || payload == nil {
		return nil, errors.New("upstream response was invalid")
	}
	return payload, nil
}

func yspWebLocationCandidates(data map[string]interface{}) []string {
	values := make([]string, 0, 4)
	if backup, ok := data["backurl_list"].([]interface{}); ok {
		for _, item := range backup {
			if entry := yspMap(item); entry != nil {
				values = append(values, yspString(entry["url"]))
			}
		}
	}
	values = append(values, yspString(data["playurl"]))
	return values
}

func yspWebCanonicalQuery(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	values := make([]string, 0, len(keys))
	for _, key := range keys {
		values = append(values, key+"="+params[key])
	}
	return strings.Join(values, "&")
}

func yspWebSignature(params map[string]string, salt string) string {
	return yspWebMD5(yspWebCanonicalQuery(params) + salt)
}

func yspWebMD5(value string) string {
	sum := md5.Sum([]byte(value))
	return hex.EncodeToString(sum[:])
}

func yspWebCKey(cnlid, timestamp, guid string) string {
	raw := "|" + cnlid + "|" + timestamp + "|mg3c3b04ba|" + yspWebAppVersion + "|" + guid + "|" +
		yspWebPlatform + "|https://www.yangshipin.c|mozilla/5.0 (windows nt ||Mozilla|Netscape|Win32|"
	var hash int32
	for _, value := range []byte(raw) {
		hash = int32(uint32(hash)*31 + uint32(value))
	}
	plain := []byte("|" + strconv.FormatInt(int64(hash), 10) + raw)
	block, err := aes.NewCipher(yspWebAESKey)
	if err != nil {
		return ""
	}
	padding := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(padding)}, padding)...)
	encrypted := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, yspWebAESIV).CryptBlocks(encrypted, plain)
	return "--01" + strings.ToUpper(hex.EncodeToString(encrypted))
}

func yspWebTicket(pid, timestamp, guid string) string {
	key := mustYSPHex(yspWebTicketKey)
	message := []byte(pid + "&" + timestamp + "&" + guid + "&" + yspWebAppID + "&bSCz8SqH8T")
	if len(message) > len(key) {
		return ""
	}
	for index := range message {
		message[index] ^= key[index]
	}
	return hex.EncodeToString(message)
}

func yspRandomText(length int) (string, error) {
	const alphabet = "ABCDEFGHIJKlMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	random := make([]byte, length)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	var output strings.Builder
	output.Grow(length)
	for _, value := range random {
		output.WriteByte(alphabet[int(value)%len(alphabet)])
	}
	return output.String(), nil
}

func yspNumber(value interface{}) float64 {
	switch number := value.(type) {
	case float64:
		return number
	case json.Number:
		parsed, _ := number.Float64()
		return parsed
	case string:
		parsed, _ := strconv.ParseFloat(number, 64)
		return parsed
	default:
		return math.NaN()
	}
}

type yspWebSigner struct {
	ctx      context.Context
	runtime  wazero.Runtime
	module   api.Module
	state    map[string]string
	heap     map[uint32]string
	nextHeap uint32
}

func newYSPWebSigner(ctx context.Context, wasmBytes []byte) (*yspWebSigner, error) {
	runtime := wazero.NewRuntime(ctx)
	signer := &yspWebSigner{ctx: ctx, runtime: runtime, heap: make(map[uint32]string), nextHeap: 132}
	host := runtime.NewHostModuleBuilder("wbg")
	host.NewFunctionBuilder().WithFunc(signer.get).Export("__wbg_get_9c1840f7ecd81363")
	host.NewFunctionBuilder().WithFunc(signer.stringGet).Export("__wbindgen_string_get")
	host.NewFunctionBuilder().WithFunc(signer.dropRef).Export("__wbindgen_object_drop_ref")
	if _, err := host.Instantiate(ctx); err != nil {
		_ = runtime.Close(ctx)
		return nil, errors.New("Yangshipin signature runtime could not start")
	}
	compiled, err := runtime.CompileModule(ctx, wasmBytes)
	if err != nil {
		_ = runtime.Close(ctx)
		return nil, errors.New("Yangshipin signature module could not be compiled")
	}
	module, err := runtime.InstantiateModule(ctx, compiled, wazero.NewModuleConfig())
	if err != nil {
		_ = compiled.Close(ctx)
		_ = runtime.Close(ctx)
		return nil, errors.New("Yangshipin signature module could not be initialized")
	}
	signer.module = module
	return signer, nil
}

func (s *yspWebSigner) close() {
	_ = s.module.Close(s.ctx)
	_ = s.runtime.Close(s.ctx)
}

func (s *yspWebSigner) get(_ context.Context, module api.Module, pointer, length uint32) uint32 {
	value, ok := module.Memory().Read(pointer, length)
	if !ok || !utf8.Valid(value) {
		return 0
	}
	path := string(value)
	result := ""
	const prefix = "cctvh5openapi.state."
	switch {
	case strings.HasPrefix(path, prefix):
		result = s.state[strings.TrimPrefix(path, prefix)]
	case path == "window.location.host":
		result = "www.yangshipin.cn"
	case path == "window.location.protocol":
		result = "https:"
	}
	handle := s.nextHeap
	s.nextHeap++
	s.heap[handle] = result
	return handle
}

func (s *yspWebSigner) stringGet(ctx context.Context, module api.Module, output, handle uint32) {
	value, ok := s.heap[handle]
	if !ok {
		value = ""
	}
	encoded := []byte(value)
	allocated, err := module.ExportedFunction("__wbindgen_malloc").Call(ctx, uint64(len(encoded)), 1)
	if err != nil || len(allocated) == 0 {
		return
	}
	if len(encoded) > 0 && !module.Memory().Write(uint32(allocated[0]), encoded) {
		return
	}
	var descriptor [8]byte
	binary.LittleEndian.PutUint32(descriptor[0:4], uint32(allocated[0]))
	binary.LittleEndian.PutUint32(descriptor[4:8], uint32(len(encoded)))
	module.Memory().Write(output, descriptor[:])
}

func (s *yspWebSigner) dropRef(_ context.Context, _ api.Module, handle uint32) {
	delete(s.heap, handle)
}

func (s *yspWebSigner) call(name string, state map[string]string) (string, error) {
	s.state = state
	stackFunction := s.module.ExportedFunction("__wbindgen_add_to_stack_pointer")
	function := s.module.ExportedFunction(name)
	free := s.module.ExportedFunction("__wbindgen_free")
	if stackFunction == nil || function == nil || free == nil || s.module.Memory() == nil {
		return "", errors.New("Yangshipin signature module is incomplete")
	}
	stack, err := stackFunction.Call(s.ctx, uint64(0xfffffff0))
	if err != nil || len(stack) == 0 {
		return "", errors.New("Yangshipin signature initialization failed")
	}
	stackPointer := uint32(stack[0])
	defer func() { _, _ = stackFunction.Call(s.ctx, 16) }()
	if _, err := function.Call(s.ctx, uint64(stackPointer)); err != nil {
		return "", errors.New("Yangshipin signature generation failed")
	}
	descriptor, ok := s.module.Memory().Read(stackPointer, 8)
	if !ok {
		return "", errors.New("Yangshipin signature result was invalid")
	}
	pointer := binary.LittleEndian.Uint32(descriptor[:4])
	length := binary.LittleEndian.Uint32(descriptor[4:])
	output, ok := s.module.Memory().Read(pointer, length)
	if !ok || !utf8.Valid(output) {
		return "", errors.New("Yangshipin signature result was invalid")
	}
	result := string(output)
	if pointer != 0 {
		if _, err := free.Call(s.ctx, uint64(pointer), uint64(length), 1); err != nil {
			return "", errors.New("Yangshipin signature cleanup failed")
		}
	}
	return result, nil
}

func yspMap(value interface{}) map[string]interface{} {
	result, _ := value.(map[string]interface{})
	return result
}

func mustYSPURL(value string) *url.URL {
	parsed, err := url.Parse(value)
	if err != nil {
		panic(err)
	}
	return parsed
}
