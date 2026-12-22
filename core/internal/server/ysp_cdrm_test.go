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

func TestYSPCDRMMaterialAndSigning(t *testing.T) {
	material, err := yspCDRMDecodeMaterial()
	if err != nil {
		t.Fatal(err)
	}
	if len(material.key) != 16 || material.platform == "" || material.pkg == "" {
		t.Fatalf("decoded CDRM material is incomplete: platform=%q package=%q key_bytes=%d",
			material.platform, material.pkg, len(material.key))
	}
	params, err := yspCDRMParameters("600002309", "2024052703", "fhd", 1760000000)
	if err != nil {
		t.Fatal(err)
	}
	if params.Get("livepid") != "600002309" || params.Get("cnlid") != "2024052703" ||
		params.Get("stream") != "3" || params.Get("defn") != "fhd" ||
		!strings.HasPrefix(params.Get("cKey"), "--01") {
		t.Fatalf("unexpected CDRM signing parameters: %v", params)
	}
	encoded := strings.TrimPrefix(params.Get("cKey"), "--01")
	encoded = strings.NewReplacer("_", "+", "-", "/").Replace(encoded)
	if decoded, err := base64RawDecode(encoded); err != nil || len(decoded) < 32 {
		t.Fatalf("invalid CDRM signing key payload: bytes=%d err=%v", len(decoded), err)
	}
}

func TestResolveYSPCDRMUsesSignedOfficialRequest(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		query := request.URL.Query()
		if request.Method != http.MethodGet || request.URL.Host != "liveinfo.ysp.cctv.cn" ||
			query.Get("livepid") != "600002309" || query.Get("cnlid") != "2024052703" ||
			query.Get("stream") != "3" || !strings.HasPrefix(query.Get("cKey"), "--01") ||
			request.Header.Get("User-Agent") != "qqlive" {
			t.Errorf("unexpected CDRM request: %s %s", request.Method, request.URL.Redacted())
		}
		body := `{"iretcode":0,"playurl":"https://live.cctv.cn/satellite/index.m3u8","extended_param":"&source=cdrm","http_header":{"X-Stream-Test":"ok"}}`
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}
	stream, err := resolveYSPCDRM(context.Background(), client, "600002309", "2024052703", "fhd")
	if err != nil {
		t.Fatal(err)
	}
	if stream.url != "https://live.cctv.cn/satellite/index.m3u8?source=cdrm" ||
		stream.headers.Get("X-Stream-Test") != "ok" || stream.headers.Get("Referer") != yspAppReferer {
		t.Fatalf("unexpected CDRM stream: url=%q headers=%v", stream.url, stream.headers)
	}
}

func TestYSPCDRMRejectsInvalidChannelOrDefinition(t *testing.T) {
	client := &http.Client{}
	for _, test := range []struct {
		pid, cnlid, definition string
	}{
		{"x", "2024052703", "fhd"},
		{"600002309", "x", "fhd"},
		{"600002309", "2024052703", "uhd"},
	} {
		if _, err := resolveYSPCDRM(context.Background(), client, test.pid, test.cnlid, test.definition); err == nil {
			t.Fatalf("expected invalid parameters to be rejected: %+v", test)
		}
	}
}

func TestLiveYSPCDRMResolverSmoke(t *testing.T) {
	if os.Getenv("KAFEI_LIVE_YSP_CDRM_TEST") != "1" {
		t.Skip("set KAFEI_LIVE_YSP_CDRM_TEST=1 to call the official Yangshipin CDRM playback endpoints")
	}
	channel := weishiChannels[0]
	for _, candidate := range weishiChannels {
		if candidate.Name == "湖南卫视" {
			channel = candidate
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	resolver := newYSPResolver(t.TempDir())
	defer resolver.close()
	stream, err := resolveYSPCDRM(ctx, resolver.client, channel.PID, channel.Cnlid, "fhd")
	if err != nil {
		t.Fatal(err)
	}
	manifestURL, err := url.Parse(stream.url)
	if err != nil {
		t.Fatal(err)
	}
	playlist, err := liveYSPFetch(ctx, resolver.client, manifestURL, stream.headers)
	if err != nil {
		t.Fatalf("CDRM source host=%s failed to load playlist: %v", manifestURL.Hostname(), err)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(playlist)), "#EXTM3U") {
		t.Fatalf("CDRM source host=%s did not return an HLS playlist", manifestURL.Hostname())
	}
	resource, variant := firstYSPPlaylistResource(string(playlist), manifestURL)
	if resource == nil || variant || strings.HasSuffix(strings.ToLower(resource.Path), ".m3u8") {
		t.Fatalf("CDRM source host=%s did not return a direct media playlist", manifestURL.Hostname())
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, resource.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = stream.headers.Clone()
	request.Header.Set("Accept-Encoding", "identity")
	response, err := resolver.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	prefix := make([]byte, 1024)
	n, readErr := response.Body.Read(prefix)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		t.Fatalf("CDRM source host=%s first segment returned HTTP %d", resource.Hostname(), response.StatusCode)
	}
	if n == 0 && readErr != io.EOF {
		t.Fatalf("CDRM source host=%s first segment was empty", resource.Hostname())
	}
	t.Logf("Yangshipin CDRM returned an HLS playlist and first media segment from %s", manifestURL.Hostname())
}

func base64RawDecode(value string) ([]byte, error) {
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
}
