package server

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestYSPAppParametersSignSatelliteIDs(t *testing.T) {
	params, err := yspAppParameters("600002475", "2024054803", "c8a922f65847196e073ebca0000a7112", 1760000000)
	if err != nil {
		t.Fatal(err)
	}
	if params.Get("livepid") != "600002475" || params.Get("cnlid") != "2024054803" ||
		params.Get("defn") != "fhd" || params.Get("sphttps") != "1" {
		t.Fatalf("unexpected satellite playback parameters: %v", params)
	}
	if params.Get("guid") != "c8a922f65847196e073ebca0000a7112" ||
		params.Get("fntick") != "1760000000" || !strings.HasPrefix(params.Get("cKey"), "--01") {
		t.Fatalf("missing signed playback fields: %v", params)
	}
	encoded := strings.TrimPrefix(params.Get("cKey"), "--01")
	encoded = strings.NewReplacer("_", "+", "-", "/").Replace(encoded)
	if decoded, err := base64.RawStdEncoding.DecodeString(encoded); err != nil || len(decoded) < 32 || len(decoded)%4 != 0 {
		t.Fatalf("invalid signed playback key: %d bytes, %v", len(decoded), err)
	}
}

func TestResolveYSPAppUsesSatellitePIDAndReturnsOfficialHLS(t *testing.T) {
	var requested bool
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requested = true
		query := request.URL.Query()
		if request.Method != http.MethodGet || request.URL.Host != "bkliveinfo.ysp.cctv.cn" ||
			query.Get("livepid") != "600002475" || query.Get("cnlid") != "2024054803" ||
			!strings.HasPrefix(query.Get("cKey"), "--01") || request.Header.Get("User-Agent") != "qqlive" {
			t.Errorf("unexpected Yangshipin request: %s %s", request.Method, request.URL.Redacted())
		}
		body := `{"iretcode":0,"playurl":"https://live.cctv.cn/satellite/index.m3u8","extended_param":"&source=app","http_header":{"X-Stream-Test":"ok"}}`
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}

	stream, err := resolveYSPApp(context.Background(), client, "600002475", "2024054803")
	if err != nil {
		t.Fatal(err)
	}
	if !requested {
		t.Fatal("Yangshipin app endpoint was not requested")
	}
	if stream.url != "https://live.cctv.cn/satellite/index.m3u8?source=app" ||
		stream.headers.Get("X-Stream-Test") != "ok" || stream.headers.Get("Referer") != yspAppReferer {
		t.Fatalf("unexpected resolved stream: url=%q headers=%v", stream.url, stream.headers)
	}
}

func TestYSPAppResolverRejectsUntrustedMediaHosts(t *testing.T) {
	for _, value := range []string{
		"http://live.cctv.cn/live.m3u8",
		"https://cctv.cn.evil.example/live.m3u8",
		"https://user@live.cctv.cn/live.m3u8",
		"https://example.org/live.m3u8",
	} {
		if err := validateYSPAppPlaybackURL(value); err == nil {
			t.Fatalf("expected media URL to be rejected: %q", value)
		}
	}
}

func TestYSPAppResolveRejectsChannelError(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := `{"iretcode":-1,"msg":"channel unavailable"}`
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}
	if _, err := resolveYSPApp(context.Background(), client, "600002475", "2024054803"); err == nil {
		t.Fatal("expected upstream channel error")
	}
}

func TestYSPChannelSnapshotContainsAllSatelliteEntries(t *testing.T) {
	if len(weishiChannels) != 26 {
		t.Fatalf("satellite channel count=%d want=26 from the current official catalog", len(weishiChannels))
	}
	seen := make(map[string]bool, len(weishiChannels))
	for _, channel := range weishiChannels {
		if !strings.HasPrefix(channel.ID, "weishi-") || channel.Group != "卫视直播" ||
			channel.PID == "" || channel.Cnlid == "" || seen[channel.ID] {
			t.Fatalf("invalid satellite channel entry: %+v", channel)
		}
		seen[channel.ID] = true
	}
}

func TestLiveYSPAppResolverSmoke(t *testing.T) {
	if os.Getenv("KAFEI_LIVE_YSP_TEST") != "1" {
		t.Skip("set KAFEI_LIVE_YSP_TEST=1 to call the official playback endpoint")
	}
	channel := weishiChannels[0]
	for _, candidate := range weishiChannels {
		if candidate.Name == "湖南卫视" {
			channel = candidate
			break
		}
	}
	resolver := newYSPResolver(t.TempDir())
	defer resolver.close()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	stream, err := resolver.resolveApp(ctx, channel.PID, channel.Cnlid)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(stream.url)
	if err != nil {
		t.Fatal(err)
	}
	requestURL := parsed
	var playlist []byte
	for depth := 0; depth < 3; depth++ {
		playlist, err = liveYSPFetch(ctx, resolver.client, requestURL, stream.headers)
		if err != nil {
			t.Fatalf("official stream host=%s failed to load playlist: %v", requestURL.Hostname(), err)
		}
		if !strings.HasPrefix(strings.TrimSpace(string(playlist)), "#EXTM3U") {
			t.Fatalf("official stream host=%s did not return an HLS playlist", requestURL.Hostname())
		}
		resource, variant := firstYSPPlaylistResource(string(playlist), requestURL)
		if resource == nil {
			t.Fatalf("official stream host=%s playlist had no media resource", requestURL.Hostname())
		}
		if variant || strings.HasSuffix(strings.ToLower(resource.Path), ".m3u8") {
			requestURL = resource
			continue
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, resource.String(), nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header = stream.headers.Clone()
		request.Header.Set("Accept", "*/*")
		request.Header.Set("Accept-Encoding", "identity")
		response, err := resolver.client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		prefix := make([]byte, 1024)
		n, readErr := response.Body.Read(prefix)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
			t.Fatalf("official stream host=%s first segment returned HTTP %d", resource.Hostname(), response.StatusCode)
		}
		if n == 0 && readErr != io.EOF {
			t.Fatalf("official stream host=%s first segment was empty", resource.Hostname())
		}
		t.Logf("official app route returned an HLS playlist and first media segment from %s", parsed.Hostname())
		return
	}
	t.Fatal("official app route HLS nesting exceeded three playlists")
}

func TestLiveYSPAllSatelliteChannelAccess(t *testing.T) {
	if os.Getenv("KAFEI_LIVE_YSP_ALL_CHANNELS") != "1" {
		t.Skip("set KAFEI_LIVE_YSP_ALL_CHANNELS=1 to check every satellite channel")
	}
	resolver := newYSPResolver(t.TempDir())
	defer resolver.close()
	failures := make([]string, 0)
	for _, channel := range weishiChannels {
		stream, err := resolver.resolveApp(context.Background(), channel.PID, channel.Cnlid)
		if err != nil {
			failures = append(failures, channel.Name+": "+err.Error())
			continue
		}
		if err := validateYSPAppPlaybackURL(stream.url); err != nil {
			failures = append(failures, channel.Name+": invalid playback address")
		}
	}
	if len(failures) > 0 {
		t.Fatalf("%d of %d satellite channels did not return an official playback address: %s",
			len(failures), len(weishiChannels), strings.Join(failures, "; "))
	}
	t.Logf("all %d satellite channels returned an official playback address", len(weishiChannels))
}
