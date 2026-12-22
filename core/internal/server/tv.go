package server

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	cctvHost       = "https://tv.cctv.com"
	cctvPlayAPI    = "https://vdnx.live.cntv.cn/api/v3/vdn/live"
	cctvPlaySecret = "a4220a71b31746908fa3e7fdd7a6852a"
	cctvTimeout    = 8 * time.Second
	cctvUserAgent  = "Mozilla/5.0 (Linux; Android 6.0; TV) AppleWebKit/537.36 Chrome/120 Safari/537.36"
)

type tvChannel struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Number string `json:"number"`
	Group  string `json:"group"`
	Logo   string `json:"logo,omitempty"`
	PID    string `json:"-"`
	Cnlid  string `json:"-"`
}

var cctvChannels = []tvChannel{
	{ID: "cctv1", Name: "CCTV-1 综合", Number: "1"},
	{ID: "cctv2", Name: "CCTV-2 财经", Number: "2"},
	{ID: "cctv3", Name: "CCTV-3 综艺", Number: "3"},
	{ID: "cctv4", Name: "CCTV-4 中文国际（亚）", Number: "4"},
	{ID: "cctv5", Name: "CCTV-5 体育", Number: "5"},
	{ID: "cctv5plus", Name: "CCTV-5+ 体育赛事", Number: "5+"},
	{ID: "cctv6", Name: "CCTV-6 电影", Number: "6"},
	{ID: "cctv7", Name: "CCTV-7 国防军事", Number: "7"},
	{ID: "cctv8", Name: "CCTV-8 电视剧", Number: "8"},
	{ID: "cctvjilu", Name: "CCTV-9 纪录", Number: "9"},
	{ID: "cctv10", Name: "CCTV-10 科教", Number: "10"},
	{ID: "cctv11", Name: "CCTV-11 戏曲", Number: "11"},
	{ID: "cctv12", Name: "CCTV-12 社会与法", Number: "12"},
	{ID: "cctv13", Name: "CCTV-13 新闻", Number: "13"},
	{ID: "cctvchild", Name: "CCTV-14 少儿", Number: "14"},
	{ID: "cctv15", Name: "CCTV-15 音乐", Number: "15"},
	{ID: "cctv16", Name: "CCTV-16 奥林匹克", Number: "16"},
	{ID: "cctv17", Name: "CCTV-17 农业农村", Number: "17"},
	{ID: "cctveurope", Name: "CCTV-4 中文国际（欧）", Number: "4"},
	{ID: "cctvamerica", Name: "CCTV-4 中文国际（美）", Number: "4"},
}

func (s *Server) tvChannels(w http.ResponseWriter, _ *http.Request) {
	channels := allTVChannels()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"code":    0,
		"data":    map[string]interface{}{"channels": channels},
	})
}

func (s *Server) tvRoom(w http.ResponseWriter, _ *http.Request, id string) {
	channel, ok := findTVChannel(id)
	if !ok {
		http.Error(w, "unknown TV channel", http.StatusNotFound)
		return
	}
	signals := []interface{}{}
	if yspLiveIDs[channel.ID] != "" {
		signals = append(signals, map[string]interface{}{
			"name": "央视频高清", "resolve": "/api/v2/play/tv/hd/" + url.PathEscape(channel.ID),
		})
	} else if channel.Group == "卫视直播" && channel.PID != "" && channel.Cnlid != "" {
		signals = append(signals, map[string]interface{}{
			"name": "高清直播", "resolve": "/api/v2/play/tv/cdrm/" + url.PathEscape(channel.ID),
		})
	}
	if channel.Group != "卫视直播" {
		signals = append(signals, map[string]interface{}{
			"name": "央视原线路", "resolve": "/api/v2/play/tv/live/" + url.PathEscape(channel.ID),
		})
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"code":    0,
		"data": map[string]interface{}{
			"source":  "tv",
			"status":  "live",
			"title":   channel.Name,
			"signals": signals,
		},
	})
}

func (s *Server) tvAppPlay(w http.ResponseWriter, r *http.Request, id string) {
	channel, ok := findTVChannel(id)
	if !ok || channel.Group != "卫视直播" || channel.PID == "" || channel.Cnlid == "" {
		http.NotFound(w, r)
		return
	}
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true, "data": map[string]interface{}{
				"url": "https://test.invalid/tv/weishi.m3u8", "kind": "hls-local", "status": "live",
			},
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	stream, err := s.ysp.resolveApp(ctx, channel.PID, channel.Cnlid)
	if err == nil {
		var local string
		local, err = s.createCCTVMediaSessionWithOptions(stream.url, stream.headers, true)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"success": true, "code": 0,
				"data": map[string]interface{}{"url": local, "kind": "hls-local", "status": "live"},
			})
			return
		}
	}
	writeJSON(w, http.StatusBadGateway, map[string]interface{}{
		"success": false, "code": http.StatusBadGateway,
		"message": "卫视线路暂时不可用，请重试",
	})
}

func (s *Server) tvCDRMPlay(w http.ResponseWriter, r *http.Request, id string) {
	channel, ok := findTVChannel(id)
	if !ok || channel.Group != "卫视直播" || channel.PID == "" || channel.Cnlid == "" {
		http.NotFound(w, r)
		return
	}
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true, "data": map[string]interface{}{
				"url": "https://test.invalid/tv/weishi-cdrm.m3u8", "kind": "hls-local", "status": "live",
			},
		})
		return
	}
	definition := r.URL.Query().Get("defn")
	if definition == "" {
		definition = "fhd"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	stream, err := resolveYSPCDRM(ctx, s.ysp.client, channel.PID, channel.Cnlid, definition)
	if err == nil {
		var local string
		local, err = s.createCCTVMediaSessionWithOptions(stream.url, stream.headers, true)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"success": true, "code": 0,
				"data": map[string]interface{}{"url": local, "kind": "hls-local", "status": "live"},
			})
			return
		}
	}
	writeJSON(w, http.StatusBadGateway, map[string]interface{}{
		"success": false, "code": http.StatusBadGateway,
		"message": "央视频解密线路暂时不可用，请重试",
	})
}

func (s *Server) tvWebPlay(w http.ResponseWriter, r *http.Request, id string) {
	channel, ok := findTVChannel(id)
	if !ok || channel.Group != "卫视直播" || channel.PID == "" || channel.Cnlid == "" {
		http.NotFound(w, r)
		return
	}
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true, "data": map[string]interface{}{
				"url": "https://test.invalid/tv/weishi-web.m3u8", "kind": "hls-local", "status": "live",
			},
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	definition := r.URL.Query().Get("defn")
	if definition == "" {
		definition = "fhd"
	}
	stream, err := s.ysp.resolveWebDefinition(ctx, channel.PID, channel.Cnlid, definition)
	if err == nil {
		var local string
		local, err = s.createCCTVMediaSessionWithOptions(stream.url, stream.headers, true)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"success": true, "code": 0,
				"data": map[string]interface{}{"url": local, "kind": "hls-local", "status": "live"},
			})
			return
		}
	}
	writeJSON(w, http.StatusBadGateway, map[string]interface{}{
		"success": false, "code": http.StatusBadGateway,
		"message": "卫视网页线路暂时不可用，请重试",
	})
}

func (s *Server) tvHDPlay(w http.ResponseWriter, r *http.Request, id string) {
	if yspLiveIDs[id] == "" {
		http.NotFound(w, r)
		return
	}
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true, "data": map[string]interface{}{
				"url": "https://test.invalid/tv/hd.m3u8", "kind": "hls-local", "status": "live",
			},
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	stream, err := s.ysp.resolve(ctx, id)
	if err == nil {
		var local string
		local, err = s.createCCTVMediaSessionWithOptions(stream.url, stream.headers, true)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"success": true, "code": 0,
				"data": map[string]interface{}{"url": local, "kind": "hls-local", "status": "live"},
			})
			return
		}
	}
	writeJSON(w, http.StatusBadGateway, map[string]interface{}{
		"success": false, "code": http.StatusBadGateway,
		"message": "高清线路暂时不可用，请重试或切换央视原线路",
	})
}

func (s *Server) tvPlay(w http.ResponseWriter, r *http.Request, id string) {
	if _, ok := findCCTVChannel(id); !ok {
		http.Error(w, "unknown TV channel", http.StatusNotFound)
		return
	}
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true, "code": 0,
			"data": map[string]interface{}{"url": "https://test.invalid/tv/cctv5.m3u8", "kind": "hls", "status": "live"},
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), cctvTimeout)
	defer cancel()
	streamURL, err := resolveCCTVStream(ctx, s.client, id)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]interface{}{
			"success": false,
			"code":    http.StatusBadGateway,
			"message": "央视直播线路暂时不可用，请重试",
		})
		return
	}
	manifestURL, err := s.createCCTVMediaSession(streamURL)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]interface{}{
			"success": false,
			"code":    http.StatusBadGateway,
			"message": "央视直播线路暂时不可用，请重试",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"code":    0,
		"data":    map[string]interface{}{"url": manifestURL, "kind": "hls-cdrm", "status": "live"},
	})
}

func findCCTVChannel(id string) (tvChannel, bool) {
	for _, channel := range cctvChannels {
		if channel.ID == id {
			return channel, true
		}
	}
	return tvChannel{}, false
}

func resolveCCTVStream(ctx context.Context, client *http.Client, channelID string) (string, error) {
	if _, ok := findCCTVChannel(channelID); !ok {
		return "", errors.New("unknown TV channel")
	}

	randomUID := make([]byte, 18)
	if _, err := rand.Read(randomUID); err != nil {
		return "", err
	}
	timestamp := fmt.Sprint(time.Now().UnixMilli())
	nonceValue, err := rand.Int(rand.Reader, big.NewInt(901))
	if err != nil {
		return "", err
	}
	nonce := fmt.Sprint(nonceValue.Int64() + 100)
	sum := md5.Sum([]byte(channelID + timestamp + nonce + cctvPlaySecret))
	authKey := timestamp + "-" + nonce + "-" + hex.EncodeToString(sum[:])

	query := url.Values{
		"channel": {channelID},
		"vn":      {"1"},
		"pdrm":    {"1"},
		"uid":     {base64.StdEncoding.EncodeToString(randomUID)},
		"hbss":    {timestamp},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, cctvPlayAPI+"?"+query.Encode(), nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("auth-key", authKey)
	request.Header.Set("Origin", cctvHost)
	request.Header.Set("Referer", cctvHost+"/")
	request.Header.Set("User-Agent", cctvUserAgent)
	request.Header.Set("X-Requested-With", "XMLHttpRequest")

	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("TV play API returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return "", err
	}
	var payload struct {
		Ack      string `json:"ack"`
		Manifest struct {
			HLSCDRM string `json:"hls_cdrm"`
		} `json:"manifest"`
		Backup struct {
			HLSCDRM string `json:"hls_cdrm"`
		} `json:"backup"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", errors.New("invalid TV play API response")
	}
	if payload.Ack != "yes" {
		return "", errors.New("TV play API rejected channel")
	}
	stream := payload.Manifest.HLSCDRM
	if stream == "" {
		stream = payload.Backup.HLSCDRM
	}
	parsed, err := url.Parse(stream)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "", errors.New("missing secure HLS manifest")
	}
	return strings.TrimSpace(stream), nil
}
