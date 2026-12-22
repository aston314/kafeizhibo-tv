package server

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
)

const (
	yspAppID     = "9f5c54c4ed0e50109b800f7e28fec205"
	yspVersion   = "1.4.1"
	yspAppName   = "央视频电视投屏助手"
	yspReportKey = "1178c84d-4818-44ff-b415-02106e87e144"
	yspPublicKey = "MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAkKeLy4ywWLSnBkwRyqYgF3HMIj05V5uuh5HjyEsZOWnu1NHu3jPQv3sr32wwQNYv5qapsNXmNgLUDHtgHZxqPQAYXltjSRc0qhcD286t62wOIHId8zXS3s1Jy4rgU4qjQWzI9rp/1sE0pMsmwTaJa4zuJ5iz8VwF8Av5oJ1k+HxY+/HLnjNlW1hmWLpuDYmkZYuAoTHa1VGeHQh9FEKI8ZcL3GTQphShUoC+Kg3P1hGUVTtCYapmzPS5lkAdwebuzwvTCfGiTErYZCnPBUSeV7BVlgjtLYIi29KvF0a8FHsJMfe/UdHcyW/RihsIYOtDQcRRpFGXyPXbVrzFJse24QIDAQAB"
)

// The TV protocol does not expose CCTV6 or CCTV4 regional feed identifiers.
// Keep those on their existing source instead of substituting a different feed.
var yspLiveIDs = map[string]string{
	"cctv1": "Live1717729995180256", "cctv2": "Live1718261577870260",
	"cctv3": "Live1718261955077261", "cctv4": "Live1718276148119264",
	"cctv5": "Live1719474204987287", "cctv5plus": "Live1719473996025286",
	"cctv7": "Live1718276412224269", "cctv8": "Live1718276458899270",
	"cctvjilu": "Live1718276503187272", "cctv10": "Live1718276550002273",
	"cctv11": "Live1718276603690275", "cctv12": "Live1718276623932276",
	"cctv13": "Live1718276575708274", "cctvchild": "Live1718276498748271",
	"cctv15": "Live1718276319614267", "cctv16": "Live1718276256572265",
	"cctv17": "Live1718276138318263",
}

type yspDevice struct {
	Profile map[string]string `json:"profile"`
	GUID    string            `json:"cloud_guid"`
}

type yspStream struct {
	url     string
	headers http.Header
	expires time.Time
}

type yspResolver struct {
	gate             chan struct{}
	client           *http.Client
	webMu            sync.Mutex
	webWASM          []byte
	webWASMExpires   time.Time
	dataDir          string
	device           *yspDevice
	uid              string
	headers          http.Header
	sessionKey       string
	created          time.Time
	heartbeat        time.Time
	cache            map[string]yspStream
	lastActive       atomic.Int64
	heartbeatRunning atomic.Bool
	stop             chan struct{}
	closeOnce        sync.Once
}

func newYSPResolver(dataDir string) *yspResolver {
	client := newMediaUpstreamClient()
	client.Transport.(*http.Transport).DisableCompression = false
	client.Jar, _ = cookiejar.New(nil)
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &yspResolver{gate: make(chan struct{}, 1), client: client,
		dataDir: dataDir, cache: make(map[string]yspStream), stop: make(chan struct{})}
}

func (r *yspResolver) close() {
	r.closeOnce.Do(func() { close(r.stop) })
	r.client.CloseIdleConnections()
}

func (r *yspResolver) invalidate(ctx context.Context, manifest string) {
	select {
	case r.gate <- struct{}{}:
		defer func() { <-r.gate }()
	case <-ctx.Done():
		return
	case <-r.stop:
		return
	}
	for channel, entry := range r.cache {
		if entry.url == manifest {
			delete(r.cache, channel)
		}
	}
}

func (r *yspResolver) resolve(ctx context.Context, channel string) (yspStream, error) {
	if yspLiveIDs[channel] == "" {
		return yspStream{}, errors.New("unsupported TV protocol channel")
	}
	select {
	case r.gate <- struct{}{}:
		defer func() { <-r.gate }()
	case <-ctx.Done():
		return yspStream{}, ctx.Err()
	case <-r.stop:
		return yspStream{}, errors.New("TV resolver closed")
	}
	if err := ctx.Err(); err != nil {
		return yspStream{}, err
	}
	r.lastActive.Store(time.Now().Unix())
	if entry, ok := r.cache[channel]; ok && time.Now().Before(entry.expires) {
		r.scheduleHeartbeat()
		entry.headers = entry.headers.Clone()
		return entry, nil
	}
	if r.sessionKey == "" || time.Since(r.created) >= 2*time.Hour {
		if err := r.bootstrap(ctx); err != nil {
			return yspStream{}, err
		}
		r.cache = make(map[string]yspStream)
	}
	if time.Since(r.heartbeat) > 30*time.Second {
		if err := r.sendHeartbeat(ctx); err != nil {
			return yspStream{}, err
		}
	}
	profile := r.device.Profile
	quality, err := r.post(ctx, "live", "https://ytpaddr.cctv.cn/gsnw/api/live/v1/01",
		map[string]interface{}{
			"screenParam": profile["screen_param"], "rate": "", "systemType": "android",
			"model": profile["model"], "id": yspLiveIDs[channel], "userId": "",
			"clientSign": "cctvVideo",
			"deviceId":   map[string]string{"serial": "", "imei": "", "android_id": ""},
		}, r.freshHeaders())
	if err != nil {
		return yspStream{}, err
	}
	liveURL, err := yspSelectVideo(quality, r.sessionKey)
	if err != nil {
		return yspStream{}, err
	}
	guid, err := yspEncrypt("", r.sessionKey)
	if err != nil {
		return yspStream{}, err
	}
	secretPayload, err := r.post(ctx, "playback-session",
		"https://ytpaddr.cctv.cn/gsnw/api/live/v1/02",
		map[string]string{"guid": guid}, r.freshHeaders())
	if err != nil {
		return yspStream{}, err
	}
	encrypted := yspString(secretPayload["data"])
	if data, ok := secretPayload["data"].(map[string]interface{}); ok {
		encrypted = firstString(data, "appSecret", "app_secret")
	}
	secret, err := yspDecrypt(encrypted, r.sessionKey)
	if err != nil {
		return yspStream{}, errors.New("TV playback session is invalid")
	}
	randomBytes, err := yspRandom(8)
	if err != nil {
		return yspStream{}, err
	}
	// These credentials belong to the session just returned for this installation.
	random := randomBytes[:8] + "-0000-" + randomBytes[8:12] + "-0000-00000000" + randomBytes[12:]
	signature := md5.Sum([]byte(yspAppID + secret + random))
	headers := r.freshHeaders()
	headers.Set("APPID", yspAppID)
	headers.Set("APPRANDOMSTR", random)
	headers.Set("APPSIGN", hex.EncodeToString(signature[:]))
	common, _ := json.Marshal(map[string]string{"adid": "", "av": yspVersion, "an": yspAppName, "ap": "cctv_app_tv"})
	form := url.Values{"appcommon": {string(common)}, "url": {liveURL}}
	headers.Set("Content-Type", "application/x-www-form-urlencoded")
	payload, err := r.request(ctx, "media-address",
		"https://ytpvdn.cctv.cn/cctvmobileinf/rest/cctv/videoliveUrl/getstream", []byte(form.Encode()), headers)
	if err != nil {
		return yspStream{}, err
	}
	if fmt.Sprint(payload["succeed"]) != "1" {
		return yspStream{}, errors.New("TV media address was not supplied")
	}
	finalURL := yspString(payload["url"])
	if err := validateCCTVSessionURL(finalURL, true); err != nil {
		return yspStream{}, err
	}
	mediaHeaders := http.Header{}
	for _, name := range []string{"UID", "APPID", "APPSIGN", "APPRANDOMSTR", "Referer", "User-Agent"} {
		mediaHeaders.Set(name, headers.Get(name))
	}
	entry := yspStream{url: finalURL, headers: mediaHeaders, expires: time.Now().Add(time.Minute)}
	r.cache[channel] = entry
	r.scheduleHeartbeat()
	entry.headers = entry.headers.Clone()
	return entry, nil
}

func (r *yspResolver) bootstrap(ctx context.Context) error {
	if r.device == nil {
		device, err := loadYSPDevice(r.dataDir)
		if err != nil {
			return err
		}
		r.device = device
	}
	profile := r.device.Profile
	r.uid = yspUID(profile)
	now := time.Now().UnixMilli()
	day0 := ((now/1000+28800)/86400)*86400000 - 28800000
	first := sha256.Sum256([]byte(fmt.Sprintf("%s%s%d%d", yspAppID, r.uid, now, day0)))
	second := sha256.Sum256([]byte(hex.EncodeToString(first[:])))
	fingerprint := hex.EncodeToString(second[:])
	r.headers = http.Header{}
	for key, value := range map[string]string{
		"Accept": "application/json", "Accept-Language": "zh-CN,zh;q=0.8",
		"Referer": "api.cctv.cn", "User-Agent": "cctv_app_tv",
		"UID": profile["android_id"], "appChannel": "dangbei", "X-Uid": r.uid,
		"X-Fingerprint": fingerprint, "X-Version": yspVersion,
	} {
		r.headers.Set(key, value)
	}
	headers := r.freshHeaders()
	headers.Set("UID", "")
	headers.Set("X-Timestamp", strconv.FormatInt(now, 10))
	body, _ := json.Marshal(map[string]interface{}{"key": "app_start_d1", "value": r.report()})
	body = bytes.ReplaceAll(body, []byte("/"), []byte(`\/`))
	payload, err := r.request(ctx, "start", "https://ytpaddr.cctv.cn/gsnw/api/app/start/v1/01", body, headers)
	if err != nil {
		return err
	}
	encrypted := yspString(payload["data"])
	if data, ok := payload["data"].(map[string]interface{}); ok {
		encrypted = yspString(data["key"])
	}
	sessionKey, err := yspDecrypt(encrypted, fingerprint[:32])
	if err != nil || sessionKey == "" {
		return errors.New("TV session initialization failed")
	}
	r.sessionKey = sessionKey
	guid, err := r.register(ctx)
	if err != nil {
		r.sessionKey = ""
		return err
	}
	r.device.GUID = guid
	if err := saveYSPDevice(r.dataDir, r.device); err != nil {
		r.sessionKey = ""
		return err
	}
	if err := r.sendHeartbeat(ctx); err != nil {
		r.sessionKey = ""
		return err
	}
	r.created = time.Now()
	return nil
}

func (r *yspResolver) register(ctx context.Context) (string, error) {
	der, err := base64.StdEncoding.DecodeString(yspPublicKey)
	if err != nil {
		return "", err
	}
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return "", err
	}
	publicKey, ok := key.(*rsa.PublicKey)
	if !ok {
		return "", errors.New("invalid TV public key")
	}
	encrypted, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, publicKey, []byte(r.uid), nil)
	if err != nil {
		return "", err
	}
	body := map[string]string{"device_name": "球赛直播", "device_id": base64.StdEncoding.EncodeToString(encrypted)}
	payload, err := r.post(ctx, "device-get", "https://ytpcloudws.cctv.cn/cloudps/wssapi/device/v2/get", body, r.freshHeaders())
	if err != nil {
		return "", err
	}
	if guid := yspGUID(payload); guid != "" {
		return guid, nil
	}
	code := yspResultCode(payload)
	if code != "601" && code != "2" {
		return "", errors.New("TV device session unavailable")
	}
	payload, err = r.post(ctx, "device-register",
		"https://ytpcloudws.cctv.cn/cloudps/wssapi/device/v2/register", body, r.freshHeaders())
	if err != nil {
		return "", err
	}
	if guid := yspGUID(payload); guid != "" {
		return guid, nil
	}
	if code := yspResultCode(payload); code == "0" {
		payload, err = r.post(ctx, "device-get",
			"https://ytpcloudws.cctv.cn/cloudps/wssapi/device/v2/get", body, r.freshHeaders())
		if err == nil && yspGUID(payload) != "" {
			return yspGUID(payload), nil
		}
	}
	return "", errors.New("TV device registration unavailable")
}

func (r *yspResolver) sendHeartbeat(ctx context.Context) error {
	value := r.report()
	value["network_type"], value["guid"], value["other"] = "WiFi", r.device.GUID, ""
	_, err := r.post(ctx, "heartbeat", "https://ytpdata.cctv.cn/das/app/data/message/single",
		map[string]interface{}{"key": "app_heartbeat", "value": value}, r.freshHeaders())
	if err == nil {
		r.heartbeat = time.Now()
	}
	return err
}

func (r *yspResolver) scheduleHeartbeat() {
	if !r.heartbeatRunning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer r.heartbeatRunning.Store(false)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.stop:
				return
			case <-ticker.C:
			}
			if time.Since(time.Unix(r.lastActive.Load(), 0)) > 45*time.Second {
				return
			}
			select {
			case r.gate <- struct{}{}:
			default:
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := r.sendHeartbeat(ctx)
			cancel()
			<-r.gate
			if err != nil {
				return
			}
		}
	}()
}

func (r *yspResolver) freshHeaders() http.Header {
	headers := r.headers.Clone()
	nonce, _ := yspRandom(16)
	if len(nonce) == 32 {
		nonce = nonce[:8] + "-" + nonce[8:12] + "-4" + nonce[13:16] + "-a" + nonce[17:20] + "-" + nonce[20:]
	}
	headers.Set("X-Timestamp", strconv.FormatInt(time.Now().UnixMilli(), 10))
	headers.Set("X-Nonce", nonce)
	headers.Set("Content-Type", "application/json")
	return headers
}

func (r *yspResolver) report() map[string]string {
	profile := r.device.Profile
	value := map[string]string{
		"cctv_id": r.uid, "device_id": profile["android_id"], "idfa": "", "idfv": "", "user_id": "",
		"app_key": yspReportKey, "imei": "", "android_id": profile["android_id"], "mac": profile["mac"],
		"system_type": "Android", "device_type": "TV", "app_language": "CHINESE",
		"app_version": yspVersion, "sdk_version": "", "os_version": profile["os_version"],
		"app_channel": "dangbei", "data_time": strconv.FormatInt(time.Now().UnixMilli(), 10),
	}
	fields := map[string]string{"builder_type": "build_type", "hardware": "hardware", "board": "board",
		"brand": "brand", "params": "device", "display": "display", "version_id": "version_id",
		"host": "host", "product": "product", "tags": "tags", "user": "user",
		"fingerprint": "fingerprint", "manufacturer": "manufacturer", "model": "model", "resolution": "resolution"}
	for target, source := range fields {
		value["device_"+target] = profile[source]
	}
	return value
}

func (r *yspResolver) post(ctx context.Context, stage, endpoint string, body interface{}, headers http.Header) (map[string]interface{}, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return r.request(ctx, stage, endpoint, data, headers)
}

func (r *yspResolver) request(ctx context.Context, stage, endpoint string, body []byte, headers http.Header) (map[string]interface{}, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header = headers
	response, err := r.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("TV %s request failed", stage)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("TV %s returned HTTP %d", stage, response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, fmt.Errorf("TV %s response too large or incomplete", stage)
	}
	var payload map[string]interface{}
	if json.Unmarshal(data, &payload) != nil || payload == nil {
		return nil, fmt.Errorf("TV %s response invalid", stage)
	}
	if code := yspResultCode(payload); code == "401" || code == "403" {
		return nil, fmt.Errorf("TV %s access denied", stage)
	}
	return payload, nil
}

func yspSelectVideo(payload map[string]interface{}, key string) (string, error) {
	data, _ := payload["data"].(map[string]interface{})
	videos, _ := data["videoList"].([]interface{})
	if len(videos) == 0 {
		videos, _ = data["videos"].([]interface{})
	}
	var selected map[string]interface{}
	for _, value := range videos {
		item, _ := value.(map[string]interface{})
		if yspString(item["url"]) == "" {
			continue
		}
		if selected == nil {
			selected = item
		}
		if item["rate"] == "36p" {
			selected = item
			break
		}
	}
	if selected == nil {
		return "", errors.New("TV channel has no available video")
	}
	stream := yspString(selected["url"])
	if !strings.HasPrefix(stream, "https://") && !strings.HasPrefix(stream, "http://") {
		var err error
		stream, err = yspDecrypt(stream, key)
		if err != nil {
			return "", errors.New("TV channel session is invalid")
		}
	}
	return stream, nil
}

func yspString(value interface{}) string { result, _ := value.(string); return result }

func yspGUID(payload map[string]interface{}) string {
	data, _ := payload["data"].(map[string]interface{})
	return yspString(data["guid"])
}

func yspResultCode(payload map[string]interface{}) string {
	for _, key := range []string{"result", "code", "errCode", "errcode", "ret"} {
		if value, ok := payload[key]; ok {
			return fmt.Sprint(value)
		}
	}
	return ""
}

func yspCipher(key string) (cipher.AEAD, error) {
	normalized := make([]byte, 32)
	copy(normalized, []byte(key))
	block, err := aes.NewCipher(normalized)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func yspDecrypt(value, key string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(raw) < 28 {
		return "", errors.New("invalid TV session envelope")
	}
	aead, err := yspCipher(key)
	if err != nil {
		return "", err
	}
	plain, err := aead.Open(nil, raw[:12], raw[12:], nil)
	return string(plain), err
}

func yspEncrypt(value, key string) (string, error) {
	aead, err := yspCipher(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, []byte(value), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

func yspRandom(size int) (string, error) {
	value := make([]byte, size)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func yspUID(profile map[string]string) string {
	identity := "1698"
	for _, key := range []string{"hardware", "board", "brand", "device", "manufacturer", "model",
		"product", "tags", "build_type", "user", "resolution", "mac"} {
		identity += profile[key]
	}
	javaHash := func(value string) int32 {
		var result int32
		for _, char := range utf16.Encode([]rune(value)) {
			result = result*31 + int32(char)
		}
		return result
	}
	uuid := fmt.Sprintf("%016x%016x", uint64(int64(javaHash(identity))), uint64(int64(javaHash(profile["model"]))))
	sum := sha1.Sum([]byte(profile["android_id"] + "|" + uuid))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func yspDevicePath(dataDir string) (string, error) {
	if dataDir == "" {
		root, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		dataDir = filepath.Join(root, "sports-live-tv")
	}
	return filepath.Join(dataDir, "cctv-device.json"), nil
}

func loadYSPDevice(dataDir string) (*yspDevice, error) {
	path, err := yspDevicePath(dataDir)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err == nil {
		var device yspDevice
		if json.Unmarshal(data, &device) != nil || len(device.Profile["android_id"]) != 16 || device.Profile["mac"] == "" {
			return nil, errors.New("invalid private TV state")
		}
		return &device, nil
	}
	if !os.IsNotExist(err) {
		return nil, errors.New("private TV state could not be read")
	}
	profile := make(map[string]string)
	if raw := os.Getenv("KAFEI_TV_DEVICE"); raw != "" {
		if json.Unmarshal([]byte(raw), &profile) != nil || profile == nil {
			return nil, errors.New("invalid runtime TV profile")
		}
	}
	// A browser preview has no Android Build. Report the actual product context,
	// never select a fabricated TV model from a pool.
	if profile["model"] == "" {
		profile["model"] = "sports-live-tv-preview"
		profile["resolution"], profile["screen_param"] = "1920*1080", "1920-1080-160"
	}
	id, err := yspRandom(8)
	if err != nil {
		return nil, err
	}
	mac := make([]byte, 6)
	if _, err := rand.Read(mac); err != nil {
		return nil, err
	}
	mac[0] = (mac[0] | 2) & 254
	profile["android_id"] = id
	profile["mac"] = fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", mac[0], mac[1], mac[2], mac[3], mac[4], mac[5])
	device := &yspDevice{Profile: profile}
	if err := saveYSPDevice(dataDir, device); err != nil {
		return nil, err
	}
	return device, nil
}

func saveYSPDevice(dataDir string, device *yspDevice) error {
	path, err := yspDevicePath(dataDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return errors.New("private TV state directory unavailable")
	}
	data, err := json.Marshal(device)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".cctv-device-*")
	if err != nil {
		return errors.New("private TV state unavailable")
	}
	temp := file.Name()
	defer os.Remove(temp)
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return errors.New("private TV state could not be saved")
	}
	return os.Rename(temp, path)
}
