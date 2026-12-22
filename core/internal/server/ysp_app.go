package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	yspAppLiveURL     = "https://bkliveinfo.ysp.cctv.cn/"
	yspAppLiveVersion = "V8.22.1035.3031"
	yspAppPlatform    = "4330403"
	yspAppReferer     = "https://live.cctv.cn/"
)

var (
	yspAppGuardTEAKey = mustYSPHex("110dbec10c23e7d2e56a1cad6914ef1b")
	yspAppBodyTEAKey  = mustYSPHex("59b2f7cf725ef43c34fdd7c123411ed3")
	yspAppGuardMask   = mustYSPHex("b3c953a06913ad4d")
	yspAppBodyMask    = mustYSPHex("842eed08f066e6ea48b4caa991ed6ff3")
)

func (r *yspResolver) resolveApp(ctx context.Context, pid, cnlid string) (yspStream, error) {
	if !yspChannelIDPattern.MatchString(pid) || !yspChannelIDPattern.MatchString(cnlid) {
		return yspStream{}, errors.New("invalid Yangshipin channel id")
	}
	return resolveYSPApp(ctx, r.client, pid, cnlid)
}

func resolveYSPApp(ctx context.Context, client *http.Client, pid, cnlid string) (yspStream, error) {
	guidBytes := make([]byte, 16)
	if _, err := rand.Read(guidBytes); err != nil {
		return yspStream{}, errors.New("Yangshipin playback initialization failed")
	}
	guid := hex.EncodeToString(guidBytes)
	params, err := yspAppParameters(pid, cnlid, guid, uint32(time.Now().Unix()))
	if err != nil {
		return yspStream{}, err
	}
	requestURL, err := url.Parse(yspAppLiveURL)
	if err != nil {
		return yspStream{}, errors.New("Yangshipin playback endpoint is invalid")
	}
	requestURL.RawQuery = params.Encode()
	requestCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, requestURL.String(), nil)
	if err != nil {
		return yspStream{}, errors.New("Yangshipin playback request could not be created")
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "qqlive")

	response, err := client.Do(request)
	if err != nil {
		if requestCtx.Err() != nil {
			return yspStream{}, requestCtx.Err()
		}
		return yspStream{}, errors.New("Yangshipin playback request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return yspStream{}, fmt.Errorf("Yangshipin playback API returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return yspStream{}, errors.New("Yangshipin playback response was incomplete or too large")
	}
	var payload map[string]interface{}
	if json.Unmarshal(body, &payload) != nil || payload == nil {
		return yspStream{}, errors.New("Yangshipin playback response was invalid")
	}
	if data, ok := payload["data"].(map[string]interface{}); ok {
		payload = data
	}
	if code, ok := payload["iretcode"]; !ok || fmt.Sprint(code) != "0" {
		detail := "missing iretcode"
		if ok {
			detail = "iretcode=" + fmt.Sprint(code)
		}
		if message := firstString(payload, "errinfo", "errmsg", "msg"); message != "" {
			detail += ": " + strings.TrimSpace(message)
		}
		return yspStream{}, errors.New("Yangshipin rejected this satellite channel (" + detail + ")")
	}

	candidates := []string{yspString(payload["playurl"])}
	for _, key := range []string{"backurl_list", "backurlList", "backurl"} {
		candidates = append(candidates, yspAppBackupURLs(payload[key])...)
	}
	var mediaURL string
	for _, candidate := range candidates {
		if validateYSPAppPlaybackURL(candidate) == nil {
			mediaURL = candidate
			break
		}
	}
	if mediaURL == "" {
		return yspStream{}, errors.New("Yangshipin did not return a usable HLS address")
	}
	extension := yspString(payload["extended_param"])
	if extension != "" {
		if !strings.HasPrefix(extension, "&") || strings.ContainsAny(extension, "\r\n\x00") {
			return yspStream{}, errors.New("Yangshipin playback parameters were invalid")
		}
		if strings.Contains(mediaURL, "?") {
			mediaURL += extension
		} else {
			mediaURL += "?" + strings.TrimPrefix(extension, "&")
		}
	}

	headers := http.Header{}
	headers.Set("User-Agent", "qqlive")
	headers.Set("Referer", yspAppReferer)
	if supplied, ok := payload["http_header"].(map[string]interface{}); ok {
		for name, raw := range supplied {
			value, valid := raw.(string)
			if !valid || !validYSPHeaderName(name) || strings.ContainsAny(value, "\r\n\x00") {
				return yspStream{}, errors.New("Yangshipin playback headers were invalid")
			}
			headers.Set(name, value)
		}
	}
	return yspStream{url: mediaURL, headers: headers, expires: time.Now().Add(time.Minute)}, nil
}

func yspAppBackupURLs(value interface{}) []string {
	switch backup := value.(type) {
	case string:
		return strings.Split(backup, ";")
	case []interface{}:
		urls := make([]string, 0, len(backup))
		for _, item := range backup {
			switch entry := item.(type) {
			case string:
				urls = append(urls, entry)
			case map[string]interface{}:
				urls = append(urls, yspString(entry["url"]), yspString(entry["playurl"]))
			}
		}
		return urls
	default:
		return nil
	}
}

func validateYSPAppPlaybackURL(value string) error {
	if value == "" || !utf8.ValidString(value) || strings.ContainsAny(value, " \t\r\n\x00\\") {
		return errors.New("invalid Yangshipin playback URL")
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil {
		return errors.New("invalid Yangshipin playback URL")
	}
	host := strings.ToLower(parsed.Hostname())
	for _, suffix := range []string{"cctv.cn", "cctv.com", "cntv.cn", "cntv.com", "cctvpic.com", "citvc.com", "yangshipin.cn"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return nil
		}
	}
	return errors.New("untrusted Yangshipin playback host")
}

func validYSPHeaderName(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", char)) {
			return false
		}
	}
	return true
}

func yspAppParameters(pid, cnlid, guid string, timestamp uint32) (url.Values, error) {
	cKey, err := yspAppCKey(cnlid, guid, timestamp)
	if err != nil {
		return nil, err
	}
	flowIDBytes := make([]byte, 16)
	randomBytes := make([]byte, 4)
	if _, err := rand.Read(flowIDBytes); err != nil {
		return nil, errors.New("Yangshipin playback initialization failed")
	}
	if _, err := rand.Read(randomBytes); err != nil {
		return nil, errors.New("Yangshipin playback initialization failed")
	}
	flowID := strings.ToUpper(hex.EncodeToString(flowIDBytes)) + "_" + yspAppPlatform
	spvcode := base64.StdEncoding.EncodeToString([]byte("H(30:1080,60:1080|30:1080,60:1080)"))
	return url.Values{
		"atime": {"120"}, "livepid": {pid}, "cnlid": {cnlid},
		"appVer": {yspAppLiveVersion}, "app_version": {"300090"},
		"caplv": {"1"}, "cmd": {"2"}, "defn": {"fhd"},
		"device": {"iPhone"}, "encryptVer": {"4.2"}, "getpreviewinfo": {"0"},
		"hevclv": {"0"}, "lang": {"zh-Hans_CN"}, "livequeue": {"0"},
		"logintype": {"1"}, "nettype": {"1"}, "newnettype": {"1"},
		"newplatform": {yspAppPlatform}, "platform": {yspAppPlatform},
		"sdtfrom": {"v3021"}, "spacode": {"23"}, "spaudio": {"1"},
		"spdemuxer": {"6"}, "spdrm": {"2"}, "spdynamicrange": {"1"},
		"spflv": {"1"}, "spflvaudio": {"1"}, "sphdrfps": {"60"},
		"sphttps": {"1"}, "spvcode": {spvcode}, "spvideo": {"4"},
		"stream": {"1"}, "system": {"1"}, "sysver": {"ios18.2.1"},
		"uhd_flag": {"0"}, "playbacktime": {"0"}, "guid": {guid},
		"cKey": {cKey}, "fntick": {fmt.Sprint(timestamp)}, "flowid": {flowID},
	}, nil
}

func yspAppCKey(cnlid, guid string, timestamp uint32) (string, error) {
	guardData := append(yspBE32(timestamp), yspPack([]byte(guid[max(0, len(guid)-5):]))...)
	guardData = append(guardData, yspPack(nil)...)
	guardData = append(guardData, yspPack(nil)...)
	guardData = append(guardData, yspPack([]byte("-1"))...)
	guard, err := yspTeaPacket(yspPack(guardData), yspAppGuardTEAKey)
	if err != nil {
		return "", err
	}
	guard = append(guard, yspBE32(yspChecksum(yspPack(guardData)))...)
	for index := range guard {
		guard[index] ^= yspAppGuardMask[index%len(yspAppGuardMask)]
	}
	guardHex := strings.ToUpper(hex.EncodeToString(guard))

	body := append([]byte{}, mustYSPHex("0000004200000004000004d2")...)
	body = append(body, yspBE32(4330403)...)
	body = append(body, yspBE32(0)...)
	body = append(body, yspBE32(timestamp)...)
	for _, value := range []string{"dcgh", "_zj1A5Gh6QYcxWjIUGos2w==", yspAppLiveVersion, cnlid, guid} {
		body = append(body, yspPack([]byte(value))...)
	}
	body = append(body, yspBE32(1)...)
	body = append(body, yspBE32(1)...)
	randomBytes := make([]byte, 4)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", errors.New("Yangshipin signing initialization failed")
	}
	for _, value := range []string{
		strings.ToUpper(hex.EncodeToString(randomBytes)), "nil",
		"57eab0c4-2c58-44c6-8ae9-dd2757525dc5", "nil", "v0.1.000",
		"com.cctv.yangshipin.app.iphone", yspAppPlatform, "ex_json_bus", "ex_json_vs", guardHex,
	} {
		body = append(body, yspPack([]byte(value))...)
	}
	packet := yspPack(body)
	copy(packet[18:22], yspBE32(yspChecksum(packet)))
	encrypted, err := yspTeaPacket(packet, yspAppBodyTEAKey)
	if err != nil {
		return "", err
	}
	encrypted = append(encrypted, yspBE32(yspChecksum(packet))...)
	for index := range encrypted {
		encrypted[index] ^= yspAppBodyMask[index%len(yspAppBodyMask)]
	}
	encoded := base64.RawStdEncoding.EncodeToString(encrypted)
	encoded = strings.NewReplacer("+", "_", "/", "-").Replace(strings.TrimRight(encoded, "="))
	return "--01" + encoded, nil
}

func yspTeaPacket(data, key []byte) ([]byte, error) {
	if len(key) != 16 {
		return nil, errors.New("invalid Yangshipin signing key")
	}
	padding := (8 - ((len(data) + 10) % 8)) % 8
	random := make([]byte, padding+3)
	if _, err := rand.Read(random); err != nil {
		return nil, errors.New("Yangshipin signing initialization failed")
	}
	plain := make([]byte, 0, len(data)+padding+10)
	plain = append(plain, (random[0]&248)|byte(padding))
	plain = append(plain, random[1:]...)
	plain = append(plain, data...)
	plain = append(plain, make([]byte, 7)...)
	if len(plain)%8 != 0 {
		return nil, errors.New("invalid Yangshipin signing packet")
	}
	output := make([]byte, len(plain))
	var previousPlain, previousCipher [8]byte
	for offset := 0; offset < len(plain); offset += 8 {
		var mixed, block [8]byte
		for index := range mixed {
			mixed[index] = plain[offset+index] ^ previousCipher[index]
		}
		encrypted := yspTeaBlock(mixed[:], key)
		for index := range block {
			block[index] = encrypted[index] ^ previousPlain[index]
		}
		copy(output[offset:offset+8], block[:])
		previousPlain = mixed
		previousCipher = block
	}
	return output, nil
}

func yspTeaBlock(block, key []byte) []byte {
	left := binary.BigEndian.Uint32(block[:4])
	right := binary.BigEndian.Uint32(block[4:8])
	k0 := binary.BigEndian.Uint32(key[0:4])
	k1 := binary.BigEndian.Uint32(key[4:8])
	k2 := binary.BigEndian.Uint32(key[8:12])
	k3 := binary.BigEndian.Uint32(key[12:16])
	var sum uint32
	for round := 0; round < 16; round++ {
		sum += 0x9e3779b9
		left += ((right << 4) + k0) ^ (right + sum) ^ ((right >> 5) + k1)
		right += ((left << 4) + k2) ^ (left + sum) ^ ((left >> 5) + k3)
	}
	output := make([]byte, 8)
	binary.BigEndian.PutUint32(output[:4], left)
	binary.BigEndian.PutUint32(output[4:], right)
	return output
}

func yspChecksum(value []byte) uint32 {
	var checksum uint32
	for _, item := range value {
		checksum = (checksum*131 + uint32(item)) & 0x7fffffff
	}
	return checksum
}

func yspPack(value []byte) []byte {
	if len(value) > 65535 {
		return nil
	}
	packed := make([]byte, 2, len(value)+2)
	binary.BigEndian.PutUint16(packed, uint16(len(value)))
	return append(packed, value...)
}

func yspBE32(value uint32) []byte {
	result := make([]byte, 4)
	binary.BigEndian.PutUint32(result, value)
	return result
}

func mustYSPHex(value string) []byte {
	decoded, err := hex.DecodeString(value)
	if err != nil {
		panic(err)
	}
	return decoded
}
