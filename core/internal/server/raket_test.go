package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	product "cc.kafeizhibo.tv"
)

func raketTestServer(t *testing.T, handler func(http.ResponseWriter, map[string]interface{})) (*Server, *httptest.Server) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/sports-stream" || r.URL.RawQuery != "" || !strings.HasSuffix(r.Header.Get("Referer"), "/sports") || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("bad upstream request: %s %s", r.Method, r.URL)
			http.Error(w, "bad request", 400)
			return
		}
		var data map[string]interface{}
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&data); err != nil {
			t.Error(err)
			http.Error(w, "bad request", 400)
			return
		}
		handler(w, data)
	}))
	cfg := product.Load()
	cfg.RaketUpstream = upstream.URL
	s := New(cfg, "test", "raket", false)
	t.Cleanup(func() { upstream.Close(); s.raketClient.CloseIdleConnections() })
	return s, upstream
}

func raketResponse(t *testing.T, s *Server, route string) map[string]interface{} {
	t.Helper()
	response := httptest.NewRecorder()
	s.ServeHTTP(response, httptest.NewRequest("GET", route, nil))
	if response.Code != 200 {
		t.Fatalf("%s: status=%d body=%s", route, response.Code, response.Body.String())
	}
	var data map[string]interface{}
	if err := json.Unmarshal(response.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRaketCategoriesAreSourceSpecificTranslatedAndCached(t *testing.T) {
	var calls atomic.Int32
	s, _ := raketTestServer(t, func(w http.ResponseWriter, p map[string]interface{}) {
		calls.Add(1)
		if p["action"] != "sportsonline-tabs" {
			t.Errorf("payload=%v", p)
		}
		fmt.Fprint(w, `{"tabs":[{"id":"so-volleyball","label":"Volleyball"},{"id":"so-ufc","label":"UFC / MMA"},{"id":"so-badminton"},{"id":"tv"},{"id":"shows"}]}`)
	})
	for i := 0; i < 2; i++ {
		data := asMap(raketResponse(t, s, "/api/v2/categories?source=raket")["data"])
		labels := map[string]string{}
		for _, v := range asSlice(data["categories"]) {
			m := asMap(v)
			labels[firstString(m, "id")] = firstString(m, "label")
		}
		if labels["so-volleyball"] != "排球" || labels["so-ufc"] != "综合格斗" || labels["so-badminton"] != "羽毛球" || labels["all"] != "全部" || labels["tv"] != "" || labels["hot"] != "" {
			t.Fatalf("categories=%v", labels)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("category calls=%d", calls.Load())
	}
	if s.raketClient == s.client || s.raketClient == s.standingsClient || s.raketClient == s.hiqiuClient {
		t.Fatal("shared source connection pool")
	}
}

func TestRaketReadOnlyPostUsesBoundedConnectionRecovery(t *testing.T) {
	var requests atomic.Int32
	canceled := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method=%s", r.Method)
			http.Error(w, "bad method", http.StatusMethodNotAllowed)
			return
		}
		var payload map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["action"] != "live" {
			t.Errorf("payload=%v error=%v", payload, err)
			http.Error(w, "bad payload", http.StatusBadRequest)
			return
		}
		if requests.Add(1) == 1 {
			<-r.Context().Done()
			canceled <- struct{}{}
			return
		}
		fmt.Fprint(w, `{"matches":[]}`)
	}))
	defer upstream.Close()
	cfg := product.Load()
	cfg.RaketUpstream = upstream.URL
	s := New(cfg, "test", "raket-recovery", false)
	defer s.raketClient.CloseIdleConnections()
	recoverer := s.raketClient.Transport.(*recoveringTransport)
	recoverer.delay = 25 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	body, _, err := s.fetchSource(ctx, "raket", "/api/sports-stream", url.Values{"action": {"live"}}, false)
	if err != nil || string(body) != `{"matches":[]}` || requests.Load() != 2 {
		t.Fatalf("body=%s requests=%d error=%v", body, requests.Load(), err)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("superseded Raket request was not canceled")
	}
}

func TestRaketFeedUsesDayAndCategoryCachePreservesIDsAndPaginates(t *testing.T) {
	var calls atomic.Int32
	s, _ := raketTestServer(t, func(w http.ResponseWriter, p map[string]interface{}) {
		calls.Add(1)
		if p["action"] != "live" || p["sportType"] != "so-volleyball" || asString(p["date"]) != "1796202000000" {
			t.Errorf("payload=%v", p)
		}
		fmt.Fprint(w, `{"matches":[{"id":"8534792204282382184","title":"主队 vs 客队","homeName":"主队","awayName":"客队","sportType":"so-volleyball","date":1796202000000,"status":"live","homeBadge":"https://img.example/home.png","stats":{"score":[0,2]},"sources":[{"id":"soco-1","source":"socolive","label":"解说"}]},{"id":"next","title":"未来比赛","sportType":"so-volleyball","date":1796288400000,"status":"upcoming"},{"id":"ended","status":"ended"},{"id":"8534792204282382184","status":"live"}]}`)
	})
	base := "/api/v2/feed?source=raket&category=so-volleyball&date=1796202000000&size=1"
	page1 := asMap(raketResponse(t, s, base+"&view=schedule&page=1")["data"])
	page2 := asMap(raketResponse(t, s, base+"&view=schedule&page=2")["data"])
	page3 := asMap(raketResponse(t, s, base+"&view=schedule&page=3")["data"])
	row := asMap(asSlice(page1["items"])[0])
	if row["id"] != "8534792204282382184" || row["sport"] != "排球" || row["start_time"] != "2026-12-02T09:00:00Z" || row["home_team_logo"] != "https://img.example/home.png" || row["home_score"] != float64(0) || row["away_score"] != float64(2) || !asBool(page1["hasMore"]) {
		t.Fatalf("first=%v", page1)
	}
	if asMap(asSlice(page2["items"])[0])["id"] != "next" || asBool(page2["hasMore"]) || len(asSlice(page3["items"])) != 0 {
		t.Fatalf("pages=%v %v", page2, page3)
	}
	live := asMap(raketResponse(t, s, base+"&view=live")["data"])
	if len(asSlice(live["items"])) != 1 {
		t.Fatalf("live=%v", live)
	}
	if calls.Load() != 1 {
		t.Fatalf("pagination fetched same daily list %d times", calls.Load())
	}
	for _, q := range []string{"view=live&category=hot", "view=replay&category=all", "view=live&category=invalid"} {
		data := asMap(raketResponse(t, s, "/api/v2/feed?source=raket&"+q)["data"])
		if len(asSlice(data["items"])) != 0 {
			t.Fatal(data)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("unsupported filters requested unfiltered live data")
	}
}

func TestRaketRoomPlaybackRefreshesSelectedSignalAndReportsEnded(t *testing.T) {
	var streams atomic.Int32
	var ended atomic.Bool
	s, _ := raketTestServer(t, func(w http.ResponseWriter, p map[string]interface{}) {
		switch p["action"] {
		case "detail":
			status := "live"
			if ended.Load() {
				status = "ended"
			}
			fmt.Fprintf(w, `{"match":{"id":"soco-1","title":"主队 vs 客队","sportType":"1","date":1796202000000,"status":%q,"sources":[{"id":"soco-1","source":"socolive","label":"解说一"},{"id":"cola-1","source":"colatv","label":"解说二","url":"https://stream.rakettv.win/api/sp/one.m3u8"},{"id":"flv","url":"https://stream.rakettv.win/api/sp/one.flv"}]}}`, status)
		case "stream":
			streams.Add(1)
			if p["fresh"] != true || p["streamId"] != "soco-1" || p["streamUrl"] != "" {
				t.Errorf("resolve=%v", p)
			}
			fmt.Fprintf(w, `{"proxiedUrl":"https://stream.rakettv.win/api/sp/fresh-%d.m3u8"}`, streams.Load())
		case "rbtv":
			fmt.Fprint(w, `{"streams":[]}`)
		default:
			t.Errorf("unexpected=%v", p)
		}
	})
	room := asMap(raketResponse(t, s, "/api/v2/room/raket/soco-1?sport=1&date=1796202000000")["data"])
	signals := asSlice(room["signals"])
	if len(signals) != 2 || streams.Load() != 0 {
		t.Fatalf("room=%v", room)
	}
	resolve := firstString(asMap(signals[0]), "resolve")
	for i := 1; i <= 2; i++ {
		data := asMap(raketResponse(t, s, resolve)["data"])
		if data["url"] != fmt.Sprintf("https://stream.rakettv.win/api/sp/fresh-%d.m3u8", i) {
			t.Fatal(data)
		}
	}
	ended.Store(true)
	data := asMap(raketResponse(t, s, resolve)["data"])
	if data["status"] != "finished" || streams.Load() != 2 {
		t.Fatal(data)
	}
}

func TestRaketSupplementaryEventSourceAndRejectedMedia(t *testing.T) {
	s, _ := raketTestServer(t, func(w http.ResponseWriter, p map[string]interface{}) {
		switch p["action"] {
		case "detail":
			fmt.Fprint(w, `{"match":{"id":"event-1","title":"Day 4","sportType":"so-other","status":"live","date":1796202000000,"event":true,"sources":[]}}`)
		case "sportsonline":
			fmt.Fprint(w, `{"streams":[]}`)
		case "rbtv":
			fmt.Fprint(w, `{"streams":[{"id":"event-hls","label":"高清","url":"https://stream.rakettv.win/api/sp/day.m3u8"}]}`)
		case "stream":
			fmt.Fprint(w, `{"proxiedUrl":"https://untrusted.example/movie.m3u8"}`)
		}
	})
	data := asMap(raketResponse(t, s, "/api/v2/room/raket/event-1?sport=so-other&date=1796202000000")["data"])
	signals := asSlice(data["signals"])
	if len(signals) != 1 {
		t.Fatal(data)
	}
	response := httptest.NewRecorder()
	s.ServeHTTP(response, httptest.NewRequest("GET", firstString(asMap(signals[0]), "resolve"), nil))
	if response.Code != 200 || !strings.Contains(response.Body.String(), "day.m3u8") {
		t.Fatalf("supplementary stream not played: %s", response.Body)
	}
	for _, media := range []string{"https://untrusted.example/movie.m3u8", "https://stream.rakettv.win/api/sp/movie.flv", "http://stream.rakettv.win/file.m3u8"} {
		if raketHLS(media) {
			t.Fatalf("unsafe media accepted: %s", media)
		}
	}
}

func TestRaketTimeoutAndCategoryFailureKeepBaseCategories(t *testing.T) {
	s, _ := raketTestServer(t, func(w http.ResponseWriter, p map[string]interface{}) {
		time.Sleep(120 * time.Millisecond)
		http.Error(w, "unavailable", 502)
	})
	s.feedTimeout = 35 * time.Millisecond
	started := time.Now()
	data := asMap(raketResponse(t, s, "/api/v2/categories?source=raket")["data"])
	if !asBool(data["partial"]) || len(asSlice(data["categories"])) != 6 || time.Since(started) > time.Second {
		t.Fatal(data)
	}
	if raketDay(httptest.NewRequest("GET", "/?date=not-a-time", nil)) <= 0 {
		t.Fatal("bad day fallback")
	}
}
