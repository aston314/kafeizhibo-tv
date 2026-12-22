package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type feedItem struct {
	ID             string      `json:"id,omitempty"`
	Source         string      `json:"source"`
	SourceLabel    string      `json:"source_label"`
	Kind           string      `json:"kind"`
	RoomID         string      `json:"room_id,omitempty"`
	MatchID        string      `json:"match_id,omitempty"`
	ReplayID       string      `json:"replay_id,omitempty"`
	PlayID         string      `json:"play_id,omitempty"`
	Title          string      `json:"title"`
	LeagueName     string      `json:"league_name,omitempty"`
	Sport          string      `json:"sport,omitempty"`
	HomeTeam       string      `json:"home_team,omitempty"`
	AwayTeam       string      `json:"away_team,omitempty"`
	HomeTeamLogo   string      `json:"home_team_logo,omitempty"`
	AwayTeamLogo   string      `json:"away_team_logo,omitempty"`
	HomeScore      interface{} `json:"home_score,omitempty"`
	AwayScore      interface{} `json:"away_score,omitempty"`
	Status         string      `json:"status"`
	StartTime      string      `json:"start_time,omitempty"`
	Cover          string      `json:"cover,omitempty"`
	Heat           interface{} `json:"heat,omitempty"`
	SignalCount    int         `json:"signal_count,omitempty"`
	RecordingCount int         `json:"recording_count,omitempty"`
	SportType      string      `json:"sport_type,omitempty"`
	MatchDate      int64       `json:"match_date,omitempty"`
	Event          bool        `json:"event,omitempty"`
}

type sourceState struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
	Code    int    `json:"code,omitempty"`
	Count   int    `json:"count"`
	Stale   bool   `json:"stale,omitempty"`
}

type feedResult struct {
	Source     string
	Items      []feedItem
	Total      *int
	HasMore    bool
	NextCursor string
	State      sourceState
}

type feedResponse struct {
	Success bool                   `json:"success"`
	Code    int                    `json:"code"`
	Message string                 `json:"message,omitempty"`
	Data    feedResponseData       `json:"data"`
	Sources map[string]sourceState `json:"sources"`
}

type feedResponseData struct {
	Items      []feedItem `json:"items"`
	Total      *int       `json:"total,omitempty"`
	Page       int        `json:"page"`
	PageSize   int        `json:"pageSize"`
	HasMore    bool       `json:"hasMore"`
	NextCursor string     `json:"nextCursor,omitempty"`
}

func (s *Server) apiV2(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch {
	case r.URL.Path == "/api/v2/update":
		s.checkForUpdate(w, r)
	case r.URL.Path == "/api/v2/feed":
		s.aggregateFeed(w, r)
	case r.URL.Path == "/api/v2/standings":
		s.standings(w, r)
	case r.URL.Path == "/api/v2/categories":
		if r.URL.Query().Get("source") == "hiqiu" {
			s.hiqiuCategories(w, r)
		} else {
			s.raketCategories(w, r)
		}
	case r.URL.Path == "/api/v2/tv/channels":
		s.tvChannels(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/v2/room/"):
		s.unifiedRoom(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/v2/play/"):
		s.resolvePlayback(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) standings(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("source") != "" && r.URL.Query().Get("source") != "standings" {
		http.NotFound(w, r)
		return
	}
	league := strings.TrimSpace(r.URL.Query().Get("leagueSlug"))
	if league == "" {
		league = "premier-league"
	}
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": fixtureStandings(league)})
		return
	}
	ctx, cancel := upstreamIdleContext(r.Context(), s.feedTimeout, maxUpstreamRequestTime)
	defer cancel()
	if competition, ok := findFootballCompetition(league); ok {
		data, stale, err := s.onefootballStandings(ctx, competition)
		if err != nil && ctx.Err() == nil && hasLegacyFootballStandings(league) {
			data, stale, err = s.legacyStandings(ctx, league)
		}
		if err != nil {
			writeStandingsError(w, league, err)
			return
		}
		if stale {
			w.Header().Set("X-KafeiTV-Cache", "stale")
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": data})
		return
	}
	if league != "nba" && league != "cba" {
		http.Error(w, "unknown standings league", http.StatusNotFound)
		return
	}
	data, stale, err := s.legacyStandings(ctx, league)
	if err != nil {
		writeStandingsError(w, league, err)
		return
	}
	if stale {
		w.Header().Set("X-KafeiTV-Cache", "stale")
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": data})
}

func hasLegacyFootballStandings(league string) bool {
	switch league {
	case "premier-league", "laliga", "bundesliga", "serie-a", "ligue-1", "champions-league", "europa-league", "saudi-professional-league", "mls":
		return true
	}
	return false
}

func (s *Server) legacyStandings(ctx context.Context, league string) (map[string]interface{}, bool, error) {
	query := url.Values{"leagueSlug": {league}}
	body, stale, err := s.fetchSource(ctx, "standings", "/api/v1/standings/page", query, true)
	if err != nil {
		return nil, false, err
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, false, errors.New("invalid standings response")
	}
	standing := asMap(payload["standing"])
	standing["provider"] = "xixi"
	payload["tabs"] = standingsTabs()
	return payload, stale, nil
}

func writeStandingsError(w http.ResponseWriter, league string, err error) {
	status, message := upstreamFailure("standings", err)
	writeJSON(w, status, map[string]interface{}{"success": false, "code": status, "message": message,
		"data": map[string]interface{}{"tabs": standingsTabs(), "standing": map[string]interface{}{"leagueSlug": league}}})
}

func (s *Server) checkForUpdate(w http.ResponseWriter, r *http.Request) {
	manifestURL := strings.TrimSpace(s.cfg.UpdateManifest)
	if manifestURL == "" {
		http.Error(w, "update manifest is not configured", http.StatusServiceUnavailable)
		return
	}
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"schema": 1, "package_name": s.cfg.ApplicationID, "version_code": s.cfg.VersionCode, "version_name": s.cfg.VersionName, "release_notes": "fixture"}})
		return
	}
	cacheKey := "update-manifest|" + manifestURL
	if body, ok := s.cached(cacheKey); ok {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": json.RawMessage(body)})
		return
	}
	parsed, err := url.Parse(manifestURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		http.Error(w, "invalid update manifest URL", http.StatusBadGateway)
		return
	}
	parsed.RawQuery = "check=" + strconv.FormatInt(time.Now().UnixNano(), 10)
	origin := parsed.String()
	var body []byte
	var lastErr error
	for _, source := range updateSources(origin, s.updateProxies) {
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		req, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if requestErr != nil {
			cancel()
			lastErr = requestErr
			continue
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Cache-Control", "no-cache")
		resp, requestErr := s.client.Do(req)
		if requestErr == nil {
			var readErr error
			if resp.StatusCode < 200 || resp.StatusCode > 299 {
				requestErr = fmt.Errorf("update service returned HTTP %d", resp.StatusCode)
			} else {
				body, readErr = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				if readErr != nil {
					requestErr = readErr
				} else if !json.Valid(body) {
					requestErr = errors.New("invalid update manifest")
				} else {
					var manifest struct {
						PackageName string `json:"package_name"`
					}
					if json.Unmarshal(body, &manifest) != nil || manifest.PackageName != s.cfg.ApplicationID {
						requestErr = errors.New("update package mismatch")
					}
				}
			}
			_ = resp.Body.Close()
		}
		cancel()
		if requestErr == nil {
			s.store(cacheKey, body, 5*time.Minute)
			writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": json.RawMessage(body)})
			return
		}
		lastErr = requestErr
	}
	if body, staleOK := s.stale(cacheKey); staleOK {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "stale": true, "data": json.RawMessage(body)})
		return
	}
	if lastErr == nil {
		lastErr = errors.New("no update source available")
	}
	http.Error(w, "update manifest unavailable: "+lastErr.Error(), http.StatusBadGateway)
}

func updateSources(origin string, proxies []string) []string {
	sources := make([]string, 0, len(proxies)+1)
	seen := make(map[string]bool, len(proxies)+1)
	for _, proxy := range proxies {
		prefix := strings.TrimSpace(proxy)
		if prefix == "" {
			continue
		}
		source := strings.TrimRight(prefix, "/") + "/" + origin
		if !seen[source] {
			sources = append(sources, source)
			seen[source] = true
		}
	}
	if !seen[origin] {
		sources = append(sources, origin)
	}
	return sources
}

func (s *Server) aggregateFeed(w http.ResponseWriter, r *http.Request) {
	view := r.URL.Query().Get("view")
	if view != "live" && view != "schedule" && view != "replay" {
		view = "home"
	}
	filter := r.URL.Query().Get("source")
	if filter == "doubao" {
		writeJSON(w, http.StatusGone, map[string]interface{}{"success": false, "code": http.StatusGone, "message": "豆包直播已下线"})
		return
	}
	if filter != "" && filter != "all" && filter != "kafei" && filter != "hiqiu" && filter != "raket" {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{"success": false, "code": http.StatusBadRequest, "message": "未知直播来源"})
		return
	}
	category := r.URL.Query().Get("category")
	if category == "" {
		category = "all"
	}
	page := intQuery(r.URL.Query(), "page", 1)
	size := intQuery(r.URL.Query(), "size", 12)
	if size > 30 {
		size = 30
	}

	sources := []string{"kafei", "hiqiu", "raket"}
	if filter != "all" {
		sources = []string{filter}
	}
	results := make(chan feedResult, len(sources))
	var wait sync.WaitGroup
	for _, source := range sources {
		wait.Add(1)
		go func(name string) {
			defer wait.Done()
			results <- s.fetchFeed(r, name, view, category, page, size)
		}(source)
	}
	wait.Wait()
	close(results)

	response := feedResponse{Success: true, Code: 0, Data: feedResponseData{Items: []feedItem{}, Page: page, PageSize: size}, Sources: make(map[string]sourceState)}
	failed := 0
	bySource := make(map[string]feedResult, len(sources))
	for result := range results {
		name := result.StateName()
		bySource[name] = result
		response.Sources[name] = result.State
		if result.State.Status == "error" {
			failed++
			continue
		}
		if result.Total != nil {
			if response.Data.Total == nil {
				zero := 0
				response.Data.Total = &zero
			}
			*response.Data.Total += *result.Total
		}
		response.Data.HasMore = response.Data.HasMore || result.HasMore
		if response.Data.NextCursor == "" {
			response.Data.NextCursor = result.NextCursor
		}
	}
	// Interleave sources so a healthy source is visible even when another one
	// returns a large page. The page size remains the size of the unified feed.
	for index := 0; len(response.Data.Items) < size; index++ {
		added := false
		for _, source := range sources {
			result, ok := bySource[source]
			if !ok || index >= len(result.Items) {
				continue
			}
			response.Data.Items = append(response.Data.Items, result.Items[index])
			added = true
			if len(response.Data.Items) >= size {
				break
			}
		}
		if !added {
			break
		}
	}
	if len(response.Data.Items) == 0 && failed == len(sources) {
		response.Success = false
		response.Code = http.StatusBadGateway
		response.Message = "所有直播来源暂时不可用"
		if len(sources) == 1 {
			state := response.Sources[sources[0]]
			response.Message = state.Message
			if state.Code != 0 {
				response.Code = state.Code
			}
		}
		writeJSON(w, response.Code, response)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// StateName preserves the source name without duplicating it in the public state.
func (r feedResult) StateName() string {
	return r.Source
}

func (s *Server) fetchFeed(r *http.Request, source, view, category string, page, size int) feedResult {
	if source == "raket" {
		return s.raketFeed(r, view, category, page, size)
	}
	if source == "hiqiu" {
		return s.hiqiuFeed(r, view, category, page, size)
	}
	result := feedResult{Source: source, State: sourceState{Status: "error", Message: source + ": 上游暂时不可用"}}
	var requestPath string
	query := url.Values{}
	cacheable := true
	switch source {
	case "kafei":
		switch view {
		case "home", "live":
			requestPath = "/api/v1/archor"
			query.Set("type", kafeiCategory(category))
		case "schedule":
			requestPath = "/api/v1/schedule"
			query.Set("type", kafeiCategory(category))
			query.Set("page", strconv.Itoa(page))
			query.Set("size", strconv.Itoa(size))
			query.Set("platform", "pc")
		case "replay":
			requestPath = "/api/v1/recordings"
			query.Set("type", kafeiCategory(category))
			query.Set("page", strconv.Itoa(page))
			query.Set("size", strconv.Itoa(size))
		}
	default:
		result.State = sourceState{Status: "error", Message: source + ": 未知来源"}
		return result
	}
	if requestPath == "" {
		result.State = sourceState{Status: "error", Message: source + ": 未知页面"}
		return result
	}
	if s.fixture {
		result.Items = fixtureFeedItems(source, view, category)
		result.Total = intPtr(len(result.Items))
		result.HasMore = false
		result.State = sourceState{Status: "ok", Count: len(result.Items), Message: source + ": fixture"}
		return result
	}
	feedCtx, cancelFeed := upstreamIdleContext(r.Context(), s.feedTimeout, maxUpstreamRequestTime)
	defer cancelFeed()
	body, stale, err := s.fetchSource(feedCtx, source, requestPath, query, cacheable)
	if err != nil {
		code, message := upstreamFailure(source, err)
		result.State = sourceState{Status: "error", Message: message, Code: code}
		return result
	}
	var envelope map[string]interface{}
	if err := json.Unmarshal(body, &envelope); err != nil {
		result.State = sourceState{Status: "error", Message: source + ": 响应格式无效"}
		return result
	}
	result.Items, result.Total, result.HasMore, result.NextCursor = normalizeFeed(source, view, envelope)
	if source == "kafei" && (view == "home" || view == "live") {
		total := len(result.Items)
		result.Total = intPtr(total)
		start := (page - 1) * size
		if start >= total {
			result.Items = []feedItem{}
		} else {
			end := start + size
			if end > total {
				end = total
			}
			result.Items = result.Items[start:end]
		}
		result.HasMore = start+len(result.Items) < total
	}
	result.State = sourceState{Status: "ok", Count: len(result.Items), Stale: stale}
	if stale {
		result.State.Status = "stale"
		result.State.Message = source + ": 使用最近可用数据"
	}
	return result
}

func (s *Server) fetchSource(ctx context.Context, source, requestPath string, query url.Values, cacheable bool) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, context.Cause(ctx)
	}
	base, client, err := s.sourceClient(source)
	if err != nil {
		return nil, false, err
	}
	fullPath, err := upstreamURL(base, requestPath, query)
	if err != nil {
		return nil, false, err
	}
	key := source + "|" + fullPath
	if cacheable {
		if body, ok := s.cached(key); ok {
			return body, false, nil
		}
		if body, ok := s.stale(key); ok {
			s.refreshMetadata(key, source, requestPath, query)
			return body, true, nil
		}
		flight := s.startMetadata(key, source, requestPath, query)
		select {
		case <-ctx.Done():
			return nil, false, context.Cause(ctx)
		case <-flight.done:
			return flight.body, false, flight.err
		}
	}
	method := http.MethodGet
	var requestBody io.Reader
	if source == "raket" {
		method = http.MethodPost
		payload := map[string]interface{}{}
		for name := range query {
			payload[name] = query.Get(name)
		}
		if date := query.Get("date"); date != "" {
			payload["date"] = json.Number(date)
		}
		if query.Get("fresh") == "true" {
			payload["fresh"] = true
		}
		body, marshalErr := json.Marshal(payload)
		if marshalErr != nil {
			return nil, false, marshalErr
		}
		requestBody = strings.NewReader(string(body))
		fullPath, err = upstreamURL(base, requestPath, nil)
		if err != nil {
			return nil, false, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, fullPath, requestBody)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 10; TV) AppleWebKit/537.36 Chrome/120 Safari/537.36")
	if source == "hiqiu" {
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		req.Header.Set("Referer", strings.TrimRight(base, "/")+"/")
		req.Header.Set("Origin", strings.TrimRight(base, "/"))
		req.Header.Set("Sec-Fetch-Dest", "empty")
		req.Header.Set("Sec-Fetch-Mode", "cors")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if source == "standings" {
		req.Header.Set("Referer", strings.TrimRight(base, "/")+"/")
	}
	if source == "raket" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Referer", strings.TrimRight(base, "/")+"/sports")
		req.Header.Set("Origin", strings.TrimRight(base, "/"))
		req = req.WithContext(withRecoverySafePost(req.Context()))
	}
	resp, lastErr := client.Do(req)
	if lastErr == nil {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamBody+1))
		_ = resp.Body.Close()
		if readErr == nil && len(body) > maxUpstreamBody {
			readErr = errors.New("upstream response too large")
		}
		if readErr == nil && resp.StatusCode >= 200 && resp.StatusCode <= 299 && !json.Valid(body) {
			readErr = errors.New("invalid upstream JSON")
		}
		if readErr == nil && resp.StatusCode >= 200 && resp.StatusCode <= 299 {
			if source == "onefootball" {
				parts := strings.Split(strings.Trim(requestPath, "/"), "/")
				if len(parts) != 7 {
					return nil, false, errors.New("invalid OneFootball table path")
				}
				if _, err := normalizeOnefootball(body, footballCompetition{ID: parts[4]}, competitionSeason{}); err != nil {
					return nil, false, err
				}
			}
			if source == "standings" && requestPath == "/api/v1/standings/page" {
				var payload map[string]interface{}
				if err := json.Unmarshal(body, &payload); err != nil || firstString(asMap(payload["standing"]), "leagueSlug") != query.Get("leagueSlug") {
					return nil, false, errors.New("invalid standings response")
				}
				if _, ok := asMap(payload["standing"])["rows"].([]interface{}); !ok {
					return nil, false, errors.New("invalid standings rows")
				}
			}
			return body, false, nil
		}
		if readErr != nil {
			lastErr = readErr
		} else {
			lastErr = fmt.Errorf("upstream status %d", resp.StatusCode)
		}
	}
	return nil, false, lastErr
}

type metadataFlight struct {
	done chan struct{}
	body []byte
	err  error
}

// A navigation owns its wait, not the metadata fetch. Switching away cancels
// that wait immediately; switching back joins the same bounded fetch rather
// than repeatedly discarding a nearly complete TLS connection and response.
// Keys include source, path and query. Playback never enters this path.
func (s *Server) startMetadata(key, source, requestPath string, query url.Values) *metadataFlight {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.metadataFlights == nil {
		s.metadataFlights = make(map[string]*metadataFlight)
	}
	if flight := s.metadataFlights[key]; flight != nil {
		return flight
	}
	flight := &metadataFlight{done: make(chan struct{})}
	// Recheck under the lock: another fetch may have just populated the cache.
	if entry, ok := s.metadata[key]; ok && time.Now().Before(entry.expires) {
		flight.body = entry.body
		close(flight.done)
		return flight
	}
	// Rapid navigation must not leave unbounded background work behind.
	sourceFlights := 0
	for flightKey := range s.metadataFlights {
		if strings.HasPrefix(flightKey, source+"|") {
			sourceFlights++
		}
	}
	if sourceFlights >= 8 {
		flight.err = errors.New("metadata requests busy")
		close(flight.done)
		return flight
	}
	s.metadataFlights[key] = flight
	queryCopy := url.Values{}
	for name, values := range query {
		queryCopy[name] = append([]string(nil), values...)
	}
	go func() {
		ctx, cancel := upstreamIdleContext(context.Background(), s.feedTimeout, maxUpstreamRequestTime)
		defer cancel()
		body, _, err := s.fetchSource(ctx, source, requestPath, queryCopy, false)
		if err == nil {
			s.store(key, body, 30*time.Second)
		}
		s.mu.Lock()
		flight.body, flight.err = body, err
		delete(s.metadataFlights, key)
		close(flight.done)
		s.mu.Unlock()
	}()
	return flight
}

// Navigation can use recently fetched real metadata immediately. Cold loads
// and stale refreshes share the same per-key flight; playback is excluded.
func (s *Server) refreshMetadata(key, source, requestPath string, query url.Values) {
	s.startMetadata(key, source, requestPath, query)
}

func (s *Server) sourceClient(source string) (string, *http.Client, error) {
	switch source {
	case "kafei":
		return s.cfg.Upstream, s.client, nil
	case "standings":
		return s.cfg.StandingsUpstream, s.standingsClient, nil
	case "onefootball":
		return s.cfg.OneFootballFeed, s.onefootballClient, nil
	case "raket":
		return s.cfg.RaketUpstream, s.raketClient, nil
	case "hiqiu":
		return s.cfg.HiqiuUpstream, s.hiqiuClient, nil
	default:
		return "", nil, errors.New("unknown source")
	}
}

func normalizeFeed(source, view string, envelope map[string]interface{}) ([]feedItem, *int, bool, string) {
	data := asMap(envelope["data"])
	items := normalizeKafeiItems(view, rowsFromEnvelope(envelope))
	total := asInt(envelope["total"])
	if total == 0 {
		total = asInt(data["total"])
	}
	hasMore := false
	if view == "schedule" || view == "replay" {
		hasMore = len(items) >= 12
	}
	return items, intPtr(total), hasMore, ""
}

func normalizeKafeiItems(view string, rows []interface{}) []feedItem {
	items := make([]feedItem, 0, len(rows))
	for _, raw := range rows {
		m := asMap(raw)
		if m == nil {
			continue
		}
		kind := "live"
		if view == "schedule" {
			kind = "match"
		} else if view == "replay" {
			kind = "replay"
		}
		room := firstString(m, "room_id", "roomId", "archor_id")
		match := firstString(m, "match_id", "matchId", "id")
		home := firstString(m, "home_team", "homeTeam")
		away := firstString(m, "away_team", "awayTeam")
		matchInfo := asMap(m["match_info"])
		if matchInfo == nil {
			matchInfo = asMap(m["matchInfo"])
		}
		league := firstString(m, "league_name", "league")
		title := firstString(m, "title")
		if title == "" {
			title = strings.TrimSpace(home + " VS " + away)
		}
		id := room
		if id == "" {
			id = match
		}
		items = append(items, feedItem{
			ID: id, Source: "kafei", SourceLabel: "咖啡直播", Kind: kind,
			RoomID: room, MatchID: match, Title: title, LeagueName: league,
			HomeTeamLogo: normalizedTeamLogo("https://kafeizhibo.cc", []map[string]interface{}{m, matchInfo}, "home_team_logo", "homeTeamLogo", "homeLogo"),
			AwayTeamLogo: normalizedTeamLogo("https://kafeizhibo.cc", []map[string]interface{}{m, matchInfo}, "away_team_logo", "awayTeamLogo", "awayLogo"),
			HomeTeam:     home, AwayTeam: away, HomeScore: value(m, "home_score", "homeScore"), AwayScore: value(m, "away_score", "awayScore"),
			Status: normalizeKafeiStatus(firstString(m, "status")), StartTime: firstString(m, "start_time", "startTime", "match_time"),
			Cover: absoluteURL("https://kafeizhibo.cc", firstString(m, "screenshot", "cover_image", "cover")), Heat: value(m, "heat", "popularity"),
			SignalCount: asInt(value(m, "signal_count", "signalCount")), RecordingCount: asInt(value(m, "recording_count", "recordingCount")),
		})
	}
	return items
}

func (s *Server) unifiedRoom(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v2/room/"), "/")
	if len(parts) == 2 && parts[0] == "tv" {
		s.tvRoom(w, r, parts[1])
		return
	}
	if len(parts) == 2 && parts[0] == "raket" {
		s.raketRoom(w, r, parts[1])
		return
	}
	if len(parts) == 2 && parts[0] == "hiqiu" {
		s.hiqiuRoom(w, r, parts[1])
		return
	}
	if len(parts) != 2 || parts[0] != "kafei" {
		http.NotFound(w, r)
		return
	}
	source, id := parts[0], parts[1]
	if s.fixture {
		writeJSON(w, http.StatusOK, fixtureRoom(source, id, r.URL.Query().Get("kind")))
		return
	}
	var requestPath string
	if source == "kafei" {
		requestPath = "/api/v1/room/" + url.PathEscape(id)
	} else {
		if r.URL.Query().Get("kind") == "replay" {
			requestPath = "/api/v1/playbacks/" + url.PathEscape(id)
		} else {
			requestPath = "/api/v1/public/signals/" + url.PathEscape(id)
		}
	}
	ctx, cancel := upstreamIdleContext(r.Context(), s.roomTimeout, maxUpstreamRequestTime)
	defer cancel()
	body, stale, err := s.fetchSource(ctx, source, requestPath, url.Values{}, false)
	if err != nil {
		writeUpstreamError(w, source, err)
		return
	}
	var envelope map[string]interface{}
	if err := json.Unmarshal(body, &envelope); err != nil {
		http.Error(w, "invalid upstream response", http.StatusBadGateway)
		return
	}
	data := asMap(envelope["data"])
	result := map[string]interface{}{"source": source, "stale": stale, "signals": []interface{}{}}
	result["status"] = normalizeKafeiRoomStatus(data)
	result["signals"] = normalizeKafeiSignals(data)
	result["title"] = firstString(data, "name", "title")
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": result})
}

func (s *Server) resolvePlayback(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v2/play/"), "/")
	if len(parts) == 3 && parts[0] == "tv" && parts[1] == "hd" {
		s.tvHDPlay(w, r, parts[2])
		return
	}
	if len(parts) == 3 && parts[0] == "tv" && parts[1] == "app" {
		s.tvAppPlay(w, r, parts[2])
		return
	}
	if len(parts) == 3 && parts[0] == "tv" && parts[1] == "cdrm" {
		s.tvCDRMPlay(w, r, parts[2])
		return
	}
	if len(parts) == 3 && parts[0] == "tv" && parts[1] == "web" {
		s.tvWebPlay(w, r, parts[2])
		return
	}
	if len(parts) == 3 && parts[0] == "tv" && parts[1] == "live" {
		s.tvPlay(w, r, parts[2])
		return
	}
	if len(parts) == 3 && parts[0] == "raket" && parts[1] == "live" {
		s.raketPlay(w, r, parts[2])
		return
	}
	if len(parts) == 3 && parts[0] == "hiqiu" && (parts[1] == "live" || parts[1] == "replay") {
		s.hiqiuPlay(w, r, parts[1], parts[2])
		return
	}
	if len(parts) != 3 || parts[0] != "kafei" || (parts[1] != "live" && parts[1] != "replay") {
		http.NotFound(w, r)
		return
	}
	source, id := parts[0], parts[2]
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "data": map[string]interface{}{"url": "https://test.invalid/live/demo.m3u8", "kind": "hls", "status": "live"}})
		return
	}
	ctx, cancel := upstreamIdleContext(r.Context(), s.playbackTimeout, maxUpstreamRequestTime)
	defer cancel()
	room, err := s.roomData(ctx, source, id)
	if err != nil {
		writeUpstreamError(w, source, err)
		return
	}
	signals := normalizeKafeiSignals(room)
	index, _ := strconv.Atoi(r.URL.Query().Get("signal"))
	if index < 0 || index >= len(signals) {
		index = 0
	}
	if len(signals) == 0 {
		http.Error(w, "no playback signal", http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"url": firstString(asMap(signals[index]), "url"), "kind": "hls", "status": normalizeKafeiRoomStatus(room)}})
}

func (s *Server) roomData(ctx context.Context, source, id string) (map[string]interface{}, error) {
	body, _, err := s.fetchSource(ctx, source, "/api/v1/room/"+url.PathEscape(id), url.Values{}, false)
	if err != nil {
		return nil, err
	}
	var envelope map[string]interface{}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	return asMap(envelope["data"]), nil
}

func normalizeKafeiSignals(data map[string]interface{}) []interface{} {
	values := asSlice(data["signals"])
	if len(values) == 0 {
		values = asSlice(data["streams"])
	}
	result := []interface{}{}
	for _, raw := range values {
		m := asMap(raw)
		if m != nil {
			result = append(result, map[string]interface{}{"name": firstString(m, "name", "title", "label"), "url": firstString(m, "url", "stream_url", "play_url", "m3u8")})
		}
	}
	if len(result) == 0 {
		if stream := firstString(data, "stream_url"); stream != "" {
			result = append(result, map[string]interface{}{"name": "默认线路", "url": stream})
		}
	}
	return result
}

func fixtureFeedItems(source, view, category string) []feedItem {
	if source == "hiqiu" {
		rows := []map[string]interface{}{
			{"id": "fixture-live-1", "sport": "football", "league": "英超", "home": map[string]interface{}{"name": "阿森纳", "logo": "https://cdn.example/home.png"}, "away": map[string]interface{}{"name": "曼城", "logo": "https://cdn.example/away.png"}, "hs": 1, "as": 0, "ts": int64(1797166800000), "status": "live", "signals": []interface{}{map[string]interface{}{"name": "直播30", "src": "https://stream.example/live.m3u8"}}, "hot": true},
			{"id": "fixture-upcoming-2", "sport": "basketball", "league": "NBA", "home": map[string]interface{}{"name": "湖人"}, "away": map[string]interface{}{"name": "勇士"}, "ts": int64(1797170400000), "status": "upcoming", "signals": []interface{}{}},
			{"id": "fixture-replay-3", "sport": "football", "league": "西甲", "home": map[string]interface{}{"name": "巴萨"}, "away": map[string]interface{}{"name": "皇马"}, "hs": 2, "as": 1, "ts": int64(1797080400000), "status": "end", "hasReplay": true, "signals": []interface{}{}},
		}
		items := make([]feedItem, 0, len(rows))
		for _, row := range rows {
			item, ok := normalizeHiqiuMatch(row, view)
			if ok && hiqiuCategoryMatches(category, row, item.LeagueName) {
				items = append(items, item)
			}
		}
		return items
	}
	if source == "kafei" {
		rows := fixtureLive(category)
		return normalizeKafeiItems(view, mapsToInterfaces(rows))
	}
	return []feedItem{}
}

func fixtureStandings(league string) map[string]interface{} {
	tabs := standingsTabs()
	if league == "cba" {
		return map[string]interface{}{"tabs": tabs, "standing": map[string]interface{}{"leagueSlug": "cba", "league": "CBA", "sport": "篮球", "season": "示例赛季", "rows": []interface{}{
			map[string]interface{}{"rank": 1, "team": "辽宁", "wins": 16, "losses": 4, "winPercent": 0.8, "gamesBehind": nil, "streak": "1连胜"},
			map[string]interface{}{"rank": 2, "team": "广东", "wins": 15, "losses": 5, "winPercent": 0.75, "gamesBehind": 1, "streak": "1连负"},
		}}}
	}
	if league == "nba" {
		return map[string]interface{}{"tabs": tabs, "standing": map[string]interface{}{"leagueSlug": "nba", "league": "NBA", "sport": "篮球", "season": "2026-2027", "rows": []interface{}{
			map[string]interface{}{"group": "东部", "rank": 1, "team": "76人", "wins": 16, "losses": 5, "winPercent": 0.762, "gamesBehind": nil, "streak": "1连负"},
			map[string]interface{}{"group": "东部", "rank": 2, "team": "尼克斯", "wins": 15, "losses": 5, "winPercent": 0.75, "gamesBehind": 0.5, "streak": "2连胜"},
			map[string]interface{}{"group": "西部", "rank": 1, "team": "马刺", "wins": 16, "losses": 4, "winPercent": 0.8, "gamesBehind": nil, "streak": "1连胜"},
			map[string]interface{}{"group": "西部", "rank": 2, "team": "掘金", "wins": 15, "losses": 5, "winPercent": 0.75, "gamesBehind": 1, "streak": "1连负"},
		}}}
	}
	competition, ok := findFootballCompetition(league)
	if !ok {
		competition = footballCompetitions[0]
	}
	return map[string]interface{}{"tabs": tabs, "standing": map[string]interface{}{"leagueSlug": competition.Slug, "league": competition.Name, "sport": "足球", "season": "示例赛季", "rows": []interface{}{
		map[string]interface{}{"rank": 1, "team": "阿森纳", "played": 11, "wins": 9, "draws": 1, "losses": 1, "goalsFor": 17, "goalsAgainst": 7, "points": 28},
		map[string]interface{}{"rank": 2, "team": "布莱顿", "played": 11, "wins": 7, "draws": 1, "losses": 3, "goalsFor": 26, "goalsAgainst": 9, "points": 22},
	}}}
}

func fixtureRoom(source, id, kind string) map[string]interface{} {
	if source == "hiqiu" {
		playKind := "live"
		status := "live"
		if kind == "replay" {
			playKind = "replay"
			status = "finished"
		}
		return map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"source": source, "status": status, "title": "英超 阿森纳 VS 曼城", "league": "英超", "signals": []interface{}{map[string]interface{}{"name": "直播30", "resolve": "/api/v2/play/hiqiu/" + playKind + "/" + url.PathEscape(id) + "?signal=1"}, map[string]interface{}{"name": "原声62", "resolve": "/api/v2/play/hiqiu/" + playKind + "/" + url.PathEscape(id) + "?signal=2"}}}}
	}
	return map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"source": source, "status": "live", "signals": []interface{}{map[string]interface{}{"name": "普通解说", "url": "https://test.invalid/live/demo.m3u8"}, map[string]interface{}{"name": "原声", "url": "https://test.invalid/live/demo-original.m3u8"}}}}
}

func kafeiCategory(category string) string {
	if category == "all" {
		return "all"
	}
	return category
}
func normalizeKafeiStatus(value string) string {
	switch strings.ToLower(value) {
	case "live", "online", "直播中":
		return "live"
	case "finished", "ended", "已结束":
		return "finished"
	case "cancelled", "取消":
		return "cancelled"
	case "deferred", "延期":
		return "deferred"
	default:
		return "upcoming"
	}
}
func normalizeKafeiRoomStatus(data map[string]interface{}) string {
	status := firstString(data, "status")
	if status == "" {
		status = firstString(asMap(data["archor"]), "status")
	}
	return normalizeKafeiStatus(status)
}
func absoluteURL(base, value string) string {
	if value == "" || strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") {
		return value
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(value, "/")
}
func normalizedTeamLogo(base string, sources []map[string]interface{}, keys ...string) string {
	for _, source := range sources {
		if value := firstString(source, keys...); value != "" {
			return absoluteURL(base, value)
		}
	}
	return ""
}
func intPtr(value int) *int { return &value }
func mapsToInterfaces(values []map[string]interface{}) []interface{} {
	result := make([]interface{}, len(values))
	for i, value := range values {
		result[i] = value
	}
	return result
}
func rowsFromEnvelope(envelope map[string]interface{}) []interface{} {
	data := envelope["data"]
	if values, ok := data.([]interface{}); ok {
		return values
	}
	m := asMap(data)
	if m != nil {
		for _, key := range []string{"list", "rows", "items"} {
			if values, ok := m[key].([]interface{}); ok {
				return values
			}
		}
	}
	return nil
}
func asMap(value interface{}) map[string]interface{} {
	m, _ := value.(map[string]interface{})
	return m
}
func asSlice(value interface{}) []interface{} { values, _ := value.([]interface{}); return values }
func asString(value interface{}) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}
func asInt(value interface{}) int {
	switch value := value.(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case json.Number:
		n, _ := strconv.Atoi(string(value))
		return n
	case string:
		n, _ := strconv.Atoi(value)
		return n
	default:
		return 0
	}
}
func asBool(value interface{}) bool { b, _ := value.(bool); return b }
func firstString(m map[string]interface{}, keys ...string) string {
	for _, key := range keys {
		if value := asString(m[key]); value != "" && value != "<nil>" {
			return value
		}
	}
	return ""
}
func value(m map[string]interface{}, keys ...string) interface{} {
	for _, key := range keys {
		if value, ok := m[key]; ok && value != nil {
			return value
		}
	}
	return nil
}
