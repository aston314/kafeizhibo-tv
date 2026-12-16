package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	product "cc.kafeizhibo.tv"
)

func newHiqiuTestServer(t *testing.T, handler http.Handler) (*Server, *httptest.Server) {
	t.Helper()
	upstream := httptest.NewServer(handler)
	cfg := product.Load()
	cfg.HiqiuUpstream = upstream.URL
	return New(cfg, "test", "hiqiu-integration", false), upstream
}

func hiqiuMatchRows() []map[string]interface{} {
	return []map[string]interface{}{
		{"id": "101", "sport": "football", "league": "英超", "home": map[string]interface{}{"name": "阿森纳", "logo": "https://cdn.example/arsenal.png"}, "away": map[string]interface{}{"name": "曼城", "logo": "https://cdn.example/city.png"}, "hs": 2, "as": 1, "ts": int64(1797166800000), "status": "live", "signals": []interface{}{map[string]interface{}{"name": "直播30", "src": "https://media.example/live/101.m3u8?token=old"}}, "hot": true},
		{"id": "102", "sport": "basketball", "league": "NBA", "home": map[string]interface{}{"name": "湖人"}, "away": map[string]interface{}{"name": "勇士"}, "ts": int64(1797170400000), "status": "upcoming", "signals": []interface{}{}},
		{"id": "103", "sport": "football", "league": "西甲", "home": map[string]interface{}{"name": "巴萨"}, "away": map[string]interface{}{"name": "皇马"}, "hs": 2, "as": 1, "ts": int64(1797080400000), "status": "end", "hasReplay": true, "signals": []interface{}{}},
	}
}

func TestHiqiuFeedNormalizesFiltersPaginatesAndCachesByEndpoint(t *testing.T) {
	var fixturesCalls, resultsCalls atomic.Int32
	s, upstream := newHiqiuTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Language") != "zh-CN,zh;q=0.9" ||
			r.Header.Get("Referer") != strings.TrimRight("http://"+r.Host, "/")+"/" ||
			r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			t.Errorf("browser-compatible headers missing: accept-language=%q referer=%q sec-fetch-site=%q", r.Header.Get("Accept-Language"), r.Header.Get("Referer"), r.Header.Get("Sec-Fetch-Site"))
		}
		rows := hiqiuMatchRows()
		switch r.URL.Path {
		case "/api/matches":
			if r.URL.Query().Get("view") != "list" {
				t.Errorf("view=%q", r.URL.Query().Get("view"))
			}
			if r.URL.Query().Get("tab") == "fixtures" {
				fixturesCalls.Add(1)
			} else if r.URL.Query().Get("tab") == "results" {
				resultsCalls.Add(1)
				rows = rows[2:]
			} else {
				t.Errorf("tab=%q", r.URL.Query().Get("tab"))
				http.Error(w, "bad tab", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(rows)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	defer s.hiqiuClient.CloseIdleConnections()

	request := func(query string) map[string]interface{} {
		t.Helper()
		response := httptest.NewRecorder()
		s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/feed?"+query, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		var payload map[string]interface{}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return asMap(payload["data"])
	}

	live := request("view=live&source=hiqiu&category=all&page=1&size=12")
	liveItems := asSlice(live["items"])
	if len(liveItems) != 1 {
		t.Fatalf("live items=%v", liveItems)
	}
	item := asMap(liveItems[0])
	if item["source"] != "hiqiu" || item["source_label"] != "嗨球直播" ||
		item["home_team_logo"] != "https://cdn.example/arsenal.png" ||
		item["away_team_logo"] != "https://cdn.example/city.png" ||
		asInt(item["home_score"]) != 2 || item["status"] != "live" {
		t.Fatalf("normalized item=%v", item)
	}

	pageOne := request("view=schedule&source=hiqiu&category=all&page=1&size=1")
	pageTwo := request("view=schedule&source=hiqiu&category=all&page=2&size=1")
	if len(asSlice(pageOne["items"])) != 1 || len(asSlice(pageTwo["items"])) != 1 || !asBool(pageOne["hasMore"]) {
		t.Fatalf("schedule page1=%v page2=%v", pageOne, pageTwo)
	}
	football := request("view=schedule&source=hiqiu&category=football&page=1&size=12")
	if len(asSlice(football["items"])) != 1 || firstString(asMap(asSlice(football["items"])[0]), "league_name") != "英超" {
		t.Fatalf("football filter=%v", football)
	}
	league := request("view=schedule&source=hiqiu&category=league%3A%E8%8B%B1%E8%B6%85&page=1&size=12")
	if len(asSlice(league["items"])) != 1 {
		t.Fatalf("league filter=%v", league)
	}
	replay := request("view=replay&source=hiqiu&category=all&page=1&size=12")
	replayItems := asSlice(replay["items"])
	if len(replayItems) != 1 || firstString(asMap(replayItems[0]), "replay_id") != "103" ||
		firstString(asMap(replayItems[0]), "status") != "finished" {
		t.Fatalf("replay feed=%v", replayItems)
	}
	if fixturesCalls.Load() != 1 || resultsCalls.Load() != 1 {
		t.Fatalf("fixture requests=%d result requests=%d", fixturesCalls.Load(), resultsCalls.Load())
	}
}

func TestHiqiuCategoriesComeFromConfigAndKeepDefaultsOnFailure(t *testing.T) {
	s, upstream := newHiqiuTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/config" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, `{"leagues":[{"name":"NBA","sport":"basketball"},{"name":"英超","sport":"football"},{"name":"NBA","sport":"basketball"}]}`)
	}))
	defer upstream.Close()
	defer s.hiqiuClient.CloseIdleConnections()
	response := httptest.NewRecorder()
	s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/categories?source=hiqiu", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var payload struct {
		Data struct {
			Categories []hiqiuCategory `json:"categories"`
			Partial    bool            `json:"partial"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.Partial || len(payload.Data.Categories) != 6 ||
		payload.Data.Categories[4].ID != "league:NBA" || payload.Data.Categories[5].Label != "英超" {
		t.Fatalf("categories=%+v", payload.Data)
	}

	failed, failedUpstream := newHiqiuTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "offline", 502) }))
	defer failedUpstream.Close()
	fallback := httptest.NewRecorder()
	failed.ServeHTTP(fallback, httptest.NewRequest(http.MethodGet, "/api/v2/categories?source=hiqiu", nil))
	if fallback.Code != http.StatusOK || !strings.Contains(fallback.Body.String(), `"partial":true`) ||
		!strings.Contains(fallback.Body.String(), `"label":"全部"`) {
		t.Fatalf("fallback categories status=%d body=%s", fallback.Code, fallback.Body.String())
	}
}

func TestHiqiuRoomUsesFreshLiveAndReplayResolvers(t *testing.T) {
	var detailCalls, replayCalls atomic.Int32
	s, upstream := newHiqiuTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/matches/101":
			call := detailCalls.Add(1)
			urlPrefix := "old"
			if call > 1 {
				urlPrefix = "fresh"
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id": "101", "status": "live", "league": "英超",
				"home": map[string]interface{}{"name": "阿森纳"}, "away": map[string]interface{}{"name": "曼城"},
				"signals": []interface{}{
					map[string]interface{}{"name": "直播30", "src": "https://media.example/" + urlPrefix + "-one.m3u8?token=old"},
					map[string]interface{}{"name": "原声62", "src": "https://media.example/" + urlPrefix + "-two.m3u8?token=old"},
				},
			})
		case "/api/matches/103":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "103", "status": "end", "league": "西甲", "home": map[string]interface{}{"name": "巴萨"}, "away": map[string]interface{}{"name": "皇马"}, "signals": []interface{}{}})
		case "/api/matches/103/replays":
			call := replayCalls.Add(1)
			urlName := "old-replay"
			if call > 1 {
				urlName = "fresh-replay"
			}
			_ = json.NewEncoder(w).Encode([]interface{}{map[string]interface{}{"name": "高清回放", "src": "https://media.example/" + urlName + ".m3u8?token=signed"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	defer s.hiqiuClient.CloseIdleConnections()

	room := httptest.NewRecorder()
	s.ServeHTTP(room, httptest.NewRequest(http.MethodGet, "/api/v2/room/hiqiu/101?kind=live", nil))
	if room.Code != http.StatusOK {
		t.Fatalf("room status=%d body=%s", room.Code, room.Body.String())
	}
	var roomPayload map[string]interface{}
	if err := json.Unmarshal(room.Body.Bytes(), &roomPayload); err != nil {
		t.Fatal(err)
	}
	signals := asSlice(asMap(roomPayload["data"])["signals"])
	if len(signals) != 2 || !strings.HasSuffix(firstString(asMap(signals[1]), "resolve"), "?signal=2") ||
		strings.Contains(room.Body.String(), "old-one.m3u8") {
		t.Fatalf("room signals leaked media URL or omitted source: %s", room.Body.String())
	}

	play := httptest.NewRecorder()
	s.ServeHTTP(play, httptest.NewRequest(http.MethodGet, "/api/v2/play/hiqiu/live/101?signal=2", nil))
	if play.Code != http.StatusOK {
		t.Fatalf("play status=%d body=%s", play.Code, play.Body.String())
	}
	var playPayload map[string]interface{}
	if err := json.Unmarshal(play.Body.Bytes(), &playPayload); err != nil {
		t.Fatal(err)
	}
	if got := firstString(asMap(playPayload["data"]), "url"); got != "https://media.example/fresh-two.m3u8?token=old" || detailCalls.Load() != 2 {
		t.Fatalf("resolved live url=%q detail calls=%d", got, detailCalls.Load())
	}

	replayRoom := httptest.NewRecorder()
	s.ServeHTTP(replayRoom, httptest.NewRequest(http.MethodGet, "/api/v2/room/hiqiu/103?kind=replay", nil))
	if replayRoom.Code != http.StatusOK || !strings.Contains(replayRoom.Body.String(), "/api/v2/play/hiqiu/replay/103?signal=1") {
		t.Fatalf("replay room status=%d body=%s", replayRoom.Code, replayRoom.Body.String())
	}
	replayPlay := httptest.NewRecorder()
	s.ServeHTTP(replayPlay, httptest.NewRequest(http.MethodGet, "/api/v2/play/hiqiu/replay/103?signal=1", nil))
	if replayPlay.Code != http.StatusOK {
		t.Fatalf("replay play status=%d body=%s", replayPlay.Code, replayPlay.Body.String())
	}
	var replayPayload map[string]interface{}
	if err := json.Unmarshal(replayPlay.Body.Bytes(), &replayPayload); err != nil {
		t.Fatal(err)
	}
	if got := firstString(asMap(replayPayload["data"]), "url"); got != "https://media.example/fresh-replay.m3u8?token=signed" || replayCalls.Load() != 2 {
		t.Fatalf("resolved replay url=%q replay calls=%d", got, replayCalls.Load())
	}
}

func TestHiqiuRejectsNonHTTPSOrNonPlaylistSignals(t *testing.T) {
	if validHiqiuMediaURL("http://media.example/live.m3u8") ||
		validHiqiuMediaURL("https://user:pass@media.example/live.m3u8") ||
		validHiqiuMediaURL("https://media.example/live.mp4") ||
		!validHiqiuMediaURL("https://media.example/live.m3u8?token=abc") {
		t.Fatal("Hiqiu media URL validation is inconsistent")
	}
}

func TestHiqiuUnknownFeedIsRejectedAndFailureIsSourceSpecific(t *testing.T) {
	s, upstream := newHiqiuTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "offline", http.StatusBadGateway) }))
	defer upstream.Close()
	defer s.hiqiuClient.CloseIdleConnections()
	response := httptest.NewRecorder()
	s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/feed?view=live&source=hiqiu", nil))
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "嗨球直播暂时连接失败") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	removed := httptest.NewRecorder()
	s.ServeHTTP(removed, httptest.NewRequest(http.MethodGet, "/api/v2/feed?view=live&source=xixi", nil))
	if removed.Code != http.StatusBadRequest {
		t.Fatalf("removed source status=%d body=%s", removed.Code, removed.Body.String())
	}
}

func TestStandingsRemainIndependentFromLiveSources(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/standings/page" || r.URL.Query().Get("leagueSlug") != "nba" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		_, _ = fmt.Fprint(w, `{"tabs":[{"leagueSlug":"nba","league":"NBA","sport":"篮球"}],"standing":{"leagueSlug":"nba","league":"NBA","sport":"篮球","rows":[{"rank":1,"team":"马刺","wins":16,"losses":4,"winPercent":0.8,"gamesBehind":null}]}}`)
	}))
	defer upstream.Close()
	cfg := product.Load()
	cfg.StandingsUpstream = upstream.URL
	s := New(cfg, "test", "standings-source", false)
	defer s.standingsClient.CloseIdleConnections()
	defer s.client.CloseIdleConnections()
	defer s.hiqiuClient.CloseIdleConnections()

	for i := 0; i < 2; i++ {
		response := httptest.NewRecorder()
		s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/standings?source=standings&leagueSlug=nba", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		var payload map[string]interface{}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		data := asMap(payload["data"])
		standing := asMap(data["standing"])
		rows := asSlice(standing["rows"])
		if len(asSlice(data["tabs"])) != len(standingsTabs()) || len(rows) != 1 || firstString(asMap(rows[0]), "team") != "马刺" {
			t.Fatalf("standings data=%v", data)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("standings cache calls=%d", calls.Load())
	}
	if s.client == s.standingsClient || s.hiqiuClient == s.standingsClient {
		t.Fatal("standings transport must remain independent from match sources")
	}
}

func TestHiqiuResolverUsesNonCachedFreshRequest(t *testing.T) {
	var calls atomic.Int32
	s, upstream := newHiqiuTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = fmt.Fprintf(w, `{"id":"101","status":"live","signals":[{"name":"live","src":"https://media.example/%d.m3u8"}]}`, calls.Load())
	}))
	defer upstream.Close()
	defer s.hiqiuClient.CloseIdleConnections()
	for i := 0; i < 2; i++ {
		body, _, err := s.fetchSource(context.Background(), "hiqiu", "/api/matches/101", nil, false)
		if err != nil || !strings.Contains(string(body), fmt.Sprintf(`/%d.m3u8`, i+1)) {
			t.Fatalf("body=%s error=%v", body, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("detail requests were cached: %d", calls.Load())
	}
}
