package server

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestRewriteCCTVPlaylistRegistersRelativeAssets(t *testing.T) {
	s := &Server{tvSessions: make(map[string]*cctvMediaSession)}
	manifestURL := "https://cdn.example/live/master.m3u8"
	localManifest, err := s.createCCTVMediaSession(manifestURL)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSuffix(strings.TrimPrefix(localManifest, "/media/cctv/"), "/manifest")

	playlistURL := "https://cdn.example/live/720p/index.m3u8"
	playlist := []byte("#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:4,\nsegment-001.ts\n")
	rewritten, err := s.rewriteCCTVPlaylist(token, playlistURL, playlist)
	if err != nil {
		t.Fatal(err)
	}
	text := string(rewritten)
	if strings.Contains(text, "https://cdn.example") {
		t.Fatalf("playlist still contains remote URLs: %s", text)
	}

	lines := strings.Split(text, "\n")
	if len(lines) < 4 {
		t.Fatalf("unexpected rewritten playlist: %s", text)
	}
	mapURI := cctvURIAttribute.FindStringSubmatch(lines[1])
	if len(mapURI) < 3 {
		t.Fatalf("rewritten EXT-X-MAP URI missing: %s", lines[1])
	}
	mapURL := mapURI[2]
	segmentURL := lines[3]
	for _, localURL := range []string{mapURL, segmentURL} {
		parsed, err := url.Parse(localURL)
		if err != nil || !strings.HasPrefix(parsed.Path, "/media/cctv/"+token+"/") {
			t.Fatalf("asset URI is not local: %q", localURL)
		}
	}

	mapKey := strings.TrimPrefix(mapURL, "/media/cctv/"+token+"/")
	if remote, ok := s.cctvAssetURL(token, mapKey); !ok || remote != "https://cdn.example/live/720p/init.mp4" {
		t.Fatalf("map asset URL=%q found=%t", remote, ok)
	}
	segmentKey := strings.TrimPrefix(segmentURL, "/media/cctv/"+token+"/")
	if remote, ok := s.cctvAssetURL(token, segmentKey); !ok || remote != "https://cdn.example/live/720p/segment-001.ts" {
		t.Fatalf("segment asset URL=%q found=%t", remote, ok)
	}
}

func TestCCTVMediaRouteProxiesPlaylistAndTransportStream(t *testing.T) {
	s := &Server{
		tvSessions: make(map[string]*cctvMediaSession),
		mediaClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			var body []byte
			contentType := "application/vnd.apple.mpegurl"
			switch request.URL.Path {
			case "/live/index.m3u8":
				body = []byte("#EXTM3U\n#EXTINF:4,\nsegment.ts\n")
			case "/live/segment.ts":
				body = bytes.Repeat([]byte{0xff}, cctvTSPacketSize)
				body[0] = 0x47
				body[1] = 0x21
				body[2] = 0x00 // PID 0x100, with payload-unit start indicator.
				body[3] = 0x10
				contentType = "video/mp2t"
			default:
				t.Errorf("unexpected upstream URL: %s", request.URL)
				return nil, io.ErrUnexpectedEOF
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{contentType}},
				Body:       io.NopCloser(bytes.NewReader(body)),
				Request:    request,
			}, nil
		})},
	}
	manifestURL, err := s.createCCTVMediaSession("https://cdn.example/live/index.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSuffix(strings.TrimPrefix(manifestURL, "/media/cctv/"), "/manifest")

	manifestResponse := httptestResponse(s, manifestURL)
	if manifestResponse.Code != http.StatusOK {
		t.Fatalf("manifest status=%d body=%s", manifestResponse.Code, manifestResponse.Body.String())
	}
	if strings.Contains(manifestResponse.Body.String(), "https://cdn.example") {
		t.Fatalf("manifest still contains remote URL: %s", manifestResponse.Body.String())
	}
	segmentPath := strings.TrimSpace(strings.Split(manifestResponse.Body.String(), "\n")[2])
	segmentResponse := httptestResponse(s, segmentPath)
	if segmentResponse.Code != http.StatusOK {
		t.Fatalf("segment status=%d body=%s", segmentResponse.Code, segmentResponse.Body.String())
	}
	if got := segmentResponse.Header().Get("Content-Type"); got != "video/mp2t" {
		t.Fatalf("segment content type=%q", got)
	}
	if got := segmentResponse.Header().Get("X-CCTV-Video-PID"); got != "256" {
		t.Fatalf("video PID diagnostic=%q", got)
	}
	if got := segmentResponse.Header().Get("X-CCTV-Mode"); got != "-1" {
		t.Fatalf("mode diagnostic=%q", got)
	}
	if got := segmentResponse.Body.Bytes(); len(got) != cctvTSPacketSize || got[0] != 0x47 {
		t.Fatalf("unexpected proxied transport stream: %d bytes", len(got))
	}
	if _, ok := s.cctvAssetURL(token, strings.TrimPrefix(segmentPath, "/media/cctv/"+token+"/")); !ok {
		t.Fatal("proxied segment was not registered in its playback session")
	}
}

func httptestResponse(s *Server, path string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	return response
}

func TestCCTVStandardHLSBypassesTransformAndSupportsRanges(t *testing.T) {
	// A normal media payload must be returned byte for byte, including bytes
	// which resemble an encrypted MPEG-TS packet.
	body := bytes.Repeat([]byte{0x47, 0xff, 0xaa, 0x10}, 188)
	s := &Server{tvSessions: make(map[string]*cctvMediaSession)}
	s.mediaClient = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Header.Get("Authorization") != "Bearer own-session" || request.Header.Get("Range") != "bytes=0-751" {
			t.Errorf("session and range headers lost")
		}
		return &http.Response{StatusCode: 206, Request: request,
			Header: http.Header{"Content-Type": {"video/mp2t"}, "Content-Range": {"bytes 0-751/1504"}, "Accept-Ranges": {"bytes"}},
			Body:   io.NopCloser(bytes.NewReader(body))}, nil
	})}
	local, err := s.createCCTVMediaSessionWithOptions("https://media.example/live.m3u8",
		http.Header{"Authorization": {"Bearer own-session"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Split(strings.TrimPrefix(local, "/media/cctv/"), "/")[0]
	asset, err := s.registerCCTVAsset(token, "https://media.example/segment.ts")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, asset, nil)
	req.Header.Set("Range", "bytes=0-751")
	out := httptest.NewRecorder()
	s.ServeHTTP(out, req)
	if out.Code != 206 || out.Header().Get("Content-Range") != "bytes 0-751/1504" ||
		!bytes.Equal(out.Body.Bytes(), body) || out.Header().Get("X-CCTV-Mode") != "" {
		t.Fatalf("ordinary HLS was transformed or range metadata lost: %d %v", out.Code, out.Header())
	}
}

func TestCCTVSessionCredentialsStayOnMediaOrigin(t *testing.T) {
	s := &Server{tvSessions: make(map[string]*cctvMediaSession)}
	local, err := s.createCCTVMediaSessionWithOptions("https://media.example/live.m3u8",
		http.Header{"Authorization": {"Bearer own-session"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Split(strings.TrimPrefix(local, "/media/cctv/"), "/")[0]
	asset, err := s.registerCCTVAsset(token, "https://other.example/init.mp4")
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimPrefix(asset, "/media/cctv/"+token+"/")
	_, headers, passthrough, ok := s.cctvAssetRequest(token, key)
	if !ok || !passthrough || len(headers) != 0 {
		t.Fatalf("credentials crossed an origin: %v", headers)
	}
}

func TestCCTVTVProtocolHTTPExceptionKeepsLegacyStrict(t *testing.T) {
	s := &Server{tvSessions: make(map[string]*cctvMediaSession)}
	if _, err := s.createCCTVMediaSession("http://livews-tpgq.cctv.cn/live.m3u8"); err == nil {
		t.Fatal("old route must keep its HTTPS requirement")
	}
	for _, invalid := range []string{"http://untrusted.example/live.m3u8", "http://livews.cctv.cn.evil.example/live.m3u8",
		"http://user:pass@livews.cctv.cn/live.m3u8", "http://livews.cctv.cn:8080/live.m3u8"} {
		if _, err := s.createCCTVMediaSessionWithOptions(invalid, nil, true); err == nil {
			t.Fatalf("HTTP exception accepted %s", invalid)
		}
	}
	local, err := s.createCCTVMediaSessionWithOptions("http://livews-tpgq.cctv.cn/live.m3u8", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Split(strings.TrimPrefix(local, "/media/cctv/"), "/")[0]
	if _, err := s.rewriteCCTVPlaylist(token, "http://livews-tpgq.cctv.cn/live.m3u8",
		[]byte("#EXTM3U\n#EXTINF:4,\nsegment.ts\n")); err != nil {
		t.Fatal("official HTTP media references were rejected")
	}
}

func TestCCTVRedirectDropsSessionHeadersOutsideOriginalOrigin(t *testing.T) {
	s := &Server{tvSessions: make(map[string]*cctvMediaSession)}
	var foreignHeaders http.Header
	s.mediaClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "media.example" {
			return &http.Response{StatusCode: 302, Request: r,
				Header: http.Header{"Location": {"https://other.example/live.m3u8"}},
				Body:   io.NopCloser(strings.NewReader(""))}, nil
		}
		foreignHeaders = r.Header.Clone()
		return &http.Response{StatusCode: 200, Request: r, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader("#EXTM3U\n#EXTINF:4,\nsegment.ts\n"))}, nil
	})}
	local, err := s.createCCTVMediaSessionWithOptions("https://media.example/live.m3u8",
		http.Header{"Authorization": {"Bearer own-session"}, "Uid": {"installation"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	out := httptestResponse(s, local)
	if out.Code != 200 || foreignHeaders.Get("Authorization") != "" || foreignHeaders.Get("UID") != "" {
		t.Fatalf("redirect leaked session headers or failed: %d", out.Code)
	}
	token := strings.Split(strings.TrimPrefix(local, "/media/cctv/"), "/")[0]
	asset := strings.TrimSpace(strings.Split(out.Body.String(), "\n")[2])
	remote, _ := s.cctvAssetURL(token, strings.TrimPrefix(asset, "/media/cctv/"+token+"/"))
	if remote != "https://other.example/segment.ts" {
		t.Fatalf("relative segment resolved against wrong redirect origin: %s", remote)
	}
}
