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
	"time"

	product "cc.kafeizhibo.tv"
)

func xixiTestMatches() []interface{} {
	return []interface{}{
		map[string]interface{}{"id": 101, "league": "英超", "sport": "足球", "home": map[string]interface{}{"name": "主队", "logoPath": "https://img.example/home.png"}, "away": map[string]interface{}{"name": "客队", "logoPath": "https://img.example/away.png"}, "startsAt": "2026-11-29T10:30:00Z", "status": "live", "homeScore": 1, "awayScore": 0, "isImportant": true},
		map[string]interface{}{"id": 102, "league": "西甲", "sport": "足球", "home": map[string]interface{}{"name": "甲"}, "away": map[string]interface{}{"name": "乙"}, "startsAt": "2026-11-29T12:30:00Z", "status": "upcoming", "isImportant": false},
		map[string]interface{}{"id": 103, "league": "NBA", "sport": "篮球", "home": map[string]interface{}{"name": "湖人"}, "away": map[string]interface{}{"name": "勇士"}, "startsAt": "2026-11-28T20:00:00Z", "status": "finished", "homeScore": 80, "awayScore": 82, "replayId": 901},
		map[string]interface{}{"id": 104, "league": "NBA", "sport": "篮球", "home": map[string]interface{}{"name": "凯尔特人"}, "away": map[string]interface{}{"name": "马刺"}, "startsAt": "2026-11-29T20:00:00Z", "status": "finished", "homeScore": 90, "awayScore": 91},
	}
}

func newXixiTestServer(t *testing.T, handler http.Handler) (*Server, *httptest.Server) {
	t.Helper()
	upstream := httptest.NewServer(handler)
	cfg := product.Load()
	cfg.XixiUpstream = upstream.URL
	return New(cfg, "test", "xixi-integration", false), upstream
}

func TestXixiFeedFiltersLocallyAndPaginatesOneSourceWindow(t *testing.T) {
	var windowCalls atomic.Int32
	s, upstream := newXixiTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/matches/window" || r.URL.Query().Get("from") == "" || r.URL.Query().Get("to") == "" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Referer") != strings.TrimRight(r.Host, "/") && !strings.HasSuffix(r.Header.Get("Referer"), "/") {
			t.Errorf("missing website referer: %q", r.Header.Get("Referer"))
		}
		windowCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"items": xixiTestMatches(), "hasMoreBefore": true, "hasMoreAfter": true})
	}))
	defer upstream.Close()
	defer s.xixiClient.CloseIdleConnections()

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

	live := request("view=live&source=xixi&category=all&page=1&size=12")
	liveItems := asSlice(live["items"])
	if len(liveItems) != 1 || firstString(asMap(liveItems[0]), "id") != "101" {
		t.Fatalf("live feed=%v", liveItems)
	}
	item := asMap(liveItems[0])
	if firstString(item, "source") != "xixi" || firstString(item, "source_label") != "西西直播" || firstString(item, "home_team_logo") != "https://img.example/home.png" || asInt(item["home_score"]) != 1 {
		t.Fatalf("normalized match=%v", item)
	}
	pageOne := request("view=schedule&source=xixi&category=1&page=1&size=1")
	pageTwo := request("view=schedule&source=xixi&category=1&page=2&size=1")
	if len(asSlice(pageOne["items"])) != 1 || len(asSlice(pageTwo["items"])) != 1 || !asBool(pageOne["hasMore"]) || asBool(pageTwo["hasMore"]) {
		t.Fatalf("soccer pagination page1=%v page2=%v", pageOne, pageTwo)
	}
	replays := request("view=replay&source=xixi&category=2&page=1&size=12")
	if len(asSlice(replays["items"])) != 1 || firstString(asMap(asSlice(replays["items"])[0]), "replay_id") != "901" {
		t.Fatalf("replay feed=%v", replays)
	}
	if windowCalls.Load() != 1 {
		t.Fatalf("same five-day source window was fetched %d times", windowCalls.Load())
	}
	if s.client == s.xixiClient || s.raketClient == s.xixiClient {
		t.Fatal("XiXi must have an independent connection pool")
	}
}

func TestXixiRoomAndPlaybackResolveFreshSignalBySelectedIndex(t *testing.T) {
	var requestedLine string
	s, upstream := newXixiTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/matches/101/page":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"match": map[string]interface{}{"id": 101, "status": "live", "league": "英超", "home": map[string]interface{}{"name": "主队"}, "away": map[string]interface{}{"name": "客队"}}, "signals": []interface{}{
				map[string]interface{}{"id": 601, "name": "高清直播1", "url": "https://www.rtmpcdn.com/live/old.m3u8"},
				map[string]interface{}{"id": 602, "name": "原声直播1", "url": "https://www.rtmpcdn.com/live/old-original.m3u8"},
			}})
		case "/api/v1/play/lines/live/602":
			requestedLine = r.URL.Path
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": 602, "kind": "live", "title": "原声直播1", "url": "https://www.rtmpcdn.com/live/fresh.m3u8"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	defer s.xixiClient.CloseIdleConnections()

	roomResponse := httptest.NewRecorder()
	s.ServeHTTP(roomResponse, httptest.NewRequest(http.MethodGet, "/api/v2/room/xixi/101?kind=live", nil))
	if roomResponse.Code != http.StatusOK {
		t.Fatalf("room status=%d body=%s", roomResponse.Code, roomResponse.Body.String())
	}
	var roomPayload map[string]interface{}
	if err := json.Unmarshal(roomResponse.Body.Bytes(), &roomPayload); err != nil {
		t.Fatal(err)
	}
	room := asMap(roomPayload["data"])
	signals := asSlice(room["signals"])
	if len(signals) != 2 || !strings.HasSuffix(firstString(asMap(signals[1]), "resolve"), "?signal=2") {
		t.Fatalf("room signals=%v", signals)
	}
	playResponse := httptest.NewRecorder()
	s.ServeHTTP(playResponse, httptest.NewRequest(http.MethodGet, "/api/v2/play/xixi/live/101?signal=2", nil))
	if playResponse.Code != http.StatusOK {
		t.Fatalf("play status=%d body=%s", playResponse.Code, playResponse.Body.String())
	}
	var playPayload map[string]interface{}
	if err := json.Unmarshal(playResponse.Body.Bytes(), &playPayload); err != nil {
		t.Fatal(err)
	}
	playData := asMap(playPayload["data"])
	if firstString(playData, "url") != "https://www.rtmpcdn.com/live/fresh.m3u8" || requestedLine != "/api/v1/play/lines/live/602" {
		t.Fatalf("resolved stream=%v upstream line=%s", playData, requestedLine)
	}
}

func TestXixiFailuresUseSourceSpecificMessage(t *testing.T) {
	s, upstream := newXixiTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "offline", http.StatusBadGateway) }))
	defer upstream.Close()
	defer s.xixiClient.CloseIdleConnections()
	response := httptest.NewRecorder()
	s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/feed?view=live&source=xixi", nil))
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "西西直播暂时连接失败") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestXixiStandingsEndpointReturnsTabsAndTable(t *testing.T) {
	var calls atomic.Int32
	s, upstream := newXixiTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/standings/page" || r.URL.Query().Get("leagueSlug") != "premier-league" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		_, _ = fmt.Fprint(w, `{"tabs":[{"leagueSlug":"premier-league","league":"英超","sport":"足球"}],"standing":{"leagueSlug":"premier-league","league":"英超","sport":"足球","rows":[{"rank":1,"team":"阿森纳","played":11,"wins":9,"draws":1,"losses":1,"goalsFor":17,"goalsAgainst":7,"points":28}]}}`)
	}))
	defer upstream.Close()
	defer s.xixiClient.CloseIdleConnections()
	for i := 0; i < 2; i++ {
		response := httptest.NewRecorder()
		s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/standings?source=xixi&leagueSlug=premier-league", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		var payload map[string]interface{}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		data := asMap(payload["data"])
		if len(asSlice(data["tabs"])) != 1 || asMap(data["standing"]) == nil {
			t.Fatalf("standings payload=%v", data)
		}
		rows := asSlice(asMap(data["standing"])["rows"])
		if len(rows) != 1 || firstString(asMap(rows[0]), "team") != "阿森纳" {
			t.Fatalf("standings rows=%v", rows)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("standings cache calls=%d", calls.Load())
	}
}

func TestXixiStandingsKeepsLeagueCachesAndNBAGroupsSeparate(t *testing.T) {
	var calls atomic.Int32
	s, upstream := newXixiTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/standings/page" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(fixtureXixiStandings(r.URL.Query().Get("leagueSlug")))
	}))
	defer upstream.Close()
	defer s.xixiClient.CloseIdleConnections()
	for _, league := range []string{"premier-league", "nba", "premier-league", "nba"} {
		response := httptest.NewRecorder()
		s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/standings?source=xixi&leagueSlug="+league, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("league=%s status=%d body=%s", league, response.Code, response.Body.String())
		}
		var payload map[string]interface{}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		standing := asMap(asMap(payload["data"])["standing"])
		if standing["leagueSlug"] != league {
			t.Fatalf("wrong cached league: %v", standing)
		}
		if league == "nba" {
			rows := asSlice(standing["rows"])
			if len(rows) != 4 || asMap(rows[0])["group"] != "东部" || asMap(rows[2])["group"] != "西部" || asInt(asMap(rows[0])["rank"]) != 1 || asInt(asMap(rows[2])["rank"]) != 1 || asMap(rows[0])["winPercent"] != 0.762 || asMap(rows[0])["gamesBehind"] != nil {
				t.Fatalf("NBA fields changed: %v", rows)
			}
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected one upstream request per league, got %d", calls.Load())
	}
}

func TestXixiStatusAndSportFilters(t *testing.T) {
	items := normalizeXixiMatches("schedule", "1", xixiTestMatches())
	if len(items) != 2 || items[0].Status != "live" || items[1].Status != "upcoming" || items[0].Sport != "足球" {
		t.Fatalf("soccer matches=%+v", items)
	}
	replays := normalizeXixiMatches("replay", "2", xixiTestMatches())
	if len(replays) != 1 || replays[0].Kind != "replay" || replays[0].Status != "finished" {
		t.Fatalf("replays=%+v", replays)
	}
	if normalizeXixiStatus("postponed") != "deferred" || !xixiCategoryMatches("hot", "足球", true) || xixiCategoryMatches("hot", "足球", false) {
		t.Fatal("XiXi status/category mapping is inconsistent")
	}
}

func TestXixiWindowHasIndependentSourceAndBoundedCache(t *testing.T) {
	var calls atomic.Int32
	s, upstream := newXixiTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = fmt.Fprint(w, `{"items":[]}`)
	}))
	defer upstream.Close()
	defer s.xixiClient.CloseIdleConnections()
	for i := 0; i < 2; i++ {
		if _, _, err := s.fetchSource(context.Background(), "xixi", "/api/v1/matches/window", xixiWindowQuery(timeNowForTest()), true); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 || s.xixiClient == s.client || s.xixiClient == s.raketClient {
		t.Fatalf("calls=%d source clients share a pool", calls.Load())
	}
}

func timeNowForTest() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }
