package server

import (
	"context"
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
)

const (
	yspCDRMLiveURL     = "https://liveinfo.ysp.cctv.cn/"
	yspCDRMVersion     = "V8.25.1034.0169"
	yspCDRMPlatform    = "4330303"
	yspCDRMPackage     = "com.cctv.yangshipin.app.androidp"
	yspCDRMSession     = "009DF0A7B3CAEF867BF84AC4FAF092CCA3D302A8467C451604C53A0691DA6CA9DFE6C44FB39195BDBC5484AB5CDA4AC0DB336340F3294F8A1FA1F1A688D99328C6D4FA7BAE387B575E76439B81B8AF364AD54F14"
	yspCDRMGuid        = "c8a922f65847196e073ebca0000a7112"
	yspCDRMDRMMaterial = "56D1C1BBAF51500D2E959BC35E8A5A8F58220FE19E0856911E03689E3D70F8A30FAF16F6B08F97C0F0A2BB34"
	yspCDRMWrappingKey = "1f51d36b8cc8dc9f0842880c7486bab5"
	yspCDRMOutputMask  = "842eed08f066e6ea48b4caa991ed6ff3"
	yspCDRMSpVCode     = "MSgzMDoyMTYwLDYwOjIxNjAsOTA6MTQ0MCwxMjA6MTQ0MHwzMDoyMTYwLDYwOjIxNjAsOTA6MTQ0MCwxMjA6MTQ0MCk7MigzMDoyMTYwLDYwOjIxNjAsOTA6MTQ0MCwxMjA6MTQ0MHwzMDoxMDgwLDYwOjEwODAsOTA6MTA4MCk="
)

type yspCDRMMaterial struct {
	platform string
	pkg      string
	key      []byte
}

func resolveYSPCDRM(ctx context.Context, client *http.Client, pid, cnlid, definition string) (yspStream, error) {
	if !yspChannelIDPattern.MatchString(pid) || !yspChannelIDPattern.MatchString(cnlid) ||
		!validYSPWebDefinition(definition) {
		return yspStream{}, errors.New("invalid Yangshipin CDRM playback parameters")
	}
	params, err := yspCDRMParameters(pid, cnlid, definition, uint32(time.Now().Unix()))
	if err != nil {
		return yspStream{}, err
	}
	requestCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	endpoint, err := url.Parse(yspCDRMLiveURL)
	if err != nil {
		return yspStream{}, errors.New("Yangshipin CDRM endpoint is invalid")
	}
	endpoint.RawQuery = params.Encode()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return yspStream{}, errors.New("Yangshipin CDRM request could not be created")
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "qqlive")
	request.Header.Set("Referer", yspAppReferer)
	response, err := client.Do(request)
	if err != nil {
		if requestCtx.Err() != nil {
			return yspStream{}, requestCtx.Err()
		}
		return yspStream{}, errors.New("Yangshipin CDRM request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return yspStream{}, fmt.Errorf("Yangshipin CDRM API returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return yspStream{}, errors.New("Yangshipin CDRM response was incomplete or too large")
	}
	var payload map[string]interface{}
	if json.Unmarshal(body, &payload) != nil || payload == nil {
		return yspStream{}, errors.New("Yangshipin CDRM response was invalid")
	}
	if value, exists := payload["iretcode"]; !exists || fmt.Sprint(value) != "0" {
		detail := "missing iretcode"
		if exists {
			detail = "iretcode=" + fmt.Sprint(value)
		}
		if message := firstString(payload, "errinfo", "errmsg", "msg"); message != "" {
			detail += ": " + strings.TrimSpace(message)
		}
		return yspStream{}, errors.New("Yangshipin CDRM playback was rejected (" + detail + ")")
	}
	candidates := []string{yspString(payload["playurl"])}
	for _, key := range []string{"backurl_list", "backurlList", "backurl"} {
		candidates = append(candidates, yspAppBackupURLs(payload[key])...)
	}
	var mediaURL string
	rejectedHosts := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if validateCCTVSessionURL(candidate, true) == nil {
			mediaURL = candidate
			break
		}
		if parsed, parseErr := url.Parse(candidate); parseErr == nil && parsed.Hostname() != "" {
			rejectedHosts = append(rejectedHosts, strings.ToLower(parsed.Hostname()))
		}
	}
	if mediaURL == "" {
		return yspStream{}, fmt.Errorf("Yangshipin CDRM API did not return a usable HLS address (candidate hosts: %s)",
			strings.Join(rejectedHosts, ","))
	}
	if extension := yspString(payload["extended_param"]); extension != "" {
		if !strings.HasPrefix(extension, "&") || strings.ContainsAny(extension, "\r\n\x00") {
			return yspStream{}, errors.New("Yangshipin CDRM playback parameters were invalid")
		}
		if strings.Contains(mediaURL, "?") {
			mediaURL += extension
		} else {
			mediaURL += "?" + strings.TrimPrefix(extension, "&")
		}
	}
	headers := make(http.Header)
	headers.Set("User-Agent", "qqlive")
	headers.Set("Referer", yspAppReferer)
	if supplied, ok := payload["http_header"].(map[string]interface{}); ok {
		for name, raw := range supplied {
			value, valid := raw.(string)
			if !valid || !validYSPHeaderName(name) || strings.ContainsAny(value, "\r\n\x00") {
				return yspStream{}, errors.New("Yangshipin CDRM response headers were invalid")
			}
			headers.Set(name, value)
		}
	}
	return yspStream{url: mediaURL, headers: headers, expires: time.Now().Add(time.Minute)}, nil
}

func yspCDRMParameters(pid, cnlid, definition string, timestamp uint32) (url.Values, error) {
	material, err := yspCDRMDecodeMaterial()
	if err != nil {
		return nil, err
	}
	ckey, err := yspCDRMKey(cnlid, timestamp, material)
	if err != nil {
		return nil, err
	}
	randnum, err := yspRandomText(16)
	if err != nil {
		return nil, err
	}
	params := url.Values{
		"cmd": {"2"}, "cnlid": {cnlid}, "livepid": {pid}, "stream": {"3"},
		"appVer": {yspCDRMVersion}, "encryptVer": {"4.2"}, "defn": {definition},
		"platform": {yspCDRMPlatform}, "sdtfrom": {"v5028"}, "cKey": {ckey},
		"guid": {yspCDRMGuid}, "fntick": {fmt.Sprint(timestamp)},
		"spwm": {"2"}, "spacode": {"23"}, "app_version": {"305000"},
		"hevclv": {"26"}, "uhd_flag": {"4"}, "sphttps": {"0"},
		"spdrm": {"2"}, "spdynamicrange": {"1"}, "spvcode": {yspCDRMSpVCode},
		"spdemuxer": {"14"}, "otype": {"json"}, "defnsrc": {"3"},
		"caplv": {"1"}, "vip_status": {"0"}, "adjust": {"1"},
		"spflv": {"1"}, "sphdrfps": {"60"}, "newnettype": {"1"},
		"pageId": {"page_tv_500102"}, "refer_pageId": {"none"}, "randnum": {randnum},
	}
	if definition == "sfhd" {
		params.Set("spaudio", "1")
	}
	return params, nil
}

func yspCDRMDecodeMaterial() (yspCDRMMaterial, error) {
	encoded, err := hex.DecodeString(yspCDRMSession)
	if err != nil || len(encoded) != 84 {
		return yspCDRMMaterial{}, errors.New("invalid Yangshipin CDRM session material")
	}
	wrapping, err := hex.DecodeString(yspCDRMWrappingKey)
	if err != nil || len(wrapping) != 16 {
		return yspCDRMMaterial{}, errors.New("invalid Yangshipin CDRM wrapping key")
	}
	mask, err := hex.DecodeString(yspCDRMOutputMask)
	if err != nil || len(mask) != 16 {
		return yspCDRMMaterial{}, errors.New("invalid Yangshipin CDRM output mask")
	}
	drmMaterial, err := base64.StdEncoding.DecodeString(yspCDRMDRMMaterial)
	if err != nil || len(drmMaterial) != 66 {
		return yspCDRMMaterial{}, errors.New("invalid Yangshipin CDRM media material")
	}
	ciphertext := encoded[:len(encoded)-4]
	plain := make([]byte, len(ciphertext))
	var previousPlain, previousCipher [8]byte
	for offset := 0; offset < len(ciphertext); offset += 8 {
		var mixed, cipherBlock [8]byte
		copy(cipherBlock[:], ciphertext[offset:offset+8])
		for index := range mixed {
			mixed[index] = cipherBlock[index] ^ previousPlain[index]
		}
		decrypted := yspCDRMTEADecrypt(mixed[:], wrapping)
		for index := range decrypted {
			plain[offset+index] = decrypted[index] ^ previousCipher[index]
		}
		copy(previousPlain[:], decrypted)
		previousCipher = cipherBlock
	}
	start := int(plain[0]&7) + 3
	if start > len(plain)-7 {
		return yspCDRMMaterial{}, errors.New("invalid Yangshipin CDRM session padding")
	}
	body := plain[start : len(plain)-7]
	for _, value := range plain[len(plain)-7:] {
		if value != 0 {
			return yspCDRMMaterial{}, errors.New("invalid Yangshipin CDRM session padding")
		}
	}
	checksum := binary.BigEndian.Uint32(encoded[len(encoded)-4:])
	if checksum != yspChecksum(body) && binary.LittleEndian.Uint32(encoded[len(encoded)-4:]) != yspChecksum(body) {
		return yspCDRMMaterial{}, errors.New("Yangshipin CDRM session checksum mismatch")
	}
	fields := make([][]byte, 3)
	position := 2
	for index := range fields {
		if position+2 > len(body) {
			return yspCDRMMaterial{}, errors.New("truncated Yangshipin CDRM session")
		}
		length := int(binary.BigEndian.Uint16(body[position : position+2]))
		position += 2
		if position+length > len(body) {
			return yspCDRMMaterial{}, errors.New("truncated Yangshipin CDRM session")
		}
		fields[index] = body[position : position+length]
		position += length
	}
	if len(fields[2]) < 16 {
		return yspCDRMMaterial{}, errors.New("Yangshipin CDRM session key is missing")
	}
	return yspCDRMMaterial{platform: string(fields[0]), pkg: string(fields[1]), key: append([]byte(nil), fields[2][:16]...)}, nil
}

func yspCDRMTEADecrypt(block, key []byte) []byte {
	left := binary.BigEndian.Uint32(block[:4])
	right := binary.BigEndian.Uint32(block[4:8])
	k0 := binary.BigEndian.Uint32(key[:4])
	k1 := binary.BigEndian.Uint32(key[4:8])
	k2 := binary.BigEndian.Uint32(key[8:12])
	k3 := binary.BigEndian.Uint32(key[12:16])
	sum := uint32(0x9e3779b9)
	sum *= 16
	for round := 0; round < 16; round++ {
		right -= ((left << 4) + k2) ^ (left + sum) ^ ((left >> 5) + k3)
		left -= ((right << 4) + k0) ^ (right + sum) ^ ((right >> 5) + k1)
		sum -= 0x9e3779b9
	}
	result := make([]byte, 8)
	binary.BigEndian.PutUint32(result[:4], left)
	binary.BigEndian.PutUint32(result[4:], right)
	return result
}

func yspCDRMKey(cnlid string, timestamp uint32, material yspCDRMMaterial) (string, error) {
	drm, err := base64.StdEncoding.DecodeString(yspCDRMDRMMaterial)
	if err != nil || len(drm) != 66 || len(material.key) != 16 {
		return "", errors.New("invalid Yangshipin CDRM signing material")
	}
	body := append(yspBE32(0x42), yspBE32(3)...)
	body = append(body, []byte("ming")...)
	body = append(body, yspBE32(4330303)...)
	body = append(body, yspBE32(yspChecksum([]byte(yspCDRMSession)))...)
	body = append(body, yspBE32(timestamp)...)
	fields := []string{
		"fcgo", "", yspCDRMVersion, cnlid, yspCDRMGuid,
	}
	for _, field := range fields {
		body = append(body, yspPack([]byte(field))...)
	}
	body = append(body, yspBE32(7)...)
	body = append(body, yspBE32(0)...)
	body = append(body, yspBE32(0)...)
	body = append(body, yspBE32(0)...)
	signingFields := []string{
		yspCDRMPackage, yspCDRMPackage, "C0764B5A", "", "C0764B5A", "",
		"", yspCDRMPackage, "", "01", yspCDRMSession[:8],
		"ckey.4.2.2.5", material.pkg, material.platform, "", yspCDRMDRMMaterial,
	}
	for _, field := range signingFields {
		body = append(body, yspPack([]byte(field))...)
	}
	packed := yspPack(body)
	packet, err := yspTeaPacket(packed, material.key)
	if err != nil {
		return "", err
	}
	packet = append(packet, yspBE32(yspChecksum(packed))...)
	mask, _ := hex.DecodeString(yspCDRMOutputMask)
	for index := range packet {
		packet[index] ^= mask[index%len(mask)]
	}
	value := strings.NewReplacer("+", "_", "/", "-").Replace(strings.TrimRight(base64.StdEncoding.EncodeToString(packet), "="))
	return "--01" + value, nil
}
