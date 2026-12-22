package server

import (
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestYSPWebSigningParameters(t *testing.T) {
	first := map[string]string{"pid": "123", "guid": "abc", "appid": "ysp_pc", "rand_str": "xyz"}
	second := map[string]string{"rand_str": "xyz", "appid": "ysp_pc", "guid": "abc", "pid": "123"}
	if yspWebCanonicalQuery(first) != yspWebCanonicalQuery(second) ||
		yspWebSignature(first, yspWebAuthSalt) != yspWebSignature(second, yspWebAuthSalt) {
		t.Fatal("Yangshipin signing must not depend on map iteration order")
	}
	if got := yspWebCKey("2024054803", "1760000000", "guid"); !strings.HasPrefix(got, "--01") || len(got)%2 != 0 {
		t.Fatalf("invalid web cKey encoding, length=%d", len(got))
	}
	ticket := yspWebTicket("600002475", "1760000000", "guid")
	if decoded, err := hex.DecodeString(ticket); err != nil || len(decoded) == 0 {
		t.Fatalf("invalid web ticket encoding: %q", ticket)
	}
	wasm := make([]byte, 20<<10)
	copy(wasm, []byte{0, 97, 115, 109})
	if !validYSPWebWASM(wasm) || validYSPWebWASM(wasm[:4]) {
		t.Fatal("Wasm validation must check both the magic and supported size")
	}
}

func TestYSPWebChannelLogoHostValidation(t *testing.T) {
	valid := "https://resources.yangshipin.cn/assets/oms/image/202306/logo.png?imageMogr2/format/webp"
	for _, value := range []string{
		valid,
		"https://resources.yangshipin.cn.evil.example/assets/oms/image/logo.png",
		"http://resources.yangshipin.cn/assets/oms/image/logo.png",
		"https://user@resources.yangshipin.cn/assets/oms/image/logo.png",
	} {
		if got := validYSPLogoURL(value); got != (value == valid) {
			t.Fatalf("validYSPLogoURL(%q)=%t", value, got)
		}
	}
}

func TestYSPWebOpenTokenUsesProvidedWebEndpoint(t *testing.T) {
	endpoint, err := url.Parse(yspWebOpenToken)
	if err != nil {
		t.Fatal(err)
	}
	if got := endpoint.Scheme + "://" + endpoint.Host + endpoint.Path; got != "https://h5access.yangshipin.cn/web/open/token" {
		t.Fatalf("web signing token endpoint=%q", got)
	}
}

func TestYSPWebDefinitionAllowlist(t *testing.T) {
	for _, definition := range []string{"fhd", "shd", "sfhd"} {
		if !validYSPWebDefinition(definition) {
			t.Fatalf("expected supported definition %q", definition)
		}
	}
	for _, definition := range []string{"", "hd", "sd", "unknown"} {
		if validYSPWebDefinition(definition) {
			t.Fatalf("unexpectedly allowed definition %q", definition)
		}
	}
}

func TestLiveYSPWebSignerCompatibility(t *testing.T) {
	if os.Getenv("KAFEI_LIVE_YSP_WEB_TEST") != "1" {
		t.Skip("set KAFEI_LIVE_YSP_WEB_TEST=1 to compare the official web signature module")
	}
	resolver := newYSPResolver(t.TempDir())
	defer resolver.close()
	wasm, err := resolver.yspWebKeygen(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := newYSPWebSigner(context.Background(), wasm)
	if err != nil {
		t.Fatal(err)
	}
	defer signer.close()
	state := map[string]string{
		"guid": "fixed_guid", "token": "", "input": "", "yspappid": "519748109",
		"ts": "1760000000000", "version": "v1", "query": "object",
	}
	tokenRandom, err := signer.call("get_token_rnd", state)
	if err != nil {
		t.Fatal(err)
	}
	if tokenRandom != "6604c35ea8cefb8d5cbacbbca9d06d83" {
		t.Fatalf("token random differs from the supplied JS implementation: %s", tokenRandom)
	}
	state["token"] = "fixed_token"
	state["input"] = "fixed-input"
	signature, err := signer.call("get_signature", state)
	if err != nil {
		t.Fatal(err)
	}
	if signature != "479e8f2919045cdc73fb41c332d1a85f" {
		t.Fatalf("SDK signature differs from the supplied JS implementation: %s", signature)
	}
}

func TestLiveYSPWebResolverSmoke(t *testing.T) {
	if os.Getenv("KAFEI_LIVE_YSP_WEB_TEST") != "1" {
		t.Skip("set KAFEI_LIVE_YSP_WEB_TEST=1 to call the official Yangshipin web playback endpoints")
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
	stream, err := resolver.resolveWeb(ctx, channel.PID, channel.Cnlid)
	if err != nil {
		t.Fatal(err)
	}
	client, err := newYSPWebClient(resolver.client)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()

	manifestURL, err := url.Parse(stream.url)
	if err != nil {
		t.Fatal(err)
	}
	playlist, err := liveYSPFetch(ctx, client, manifestURL, stream.headers)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(playlist)), "#EXTM3U") {
		t.Fatalf("web source host=%s did not return an HLS playlist", manifestURL.Hostname())
	}

	baseURL := manifestURL
	for depth := 0; depth < 3; depth++ {
		resource, variant := firstYSPPlaylistResource(string(playlist), baseURL)
		if resource == nil {
			t.Fatal("web source playlist had no media resource")
		}
		if variant || strings.HasSuffix(strings.ToLower(resource.Path), ".m3u8") {
			playlist, err = liveYSPFetch(ctx, client, resource, stream.headers)
			if err != nil {
				t.Fatal(err)
			}
			baseURL = resource
			continue
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, resource.String(), nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header = stream.headers.Clone()
		request.Header.Set("Range", "bytes=0-1023")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		prefix := make([]byte, 1024)
		n, readErr := response.Body.Read(prefix)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
			t.Fatalf("web source host=%s returned HTTP %d for first segment", manifestURL.Hostname(), response.StatusCode)
		}
		if n == 0 && readErr != io.EOF {
			t.Fatalf("web source host=%s returned an empty first segment", manifestURL.Hostname())
		}
		t.Logf("Yangshipin web route returned an HLS playlist and first media segment from %s", manifestURL.Hostname())
		return
	}
	t.Fatal("web source HLS nesting exceeded three playlists")
}

func liveYSPFetch(ctx context.Context, client *http.Client, target *url.URL, headers http.Header) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header = headers.Clone()
	request.Header.Set("Accept", "*/*")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, io.ErrUnexpectedEOF
	}
	return io.ReadAll(io.LimitReader(response.Body, 2<<20))
}

func firstYSPPlaylistResource(playlist string, baseURL *url.URL) (*url.URL, bool) {
	variant := false
	for _, raw := range strings.Split(playlist, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			variant = true
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		resolved, err := baseURL.Parse(line)
		if err != nil {
			return nil, false
		}
		return resolved, variant
	}
	return nil, false
}
