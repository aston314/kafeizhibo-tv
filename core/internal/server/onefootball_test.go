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

const footballTestTable = `{"meta":{"competitionId":"9","seasonId":"50001"},"groups":[
	{"groupName":"A组","ranking":[{"index":1,"team":{"name":"零分球队","idInternal":"2","teamstats":{"played":0,"won":0,"drawn":0,"lost":0,"goalsShot":0,"goalsGot":0,"points":0}}}]},
	{"groupName":"最佳第三名比较","ranking":[{"index":1,"team":{"name":"零分球队","idInternal":"../../bad","teamstats":{"played":3}}}]}]}`

func TestOnefootballPreservesZeroMissingStatsAndComparisonGroups(t *testing.T) {
	data, err := normalizeOnefootball([]byte(footballTestTable), footballCompetitions[0], competitionSeason{ID: "50001", Label: "2026-27"})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(data)
	var decoded map[string]interface{}
	_ = json.Unmarshal(body, &decoded)
	table := asMap(decoded["standing"])
	rows := asSlice(table["rows"])
	first, second := asMap(rows[0]), asMap(rows[1])
	if len(rows) != 2 || first["group"] != "A组" || second["group"] != "最佳第三名比较" || first["rank"] != second["rank"] {
		t.Fatalf("group order or repeated team lost: %s", body)
	}
	if first["points"] != float64(0) || first["goalsFor"] != float64(0) || second["points"] != nil || second["wins"] != nil {
		t.Fatalf("zero or missing statistics changed: %s", body)
	}
	if first["logoPath"] != "https://images.onefootball.com/icons/teams/164/2.png" || second["logoPath"] != nil || table["season"] != "2026-27" {
		t.Fatalf("logo or season mapping: %s", body)
	}
	data, err = normalizeOnefootball([]byte(footballTestTable), footballCompetitions[0], competitionSeason{ID: "39301", Label: "old season"})
	if err != nil || asMap(data["standing"])["season"] != "" || asMap(data["standing"])["seasonId"] != "50001" {
		t.Fatalf("feed alias must report actual season without an incorrect label: %v %v", data, err)
	}
}

func TestFootballGroupNamesKeepStageBoundaries(t *testing.T) {
	for name, want := range map[string]string{"East": "东部", "West": "西部", "Group A": "A组", "B": "B组", "Best 3rd placed teams ": "小组第三名比较", "其他阶段": "其他阶段"} {
		if got := footballGroupName(name); got != want {
			t.Errorf("%q => %q, want %q", name, got, want)
		}
	}
	body := strings.Replace(footballTestTable, `"competitionId":"9"`, `"competitionId":"156"`, 1)
	body = strings.Replace(body, `"groupName":"最佳第三名比较"`, `"groupName":""`, 1)
	competition, _ := findFootballCompetition("afc-asian-cup")
	data, err := normalizeOnefootball([]byte(body), competition, competitionSeason{})
	if err != nil || asMap(data["standing"])["rows"].([]map[string]interface{})[1]["group"] != "小组第三名比较" {
		t.Fatalf("unnamed Asian Cup comparison table lost its boundary: %v %v", data, err)
	}
}

func TestOnefootballRejectsWrongCompetitionOrMissingSchema(t *testing.T) {
	for _, body := range []string{
		`{"meta":{"competitionId":"1","seasonId":"50001"},"groups":[]}`,
		`{"meta":{"competitionId":"9","seasonId":""},"groups":[]}`,
		`{"meta":{"competitionId":"9","seasonId":"50001"}}`,
		`{"message":"try again"}`,
		strings.Replace(footballTestTable, `"name":"零分球队"`, `"name":""`, 1),
	} {
		if _, err := normalizeOnefootball([]byte(body), footballCompetitions[0], competitionSeason{}); err == nil {
			t.Fatalf("accepted invalid table %s", body)
		}
	}
	data, err := normalizeOnefootball([]byte(`{"meta":{"competitionId":"9","seasonId":"50001"},"groups":[]}`), footballCompetitions[0], competitionSeason{})
	if err != nil || len(asMap(data["standing"])["rows"].([]map[string]interface{})) != 0 {
		t.Fatalf("valid empty table: %v %v", data, err)
	}
}

func TestCompetitionSeasonParsesOfficialHTMLAndIgnoresOtherIDs(t *testing.T) {
	page := `<html><title>Premier League Table 2026/27: Full EPL Standings</title>
	<meta content="onefootball://competition/1?seasonId=12345&amp;view=table">
	<meta content="onefootball://competition/9?seasonId=50001&amp;view=table"></html>`
	season, err := parseCompetitionSeason([]byte(page), "9")
	if err != nil || season.ID != "50001" || season.Label != "2026-27" {
		t.Fatalf("season=%+v error=%v", season, err)
	}
	if _, err := parseCompetitionSeason([]byte(page), "13"); err == nil {
		t.Fatal("accepted another competition's season")
	}
	season, err = parseCompetitionSeason([]byte(strings.Replace(page, "2026/27", "2026-2027", 1)), "9")
	if err != nil || season.Label != "2026-2027" {
		t.Fatalf("full season label was truncated: %+v %v", season, err)
	}
}

func TestOnefootballRouteCachesSelectedLeagueAndRefreshesSeason(t *testing.T) {
	var pageCalls, feedCalls, legacyCalls atomic.Int32
	var nextSeason atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		season := "50001"
		if nextSeason.Load() {
			season = "50002"
		}
		switch r.URL.Path {
		case "/en/competition/premier-league-9/table":
			pageCalls.Add(1)
			fmt.Fprintf(w, `<title>Premier League Table 2026/27</title><meta content="onefootball://competition/9?seasonId=%s&amp;view=table">`, season)
		case "/feeds/il/zh/competitions/9/" + season + "/standings.json":
			feedCalls.Add(1)
			_, _ = fmt.Fprint(w, strings.ReplaceAll(footballTestTable, "50001", season))
		default:
			legacyCalls.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	cfg := product.Load()
	cfg.OneFootballSite, cfg.OneFootballFeed, cfg.StandingsUpstream = upstream.URL, upstream.URL, upstream.URL
	s := New(cfg, "test", "onefootball", false)
	defer s.Close()
	get := func() *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/standings", nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"provider":"onefootball"`) {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		return response
	}
	get()
	get()
	if pageCalls.Load() != 1 || feedCalls.Load() != 1 || legacyCalls.Load() != 0 {
		t.Fatalf("requested unselected leagues or missed cache: page=%d feed=%d legacy=%d", pageCalls.Load(), feedCalls.Load(), legacyCalls.Load())
	}
	nextSeason.Store(true)
	s.mu.Lock()
	delete(s.metadata, "onefootball-season|"+upstream.URL+"|9")
	s.mu.Unlock()
	if response := get(); !strings.Contains(response.Body.String(), `"seasonId":"50002"`) || pageCalls.Load() != 2 || feedCalls.Load() != 2 {
		t.Fatalf("season rollover was pinned: %s", response.Body.String())
	}
	if s.onefootballClient == s.standingsClient || s.onefootballClient == s.client || s.onefootballClient == s.hiqiuClient || s.competitionClient == s.onefootballClient {
		t.Fatal("football, basketball, HTML and match transports must be independent")
	}
	response := httptest.NewRecorder()
	s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/standings?leagueSlug=unknown-league", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown league status=%d", response.Code)
	}
}

func TestOnefootballDiscoveryFallbackAndInvalidTableRetry(t *testing.T) {
	var pageCalls, feedCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/en/") {
			pageCalls.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path != "/feeds/il/zh/competitions/9/43541/standings.json" {
			t.Errorf("unexpected seed path %s", r.URL.Path)
		}
		if feedCalls.Add(1) == 1 {
			_, _ = fmt.Fprint(w, `{"error":"temporarily unavailable"}`)
		} else {
			_, _ = fmt.Fprint(w, footballTestTable)
		}
	}))
	defer upstream.Close()
	cfg := product.Load()
	cfg.OneFootballSite, cfg.OneFootballFeed = upstream.URL, upstream.URL
	s := New(cfg, "test", "fallback", false)
	defer s.Close()
	if _, _, err := s.onefootballStandings(context.Background(), footballCompetitions[0]); err == nil {
		t.Fatal("invalid JSON envelope should fail")
	}
	data, _, err := s.onefootballStandings(context.Background(), footballCompetitions[0])
	if err != nil || asMap(data["standing"])["seasonId"] != "50001" || asMap(data["standing"])["season"] != "" || pageCalls.Load() != 1 || feedCalls.Load() != 2 {
		t.Fatalf("fallback/retry data=%v err=%v page=%d feed=%d", data, err, pageCalls.Load(), feedCalls.Load())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if _, _, err = s.onefootballStandings(ctx, footballCompetitions[0]); err == nil || time.Since(start) > time.Second {
		t.Fatalf("canceled request did not stop promptly: %v", err)
	}
}

func TestOnefootballFailedRefreshKeepsLastValidatedTable(t *testing.T) {
	refresh := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refresh <- struct{}{}
		_, _ = fmt.Fprint(w, `{"message":"temporarily unavailable"}`)
	}))
	defer upstream.Close()
	cfg := product.Load()
	cfg.OneFootballFeed = upstream.URL
	s := New(cfg, "test", "stale-table", false)
	defer s.Close()
	seasonBody, _ := json.Marshal(competitionSeason{ID: "50001", Label: "2026-27"})
	s.store("onefootball-season|"+cfg.OneFootballSite+"|9", seasonBody, time.Hour)
	key := "onefootball|" + upstream.URL + "/feeds/il/zh/competitions/9/50001/standings.json"
	s.mu.Lock()
	s.metadata[key] = cachedResponse{body: []byte(footballTestTable), expires: time.Now().Add(-time.Second), staleUntil: time.Now().Add(time.Minute)}
	s.mu.Unlock()
	data, stale, err := s.onefootballStandings(context.Background(), footballCompetitions[0])
	if err != nil || !stale || asMap(data["standing"])["seasonId"] != "50001" {
		t.Fatalf("stale table unavailable: data=%v stale=%v err=%v", data, stale, err)
	}
	select {
	case <-refresh:
	case <-time.After(time.Second):
		t.Fatal("stale table did not refresh")
	}
	flight := s.startMetadata(key, "onefootball", "/feeds/il/zh/competitions/9/50001/standings.json", nil)
	<-flight.done
	if flight.err == nil {
		t.Fatal("invalid refresh was accepted")
	}
	if body, ok := s.stale(key); !ok || string(body) != footballTestTable {
		t.Fatalf("invalid refresh replaced last validated table: %s", body)
	}
}

func TestFootballFallbackValidatesBeforeCachingAndKeepsLeagueChoices(t *testing.T) {
	for _, invalid := range []string{`{"standing":{"leagueSlug":"laliga","rows":[]}}`, `{"standing":{"leagueSlug":"premier-league"}}`} {
		t.Run(invalid, func(t *testing.T) {
			var legacyCalls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/standings/page" {
					http.Error(w, "Access Denied", http.StatusForbidden)
					return
				}
				if r.URL.Query().Get("leagueSlug") != "premier-league" {
					t.Errorf("wrong fallback league: %s", r.URL.RawQuery)
				}
				if legacyCalls.Add(1) == 1 {
					fmt.Fprint(w, invalid)
					return
				}
				fmt.Fprint(w, `{"standing":{"leagueSlug":"premier-league","league":"英超","rows":[{"team":"球队","logoPath":"https://example.com/team.png","points":0}]}}`)
			}))
			defer upstream.Close()
			cfg := product.Load()
			cfg.OneFootballSite, cfg.OneFootballFeed, cfg.StandingsUpstream = upstream.URL, upstream.URL, upstream.URL
			s := New(cfg, "test", "fallback", false)
			defer s.Close()
			request := func() *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				s.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/standings?leagueSlug=premier-league", nil))
				return response
			}
			failed := request()
			var envelope struct {
				Data struct {
					Tabs []interface{} `json:"tabs"`
				} `json:"data"`
			}
			if err := json.Unmarshal(failed.Body.Bytes(), &envelope); err != nil || failed.Code != http.StatusBadGateway || len(envelope.Data.Tabs) != 25 {
				t.Fatalf("failure lost choices: %d %s", failed.Code, failed.Body.String())
			}
			response := request()
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"provider":"xixi"`) || !strings.Contains(response.Body.String(), `"points":0`) || legacyCalls.Load() != 2 {
				t.Fatalf("bad cache or fallback: %d %s calls=%d", response.Code, response.Body.String(), legacyCalls.Load())
			}
			if !strings.Contains(response.Body.String(), `"logoPath":"https://example.com/team.png"`) {
				t.Fatal("fallback dropped logos")
			}
		})
	}
}

func TestFootballFallbackDoesNotRequestUnavailableLeagueOrCanceledNavigation(t *testing.T) {
	var legacyCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/standings/page" {
			legacyCalls.Add(1)
		}
		http.Error(w, "Access Denied", http.StatusForbidden)
	}))
	defer upstream.Close()
	cfg := product.Load()
	cfg.OneFootballSite, cfg.OneFootballFeed, cfg.StandingsUpstream = upstream.URL, upstream.URL, upstream.URL
	s := New(cfg, "test", "no-fallback", false)
	defer s.Close()
	for _, slug := range []string{"afc-asian-cup", "premier-league"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v2/standings?leagueSlug="+slug, nil)
		if slug == "premier-league" {
			ctx, cancel := context.WithCancel(req.Context())
			cancel()
			req = req.WithContext(ctx)
		}
		response := httptest.NewRecorder()
		s.ServeHTTP(response, req)
		if response.Code == http.StatusOK {
			t.Fatalf("unexpected success: %s", response.Body.String())
		}
	}
	if legacyCalls.Load() != 0 {
		t.Fatal("requested an unavailable or canceled fallback")
	}
}
