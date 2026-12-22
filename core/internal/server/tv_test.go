package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	product "cc.kafeizhibo.tv"
)

func TestTVChannelsAndRoom(t *testing.T) {
	s := New(product.Load(), "test", "tv-fixture", true)

	channelsResponse := httptest.NewRecorder()
	s.ServeHTTP(channelsResponse, httptest.NewRequest(http.MethodGet, "/api/v2/tv/channels", nil))
	if channelsResponse.Code != http.StatusOK {
		t.Fatalf("channels status=%d body=%s", channelsResponse.Code, channelsResponse.Body.String())
	}
	var channelsPayload struct {
		Data struct {
			Channels []tvChannel `json:"channels"`
		} `json:"data"`
	}
	if err := json.Unmarshal(channelsResponse.Body.Bytes(), &channelsPayload); err != nil {
		t.Fatal(err)
	}
	if len(channelsPayload.Data.Channels) != len(cctvChannels)+len(weishiChannels) {
		t.Fatalf("channel count=%d want=%d", len(channelsPayload.Data.Channels), len(cctvChannels)+len(weishiChannels))
	}

	roomResponse := httptest.NewRecorder()
	s.ServeHTTP(roomResponse, httptest.NewRequest(http.MethodGet, "/api/v2/room/tv/cctv5", nil))
	if roomResponse.Code != http.StatusOK || !strings.Contains(roomResponse.Body.String(), "/api/v2/play/tv/live/cctv5") {
		t.Fatalf("room status=%d body=%s", roomResponse.Code, roomResponse.Body.String())
	}

	weishi := weishiChannels[0]
	weishiRoomResponse := httptest.NewRecorder()
	s.ServeHTTP(weishiRoomResponse, httptest.NewRequest(http.MethodGet, "/api/v2/room/tv/"+weishi.ID, nil))
	if weishiRoomResponse.Code != http.StatusOK || !strings.Contains(weishiRoomResponse.Body.String(), `"name":"高清直播"`) ||
		!strings.Contains(weishiRoomResponse.Body.String(), "/api/v2/play/tv/cdrm/"+weishi.ID) {
		t.Fatalf("satellite room status=%d body=%s", weishiRoomResponse.Code, weishiRoomResponse.Body.String())
	}
	if strings.Contains(weishiRoomResponse.Body.String(), "/api/v2/play/tv/web/") ||
		strings.Contains(weishiRoomResponse.Body.String(), "/api/v2/play/tv/app/") ||
		strings.Contains(weishiRoomResponse.Body.String(), "央视频解密线路") ||
		strings.Contains(weishiRoomResponse.Body.String(), "央视频源") {
		t.Fatalf("satellite room exposes an obsolete source: %s", weishiRoomResponse.Body.String())
	}

	unknownResponse := httptest.NewRecorder()
	s.ServeHTTP(unknownResponse, httptest.NewRequest(http.MethodGet, "/api/v2/room/tv/not-a-channel", nil))
	if unknownResponse.Code != http.StatusNotFound {
		t.Fatalf("unknown channel status=%d", unknownResponse.Code)
	}
}

func TestTVAppPlaybackUsesYangshipinAppResolver(t *testing.T) {
	s := New(product.Load(), "test", "tv-app-playback", false)
	s.ysp.client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet || request.URL.Host != "bkliveinfo.ysp.cctv.cn" ||
			request.URL.Query().Get("livepid") != weishiChannels[0].PID ||
			request.URL.Query().Get("cnlid") != weishiChannels[0].Cnlid {
			t.Errorf("unexpected satellite request: %s %s", request.Method, request.URL.Redacted())
		}
		body := `{"iretcode":0,"playurl":"https://live.cctv.cn/satellite/index.m3u8","http_header":{"UID":"test-device"}}`
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}
	response := httptest.NewRecorder()
	s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/play/tv/app/"+weishiChannels[0].ID, nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"kind":"hls-local"`) {
		t.Fatalf("satellite playback status=%d body=%s", response.Code, response.Body.String())
	}
	var payload struct {
		Data struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(strings.TrimPrefix(payload.Data.URL, "/media/cctv/"), "/")
	if len(parts) != 2 || parts[1] != "manifest" {
		t.Fatalf("expected local HLS manifest URL, got %q", payload.Data.URL)
	}
	manifest, headers, passthrough, ok := s.cctvAssetRequest(parts[0], parts[1])
	if !ok || manifest != "https://live.cctv.cn/satellite/index.m3u8" ||
		headers.Get("UID") != "test-device" || !passthrough {
		t.Fatalf("unexpected satellite media session: manifest=%q headers=%v passthrough=%t ok=%t",
			manifest, headers, passthrough, ok)
	}
}

func TestTVPlaybackSignsOfficialRequestAndReturnsHLSURL(t *testing.T) {
	s := New(product.Load(), "test", "tv-playback", false)
	s.client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet || request.URL.Host != "vdnx.live.cntv.cn" || request.URL.Path != "/api/v3/vdn/live" {
			t.Errorf("unexpected request: %s %s", request.Method, request.URL)
		}
		query := request.URL.Query()
		if query.Get("channel") != "cctv5" || query.Get("vn") != "1" || query.Get("pdrm") != "1" || query.Get("uid") == "" {
			t.Errorf("unexpected query: %v", query)
		}
		authParts := strings.Split(request.Header.Get("auth-key"), "-")
		if len(authParts) != 3 || query.Get("hbss") != authParts[0] {
			t.Errorf("invalid auth-key header: %q", request.Header.Get("auth-key"))
		} else if timestamp, err := strconv.ParseInt(authParts[0], 10, 64); err != nil || timestamp <= 0 {
			t.Errorf("invalid timestamp %q", authParts[0])
		} else if nonce, err := strconv.Atoi(authParts[1]); err != nil || nonce < 100 || nonce > 1000 {
			t.Errorf("invalid nonce %q", authParts[1])
		} else if request.Header.Get("Referer") != cctvHost+"/" || request.Header.Get("User-Agent") != cctvUserAgent {
			t.Errorf("missing playback request headers: %v", request.Header)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"ack":"yes","manifest":{"hls_cdrm":"https://cdn.example/live.m3u8"}}`)),
			Request:    request,
		}, nil
	})}

	response := httptest.NewRecorder()
	s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/play/tv/live/cctv5", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var payload struct {
		Data struct {
			URL  string `json:"url"`
			Kind string `json:"kind"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.Kind != "hls-cdrm" {
		t.Fatalf("playback kind=%q want hls-cdrm", payload.Data.Kind)
	}
	parts := strings.Split(strings.TrimPrefix(payload.Data.URL, "/media/cctv/"), "/")
	if len(parts) != 2 || parts[1] != "manifest" {
		t.Fatalf("expected local HLS manifest URL, got %q", payload.Data.URL)
	}
	manifest, ok := s.cctvAssetURL(parts[0], parts[1])
	if !ok || manifest != "https://cdn.example/live.m3u8" {
		t.Fatalf("session manifest=%q found=%t", manifest, ok)
	}
}

func TestTVPlaybackRejectsNonHTTPSManifest(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"ack":"yes","manifest":{"hls_cdrm":%q}}`, "http://cdn.example/live.m3u8"))),
			Request:    request,
		}, nil
	})}
	if _, err := resolveCCTVStream(httptest.NewRequest(http.MethodGet, "/", nil).Context(), client, "cctv5"); err == nil {
		t.Fatal("expected insecure manifest to be rejected")
	}
}
