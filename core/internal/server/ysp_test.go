package server

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	product "cc.kafeizhibo.tv"
)

func TestTVHDSourcePrecedesOriginalOnlyForSupportedChannels(t *testing.T) {
	s := New(product.Load(), "test", "hd-order", true)
	t.Cleanup(s.Close)
	for _, channel := range cctvChannels {
		response := httptestResponse(s, "/api/v2/room/tv/"+channel.ID)
		var payload struct {
			Data struct {
				Signals []struct{ Name, Resolve string } `json:"signals"`
			} `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		signals := payload.Data.Signals
		if yspLiveIDs[channel.ID] != "" {
			if len(signals) != 2 || signals[0].Resolve != "/api/v2/play/tv/hd/"+channel.ID ||
				signals[1].Resolve != "/api/v2/play/tv/live/"+channel.ID {
				t.Fatalf("%s: HD must precede original: %+v", channel.ID, signals)
			}
		} else if len(signals) != 1 || signals[0].Resolve != "/api/v2/play/tv/live/"+channel.ID {
			t.Fatalf("%s: missing HD mapping must keep original only: %+v", channel.ID, signals)
		}
	}
}

func newMockYSP(t *testing.T) (*yspResolver, *atomic.Int32) {
	t.Helper()
	t.Setenv("KAFEI_TV_DEVICE", `{"model":"Test TV","brand":"test","screen_param":"1920-1080-160","resolution":"1920*1080"}`)
	r := newYSPResolver(t.TempDir())
	t.Cleanup(r.close)
	var calls atomic.Int32
	const key = "own-session-key"
	encrypt := func(value, key string) string {
		encrypted, err := yspEncrypt(value, key)
		if err != nil {
			t.Fatal(err)
		}
		return encrypted
	}
	r.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls.Add(1)
		var response interface{}
		if request.Header.Get("X-Timestamp") == "" || request.Header.Get("X-Nonce") == "" {
			t.Error("request lost session timestamp/nonce")
		}
		switch request.URL.Path {
		case "/gsnw/api/app/start/v1/01":
			if request.Header.Get("UID") != "" {
				t.Error("initial request must not reuse another session")
			}
			fingerprint := request.Header.Get("X-Fingerprint")
			response = map[string]interface{}{"data": map[string]string{"key": encrypt(key, fingerprint[:32])}}
		case "/cloudps/wssapi/device/v2/get":
			response = map[string]interface{}{"result": 601}
		case "/cloudps/wssapi/device/v2/register":
			response = map[string]interface{}{"result": 0, "data": map[string]string{"guid": "own-cloud-guid"}}
		case "/das/app/data/message/single":
			response = map[string]interface{}{"result": 0}
		case "/gsnw/api/live/v1/01":
			var body map[string]interface{}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["id"] != yspLiveIDs["cctv13"] || body["userId"] != "" || body["model"] != "Test TV" {
				t.Errorf("channel or actual device metadata changed: %v", body)
			}
			response = map[string]interface{}{"data": map[string]interface{}{"videoList": []interface{}{
				map[string]string{"rate": "1p", "url": encrypt("https://origin.example/low", key)},
				map[string]string{"rate": "36p", "url": encrypt("https://origin.example/high", key)},
			}}}
		case "/gsnw/api/live/v1/02":
			response = map[string]interface{}{"data": map[string]string{"appSecret": encrypt("own-playback-secret", key)}}
		case "/cctvmobileinf/rest/cctv/videoliveUrl/getstream":
			if err := request.ParseForm(); err != nil {
				t.Fatal(err)
			}
			sum := md5.Sum([]byte(yspAppID + "own-playback-secret" + request.Header.Get("APPRANDOMSTR")))
			if request.Form.Get("url") != "https://origin.example/high" || request.Header.Get("APPSIGN") != hex.EncodeToString(sum[:]) {
				t.Error("quality selection or own playback signing mismatch")
			}
			response = map[string]interface{}{"succeed": "1", "url": "https://media.example/live.m3u8"}
		default:
			t.Fatalf("unexpected protocol stage %s", request.URL.Path)
		}
		body, _ := json.Marshal(response)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Request: request,
			Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})
	return r, &calls
}

func TestYSPResolvesOwnSessionAndCoalescesChannelRequests(t *testing.T) {
	r, calls := newMockYSP(t)
	var wait sync.WaitGroup
	for i := 0; i < 4; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			stream, err := r.resolve(context.Background(), "cctv13")
			if err != nil {
				t.Error(err)
				return
			}
			if stream.url != "https://media.example/live.m3u8" || stream.headers.Get("APPSIGN") == "" ||
				stream.headers.Get("UID") == "" {
				t.Error("resolved URL lost matching session headers")
			}
			stream.headers.Set("APPSIGN", "caller-mutation")
		}()
	}
	wait.Wait()
	if got := calls.Load(); got != 7 {
		t.Fatalf("expected one bounded control flow, got %d requests", got)
	}
	stream, err := r.resolve(context.Background(), "cctv13")
	if err != nil || stream.headers.Get("APPSIGN") == "caller-mutation" {
		t.Fatal("caller modified shared playback credentials")
	}
}

func TestYSPDenialStopsWithoutAlternateIdentity(t *testing.T) {
	for _, status := range []int{401, 403} {
		r := newYSPResolver(t.TempDir())
		t.Cleanup(r.close)
		calls := 0
		r.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: status, Header: make(http.Header), Request: request,
				Body: io.NopCloser(strings.NewReader("denied"))}, nil
		})
		_, err := r.resolve(context.Background(), "cctv13")
		if err == nil || calls != 1 || len(r.cache) != 0 {
			t.Fatalf("denial must stop without retry: calls=%d err=%v", calls, err)
		}
		firstID := r.device.Profile["android_id"]
		stored, err := loadYSPDevice(r.dataDir)
		if err != nil || stored.Profile["android_id"] != firstID {
			t.Fatal("denial replaced the installation identity")
		}
	}
}

func TestYSPPersistentStateAndCancellation(t *testing.T) {
	t.Setenv("KAFEI_TV_DEVICE", `{"model":"Test TV","screen_param":"1920-1080-160"}`)
	dir := t.TempDir()
	first, err := loadYSPDevice(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := loadYSPDevice(dir)
	if err != nil || yspUID(first.Profile) != yspUID(second.Profile) {
		t.Fatal("installation identity changed after restart")
	}
	path, _ := yspDevicePath(dir)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("state must be private: %v", err)
	}
	r := newYSPResolver(dir)
	t.Cleanup(r.close)
	r.gate <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	if _, err := r.resolve(ctx, "cctv13"); err != context.Canceled || time.Since(started) > time.Second {
		t.Fatalf("waiting request failed to cancel: %v", err)
	}
	<-r.gate
}

func TestYSPExpiredMediaCacheCanBeClearedForManualRetry(t *testing.T) {
	r, calls := newMockYSP(t)
	stream, err := r.resolve(context.Background(), "cctv13")
	if err != nil {
		t.Fatal(err)
	}
	r.invalidate(context.Background(), stream.url)
	if _, err := r.resolve(context.Background(), "cctv13"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 10 {
		t.Fatalf("manual retry must renew media in the same device session: calls=%d", calls.Load())
	}
}

func TestTVHDPlaybackReturnsLocalPassthroughManifest(t *testing.T) {
	s := New(product.Load(), "test", "hd-play", false)
	s.ysp.close()
	r, _ := newMockYSP(t)
	s.ysp = r
	response := httptest.NewRecorder()
	s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/play/tv/hd/cctv13", nil))
	var payload struct {
		Data struct{ URL, Kind string } `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if response.Code != 200 || payload.Data.Kind != "hls-local" || !strings.HasPrefix(payload.Data.URL, "/media/cctv/") {
		t.Fatalf("HD response invalid: %d %s", response.Code, response.Body.String())
	}
	parts := strings.Split(strings.TrimPrefix(payload.Data.URL, "/media/cctv/"), "/")
	_, headers, passthrough, ok := s.cctvAssetRequest(parts[0], parts[1])
	if !ok || !passthrough || headers.Get("APPSIGN") == "" {
		t.Fatal("ordinary HD video must preserve its own headers and bypass the old transform")
	}
}
