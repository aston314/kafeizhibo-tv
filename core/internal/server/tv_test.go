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
	if len(channelsPayload.Data.Channels) != len(cctvChannels) {
		t.Fatalf("channel count=%d want=%d", len(channelsPayload.Data.Channels), len(cctvChannels))
	}

	roomResponse := httptest.NewRecorder()
	s.ServeHTTP(roomResponse, httptest.NewRequest(http.MethodGet, "/api/v2/room/tv/cctv5", nil))
	if roomResponse.Code != http.StatusOK || !strings.Contains(roomResponse.Body.String(), "/api/v2/play/tv/live/cctv5") {
		t.Fatalf("room status=%d body=%s", roomResponse.Code, roomResponse.Body.String())
	}

	unknownResponse := httptest.NewRecorder()
	s.ServeHTTP(unknownResponse, httptest.NewRequest(http.MethodGet, "/api/v2/room/tv/not-a-channel", nil))
	if unknownResponse.Code != http.StatusNotFound {
		t.Fatalf("unknown channel status=%d", unknownResponse.Code)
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
