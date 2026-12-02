package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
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
		s.xixiStandings(w, r)
	case r.URL.Path == "/api/v2/categories":
		s.raketCategories(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/v2/room/"):
		s.unifiedRoom(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/v2/play/"):
		s.resolvePlayback(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) xixiStandings(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("source") != "" && r.URL.Query().Get("source") != "xixi" {
		http.NotFound(w, r)
		return
	}
	query := url.Values{}
	if league := strings.TrimSpace(r.URL.Query().Get("leagueSlug")); league != "" {
		query.Set("leagueSlug", league)
	}
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": fixtureXixiStandings(query.Get("leagueSlug"))})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.feedTimeout)
	defer cancel()
	body, _, err := s.fetchSource(ctx, "xixi", "/api/v1/standings/page", query, true)
	if err != nil {
		writeUpstreamError(w, "xixi", err)
		return
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err != nil || asSlice(payload["tabs"]) == nil {
		http.Error(w, "invalid standings response", http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": json.RawMessage(body)})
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
	if filter != "kafei" && filter != "doubao" && filter != "xixi" && filter != "raket" {
		filter = "all"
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

	sources := []string{"kafei", "doubao", "xixi", "raket"}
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
	case "doubao":
		switch view {
		case "home", "live":
			requestPath = "/api/v1/home/rooms"
			query.Set("category", doubaoCategory(category))
			query.Set("page", strconv.Itoa(page))
			query.Set("pageSize", strconv.Itoa(size))
			query.Set("q", "")
			query.Set("homeFallback", "true")
		case "schedule":
			requestPath = "/api/v1/home/schedules"
			query.Set("date", time.Now().Format("2006-01-02"))
			query.Set("days", "5")
			query.Set("category", doubaoCategory(category))
			query.Set("continuous", "true")
			query.Set("pageSize", strconv.Itoa(size))
			query.Set("q", "")
			if cursor := r.URL.Query().Get("cursor"); cursor != "" {
				query.Set("cursor", cursor)
			}
		case "replay":
			requestPath = "/api/v1/playbacks"
			query.Set("category", doubaoCategory(category))
			query.Set("q", "")
			query.Set("page", strconv.Itoa(page))
			query.Set("pageSize", strconv.Itoa(size))
		}
	case "xixi":
		switch view {
		case "home", "live", "schedule", "replay":
			requestPath = "/api/v1/matches/window"
			query = xixiWindowQuery(time.Now())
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
	feedCtx, cancelFeed := context.WithTimeout(r.Context(), s.feedTimeout)
	defer cancelFeed()
	var scheduleMetadata <-chan []feedItem
	if source == "doubao" && (view == "home" || view == "live") {
		metadata := make(chan []feedItem, 1)
		scheduleMetadata = metadata
		go func() {
			ctx, cancel := context.WithTimeout(feedCtx, 3500*time.Millisecond)
			defer cancel()
			body, _, err := s.fetchSource(ctx, source, "/api/v1/home/schedules", doubaoLiveScheduleQuery(category), true)
			if err != nil {
				metadata <- nil
				return
			}
			var envelope map[string]interface{}
			if json.Unmarshal(body, &envelope) != nil || envelope["success"] == false {
				metadata <- nil
				return
			}
			metadata <- normalizeDoubaoSchedules(asMap(envelope["data"]))
		}()
	}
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
	if source == "doubao" && envelope["success"] == false {
		result.State = sourceState{Status: "error", Message: source + ": 接口返回失败"}
		return result
	}
	if source == "xixi" {
		rows, ok := envelope["items"].([]interface{})
		if !ok {
			result.State = sourceState{Status: "error", Message: "西西直播: 响应格式无效"}
			return result
		}
		items := normalizeXixiMatches(view, category, rows)
		total := len(items)
		start := (page - 1) * size
		if start >= total {
			items = []feedItem{}
		} else {
			end := start + size
			if end > total {
				end = total
			}
			items = items[start:end]
		}
		result.Items = items
		result.Total = intPtr(total)
		result.HasMore = start+len(items) < total
	} else {
		result.Items, result.Total, result.HasMore, result.NextCursor = normalizeFeed(source, view, envelope)
	}
	if scheduleMetadata != nil {
		// Scores and logos enrich usable live cards; they must not hold the
		// primary list behind a separate slow schedule request.
		grace := time.NewTimer(200 * time.Millisecond)
		select {
		case schedules := <-scheduleMetadata:
			enrichDoubaoRoomItems(result.Items, schedules)
		case <-grace.C:
		case <-feedCtx.Done():
		}
		grace.Stop()
	}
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
	if source == "doubao" && (view == "home" || view == "live") && result.Total != nil {
		result.HasMore = *result.Total > page*size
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
		return nil, false, err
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
			return nil, false, ctx.Err()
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
	if source == "raket" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Referer", strings.TrimRight(base, "/")+"/sports")
		req.Header.Set("Origin", strings.TrimRight(base, "/"))
	}
	if source == "doubao" {
		req.Header.Set("Referer", strings.TrimRight(base, "/")+"/")
	} else if source == "xixi" {
		req.Header.Set("Referer", strings.TrimRight(base, "/")+"/")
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
			if source == "doubao" {
				var envelope map[string]interface{}
				if json.Unmarshal(body, &envelope) == nil && envelope["success"] == false {
					return nil, false, errors.New("upstream API rejected request")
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
		ctx, cancel := context.WithTimeout(context.Background(), s.feedTimeout)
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
	case "doubao":
		return s.cfg.DoubaoUpstream, s.doubaoClient, nil
	case "xixi":
		return s.cfg.XixiUpstream, s.xixiClient, nil
	case "raket":
		return s.cfg.RaketUpstream, s.raketClient, nil
	default:
		return "", nil, errors.New("unknown source")
	}
}

func normalizeFeed(source, view string, envelope map[string]interface{}) ([]feedItem, *int, bool, string) {
	data := asMap(envelope["data"])
	if source == "doubao" {
		if view == "home" || view == "live" {
			items := normalizeDoubaoRooms(data)
			total := asInt(data["total"])
			return items, intPtr(total), total > len(items), ""
		}
		if view == "schedule" {
			items := normalizeDoubaoSchedules(data)
			return items, intPtr(asInt(data["total"])), asBool(data["hasMore"]), asString(data["nextCursor"])
		}
		items := normalizeDoubaoReplays(data)
		return items, intPtr(asInt(data["total"])), false, ""
	}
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

func normalizeXixiMatches(view, category string, rows []interface{}) []feedItem {
	items := make([]feedItem, 0, len(rows))
	for _, raw := range rows {
		match := asMap(raw)
		if match == nil {
			continue
		}
		sport := firstString(match, "sport")
		if !xixiCategoryMatches(category, sport, asBool(match["isImportant"])) {
			continue
		}
		status := normalizeXixiStatus(firstString(match, "status"))
		replayID := firstString(match, "replayId")
		if (view == "home" || view == "live") && status != "live" {
			continue
		}
		if view == "replay" && replayID == "" {
			continue
		}
		home, away := firstString(asMap(match["home"]), "name"), firstString(asMap(match["away"]), "name")
		matchID := firstString(match, "id")
		kind := "match"
		if view == "home" || view == "live" {
			kind = "live"
		} else if view == "replay" {
			kind = "replay"
		}
		title := strings.TrimSpace(firstString(match, "league") + " " + home + " VS " + away)
		items = append(items, feedItem{
			ID: matchID, Source: "xixi", SourceLabel: "西西直播", Kind: kind,
			RoomID: matchID, MatchID: matchID, ReplayID: replayID, Title: title,
			LeagueName: firstString(match, "league"), Sport: sport, HomeTeam: home, AwayTeam: away,
			HomeTeamLogo: firstString(asMap(match["home"]), "logoPath"), AwayTeamLogo: firstString(asMap(match["away"]), "logoPath"),
			HomeScore: value(match, "homeScore"), AwayScore: value(match, "awayScore"),
			Status: status, StartTime: firstString(match, "startsAt"),
		})
	}
	return items
}

func xixiWindowQuery(now time.Time) url.Values {
	query := url.Values{}
	query.Set("from", now.AddDate(0, 0, -2).Format("2006-01-02"))
	query.Set("to", now.AddDate(0, 0, 2).Format("2006-01-02"))
	return query
}

func xixiCategoryMatches(category, sport string, important bool) bool {
	switch category {
	case "hot":
		return important
	case "1":
		return sport == "足球"
	case "2":
		return sport == "篮球"
	case "3":
		return sport == "网球"
	case "19":
		return sport == "台球" || sport == "乒乓球"
	default:
		return true
	}
}

func normalizeXixiStatus(status string) string {
	switch strings.ToLower(status) {
	case "live", "in_progress", "playing":
		return "live"
	case "finished", "ended", "complete", "completed":
		return "finished"
	case "cancelled", "canceled":
		return "cancelled"
	case "postponed", "deferred":
		return "deferred"
	default:
		return "upcoming"
	}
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

func normalizeDoubaoRooms(data map[string]interface{}) []feedItem {
	groups := make(map[string]*feedItem)
	order := []string{}
	for _, raw := range asSlice(data["items"]) {
		m := asMap(raw)
		if m == nil {
			continue
		}
		matchID := firstString(m, "matchId", "match_id", "id")
		item, ok := groups[matchID]
		if !ok {
			title := firstString(m, "title")
			item = &feedItem{ID: matchID, Source: "doubao", SourceLabel: "豆包直播", Kind: "live", MatchID: matchID, Title: title, LeagueName: firstString(m, "league"), HomeTeam: teamFromTitle(title, true), AwayTeam: teamFromTitle(title, false), HomeTeamLogo: normalizedTeamLogo("https://www.doubaozhibo.com", []map[string]interface{}{m}, "homeLogo", "home_logo", "homeTeamLogo", "teamALogo"), AwayTeamLogo: normalizedTeamLogo("https://www.doubaozhibo.com", []map[string]interface{}{m}, "awayLogo", "away_logo", "awayTeamLogo", "teamBLogo"), Status: normalizeDoubaoStatus(m["status"]), Cover: absoluteURL("https://www.doubaozhibo.com", firstString(m, "cover"))}
			groups[matchID] = item
			order = append(order, matchID)
		}
		item.SignalCount++
		if item.RoomID == "" {
			item.RoomID = playIDFromURL(firstString(m, "url"))
			item.PlayID = item.RoomID
		}
		if item.Heat == nil {
			item.Heat = value(m, "popularity")
		}
	}
	items := make([]feedItem, 0, len(order))
	for _, id := range order {
		items = append(items, *groups[id])
	}
	return items
}

func doubaoLiveScheduleQuery(category string) url.Values {
	query := url.Values{}
	query.Set("date", time.Now().Format("2006-01-02"))
	query.Set("days", "1")
	query.Set("category", doubaoCategory(category))
	query.Set("continuous", "true")
	query.Set("pageSize", "20")
	query.Set("q", "")
	return query
}

func enrichDoubaoRoomItems(items, schedules []feedItem) {
	byMatchID := make(map[string]feedItem, len(schedules))
	for _, schedule := range schedules {
		if schedule.MatchID != "" {
			byMatchID[schedule.MatchID] = schedule
		}
	}
	for index := range items {
		schedule, ok := byMatchID[items[index].MatchID]
		if !ok {
			continue
		}
		item := &items[index]
		if schedule.HomeTeam != "" {
			item.HomeTeam = schedule.HomeTeam
		}
		if schedule.AwayTeam != "" {
			item.AwayTeam = schedule.AwayTeam
		}
		if item.LeagueName == "" {
			item.LeagueName = schedule.LeagueName
		}
		if item.HomeTeamLogo == "" {
			item.HomeTeamLogo = schedule.HomeTeamLogo
		}
		if item.AwayTeamLogo == "" {
			item.AwayTeamLogo = schedule.AwayTeamLogo
		}
		if item.HomeScore == nil {
			item.HomeScore = schedule.HomeScore
		}
		if item.AwayScore == nil {
			item.AwayScore = schedule.AwayScore
		}
		if item.StartTime == "" {
			item.StartTime = schedule.StartTime
		}
	}
}

func normalizeDoubaoSchedules(data map[string]interface{}) []feedItem {
	items := []feedItem{}
	for _, raw := range asSlice(data["items"]) {
		item := asMap(raw)
		match := asMap(item["match"])
		if match == nil {
			continue
		}
		rooms := asSlice(item["rooms"])
		var first map[string]interface{}
		if len(rooms) > 0 {
			first = asMap(rooms[0])
		}
		matchID := firstString(match, "id")
		roomID := playIDFromURL(firstString(first, "url"))
		home, away := firstString(match, "home", "teamA"), firstString(match, "away", "teamB")
		items = append(items, feedItem{ID: matchID, Source: "doubao", SourceLabel: "豆包直播", Kind: "match", RoomID: roomID, MatchID: matchID, Title: firstString(first, "title") + titleFallback(firstString(match, "league"), home, away), LeagueName: firstString(match, "league"), HomeTeam: home, AwayTeam: away, HomeTeamLogo: normalizedTeamLogo("https://www.doubaozhibo.com", []map[string]interface{}{match}, "homeLogo", "home_logo", "homeTeamLogo", "teamALogo"), AwayTeamLogo: normalizedTeamLogo("https://www.doubaozhibo.com", []map[string]interface{}{match}, "awayLogo", "away_logo", "awayTeamLogo", "teamBLogo"), HomeScore: value(match, "homeScore", "scoreA"), AwayScore: value(match, "awayScore", "scoreB"), Status: normalizeDoubaoStatus(match["status"]), StartTime: firstString(match, "matchTime"), Cover: absoluteURL("https://www.doubaozhibo.com", firstString(first, "cover")), SignalCount: len(rooms)})
		items[len(items)-1].Title = firstString(first, "title")
		if items[len(items)-1].Title == "" {
			items[len(items)-1].Title = strings.TrimSpace(firstString(match, "league") + " " + home + " VS " + away)
		}
	}
	return items
}

func normalizeDoubaoReplays(data map[string]interface{}) []feedItem {
	items := []feedItem{}
	for _, raw := range asSlice(data["items"]) {
		m := asMap(raw)
		schedule := asMap(m["schedule"])
		if m == nil {
			continue
		}
		id := firstString(m, "scheduleId")
		lines := asSlice(m["lines"])
		replayID := ""
		if len(lines) > 0 {
			replayID = firstString(asMap(lines[0]), "routeId")
		}
		if replayID == "" && id != "" {
			replayID = id + "-1"
		}
		home, away := firstString(schedule, "teamA"), firstString(schedule, "teamB")
		items = append(items, feedItem{ID: id, Source: "doubao", SourceLabel: "豆包直播", Kind: "replay", RoomID: replayID, ReplayID: replayID, MatchID: id, Title: firstString(m, "title"), LeagueName: firstString(schedule, "league"), HomeTeam: home, AwayTeam: away, HomeTeamLogo: normalizedTeamLogo("https://www.doubaozhibo.com", []map[string]interface{}{schedule}, "homeLogo", "home_logo", "homeTeamLogo", "teamALogo"), AwayTeamLogo: normalizedTeamLogo("https://www.doubaozhibo.com", []map[string]interface{}{schedule}, "awayLogo", "away_logo", "awayTeamLogo", "teamBLogo"), HomeScore: value(schedule, "scoreA"), AwayScore: value(schedule, "scoreB"), Status: "finished", StartTime: firstString(schedule, "matchTime"), Cover: absoluteURL("https://www.doubaozhibo.com", firstString(m, "cover")), RecordingCount: len(lines), Heat: value(m, "views")})
	}
	return items
}

func (s *Server) unifiedRoom(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v2/room/"), "/")
	if len(parts) == 2 && parts[0] == "raket" {
		s.raketRoom(w, r, parts[1])
		return
	}
	if len(parts) != 2 || (parts[0] != "kafei" && parts[0] != "doubao" && parts[0] != "xixi") {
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
	} else if source == "xixi" {
		requestPath = "/api/v1/matches/" + url.PathEscape(id) + "/page"
	} else {
		if r.URL.Query().Get("kind") == "replay" {
			requestPath = "/api/v1/playbacks/" + url.PathEscape(id)
		} else {
			requestPath = "/api/v1/public/signals/" + url.PathEscape(id)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.roomTimeout)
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
	if source == "xixi" {
		match := asMap(envelope["match"])
		if match == nil {
			http.Error(w, "invalid match response", http.StatusBadGateway)
			return
		}
		status := normalizeXixiStatus(firstString(match, "status"))
		result["status"] = status
		result["title"] = strings.TrimSpace(firstString(match, "league") + " " + firstString(asMap(match["home"]), "name") + " VS " + firstString(asMap(match["away"]), "name"))
		result["league"] = firstString(match, "league")
		result["signals"] = normalizeXixiSignals(asSlice(envelope["signals"]), id, status)
	} else if source == "kafei" {
		result["status"] = normalizeKafeiRoomStatus(data)
		result["signals"] = normalizeKafeiSignals(data)
		result["title"] = firstString(data, "name", "title")
	} else {
		if r.URL.Query().Get("kind") == "replay" {
			playback := asMap(data["playback"])
			if playback != nil {
				data = playback
			}
			result["status"] = "finished"
			result["title"] = firstString(data, "title")
			result["league"] = firstString(asMap(data["schedule"]), "league")
			result["signals"] = normalizeDoubaoReplaySignals(data)
		} else {
			result["status"] = normalizeDoubaoRoomStatus(data)
			result["title"] = firstString(data, "title")
			result["league"] = firstString(asMap(data["schedule"]), "league")
			result["signals"] = normalizeDoubaoSignals(data)
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": result})
}

func (s *Server) resolvePlayback(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v2/play/"), "/")
	if len(parts) == 3 && parts[0] == "raket" && parts[1] == "live" {
		s.raketPlay(w, r, parts[2])
		return
	}
	if len(parts) != 3 || (parts[0] != "kafei" && parts[0] != "doubao" && parts[0] != "xixi") || (parts[1] != "live" && parts[1] != "replay") {
		http.NotFound(w, r)
		return
	}
	source, kind, id := parts[0], parts[1], parts[2]
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "data": map[string]interface{}{"url": "https://test.invalid/live/demo.m3u8", "kind": "hls", "status": "live"}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.playbackTimeout)
	defer cancel()
	if source == "kafei" {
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
		return
	}
	if source == "xixi" {
		page, err := s.xixiMatchPage(ctx, id)
		if err != nil {
			writeUpstreamError(w, source, err)
			return
		}
		match := asMap(page["match"])
		signals := asSlice(page["signals"])
		index := intQuery(r.URL.Query(), "signal", 1) - 1
		if index < 0 || index >= len(signals) {
			index = 0
		}
		if len(signals) == 0 {
			http.Error(w, "no playback signal", http.StatusBadGateway)
			return
		}
		signal := asMap(signals[index])
		signalID := firstString(signal, "id")
		if signalID == "" {
			http.Error(w, "invalid playback signal", http.StatusBadGateway)
			return
		}
		lineKind := kind
		requestPath := "/api/v1/play/lines/" + lineKind + "/" + url.PathEscape(signalID)
		body, _, err := s.fetchSource(ctx, source, requestPath, url.Values{}, false)
		if err != nil {
			writeUpstreamError(w, source, err)
			return
		}
		var line map[string]interface{}
		if err := json.Unmarshal(body, &line); err != nil {
			http.Error(w, "invalid playback response", http.StatusBadGateway)
			return
		}
		status := normalizeXixiStatus(firstString(match, "status"))
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"url": firstString(line, "url"), "kind": "hls", "status": status}})
		return
	}
	requestPath := "/api/v1/public/signals/" + url.PathEscape(id) + "/play"
	if kind == "replay" {
		requestPath = "/api/v1/playbacks/" + url.PathEscape(id)
	}
	body, _, err := s.fetchSource(ctx, source, requestPath, url.Values{}, false)
	if err != nil {
		writeUpstreamError(w, source, err)
		return
	}
	var envelope map[string]interface{}
	if err := json.Unmarshal(body, &envelope); err != nil {
		http.Error(w, "invalid playback response", http.StatusBadGateway)
		return
	}
	data := asMap(envelope["data"])
	if kind == "replay" {
		proxy := firstString(data, "proxyUrl")
		if proxy == "" {
			http.Error(w, "playback unavailable", http.StatusBadGateway)
			return
		}
		proxy = absoluteURL(s.cfg.DoubaoUpstream, proxy)
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"url": proxy, "kind": "hls", "status": "finished"}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"url": firstString(data, "url"), "kind": firstString(data, "kind"), "status": "live"}})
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

func (s *Server) xixiMatchPage(ctx context.Context, id string) (map[string]interface{}, error) {
	body, _, err := s.fetchSource(ctx, "xixi", "/api/v1/matches/"+url.PathEscape(id)+"/page", url.Values{}, false)
	if err != nil {
		return nil, err
	}
	var page map[string]interface{}
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, err
	}
	if asMap(page["match"]) == nil {
		return nil, errors.New("invalid xixi match response")
	}
	return page, nil
}

func normalizeXixiSignals(values []interface{}, matchID, status string) []interface{} {
	result := make([]interface{}, 0, len(values))
	kind := "live"
	if status == "finished" {
		kind = "replay"
	}
	for index, raw := range values {
		line := asMap(raw)
		if line == nil || firstString(line, "id") == "" {
			continue
		}
		resolve := "/api/v2/play/xixi/" + kind + "/" + url.PathEscape(matchID) + "?signal=" + strconv.Itoa(index+1)
		result = append(result, map[string]interface{}{"name": firstString(line, "name", "title", "type"), "resolve": resolve})
	}
	return result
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

func normalizeDoubaoSignals(data map[string]interface{}) []interface{} {
	result := []interface{}{}
	for _, raw := range asSlice(data["signals"]) {
		m := asMap(raw)
		if m == nil {
			continue
		}
		id := firstString(m, "playId", "url")
		if id == "" {
			continue
		}
		result = append(result, map[string]interface{}{"name": firstString(m, "name", "title"), "resolve": "/api/v2/play/doubao/live/" + url.PathEscape(id)})
	}
	if len(result) == 0 {
		if id := firstString(data, "playId"); id != "" {
			result = append(result, map[string]interface{}{"name": firstString(data, "name", "title"), "resolve": "/api/v2/play/doubao/live/" + url.PathEscape(id)})
		}
	}
	return result
}

func normalizeDoubaoReplaySignals(data map[string]interface{}) []interface{} {
	result := []interface{}{}
	for _, raw := range asSlice(data["lines"]) {
		line := asMap(raw)
		if line == nil {
			continue
		}
		routeID := firstString(line, "routeId")
		if routeID == "" {
			continue
		}
		result = append(result, map[string]interface{}{"name": firstString(line, "title", "name"), "resolve": "/api/v2/play/doubao/replay/" + url.PathEscape(routeID)})
	}
	if len(result) == 0 {
		if proxy := firstString(data, "proxyUrl"); proxy != "" {
			result = append(result, map[string]interface{}{"name": "回放", "url": absoluteURL("https://www.doubaozhibo.com", proxy)})
		}
	}
	return result
}

func fixtureFeedItems(source, view, category string) []feedItem {
	if source == "xixi" {
		items := []feedItem{
			{ID: "xixi-live-1", Source: "xixi", SourceLabel: "西西直播", Kind: "live", RoomID: "xixi-live-1", MatchID: "xixi-live-1", Title: "英超 阿森纳 VS 曼城", LeagueName: "英超", Sport: "足球", HomeTeam: "阿森纳", AwayTeam: "曼城", HomeScore: 1, AwayScore: 0, Status: "live", StartTime: "2026-11-29T10:30:00Z", SignalCount: 2},
			{ID: "xixi-match-2", Source: "xixi", SourceLabel: "西西直播", Kind: "match", RoomID: "xixi-match-2", MatchID: "xixi-match-2", Title: "NBA 湖人 VS 勇士", LeagueName: "NBA", Sport: "篮球", HomeTeam: "湖人", AwayTeam: "勇士", Status: "upcoming", StartTime: "2026-11-29T19:30:00Z"},
			{ID: "xixi-replay-3", Source: "xixi", SourceLabel: "西西直播", Kind: "replay", RoomID: "xixi-replay-3", MatchID: "xixi-replay-3", ReplayID: "xixi-replay-3", Title: "西甲 巴萨 VS 皇马", LeagueName: "西甲", Sport: "足球", HomeTeam: "巴萨", AwayTeam: "皇马", HomeScore: 2, AwayScore: 1, Status: "finished", StartTime: "2026-11-28T20:00:00Z", RecordingCount: 1},
		}
		filtered := make([]feedItem, 0, len(items))
		for _, item := range items {
			if !xixiCategoryMatches(category, item.Sport, category == "hot" && item.ID == "xixi-live-1") {
				continue
			}
			if view == "home" || view == "live" {
				if item.Status != "live" {
					continue
				}
			} else if view == "replay" {
				if item.ReplayID == "" {
					continue
				}
			}
			filtered = append(filtered, item)
		}
		return filtered
	}
	if source == "kafei" {
		rows := fixtureLive(category)
		return normalizeKafeiItems(view, mapsToInterfaces(rows))
	}
	if view == "replay" {
		return []feedItem{{ID: "doubao-87", Source: "doubao", SourceLabel: "豆包直播", Kind: "replay", RoomID: "87-1", ReplayID: "87-1", MatchID: "87", Title: "NBA 雷霆 VS 掘金", LeagueName: "NBA", HomeTeam: "雷霆", AwayTeam: "掘金", Status: "finished", StartTime: "2026-10-23 09:30", RecordingCount: 3}}
	}
	item := feedItem{ID: "doubao-90", Source: "doubao", SourceLabel: "豆包直播", Kind: "live", RoomID: "90-1-2", PlayID: "90-1-2", MatchID: "90", Title: "CBA 辽宁 VS 四川", LeagueName: "CBA", HomeTeam: "辽宁", AwayTeam: "四川", HomeScore: 62, AwayScore: 61, Status: "live", StartTime: "2026-10-23 19:35", SignalCount: 2}
	if category == "all" || category == "hot" || category == "2" {
		return []feedItem{item}
	}
	return []feedItem{}
}

func fixtureXixiStandings(league string) map[string]interface{} {
	tab := map[string]interface{}{"leagueSlug": "premier-league", "league": "英超", "sport": "足球", "season": "2026-2027"}
	nbaTab := map[string]interface{}{"leagueSlug": "nba", "league": "NBA", "sport": "篮球", "season": "2026-2027"}
	tabs := []interface{}{tab, nbaTab}
	if league == "nba" {
		return map[string]interface{}{"tabs": tabs, "standing": map[string]interface{}{"leagueSlug": "nba", "league": "NBA", "sport": "篮球", "season": "2026-2027", "rows": []interface{}{
			map[string]interface{}{"group": "东部", "rank": 1, "team": "76人", "wins": 16, "losses": 5, "winPercent": 0.762, "gamesBehind": nil, "streak": "1连负"},
			map[string]interface{}{"group": "东部", "rank": 2, "team": "尼克斯", "wins": 15, "losses": 5, "winPercent": 0.75, "gamesBehind": 0.5, "streak": "2连胜"},
			map[string]interface{}{"group": "西部", "rank": 1, "team": "马刺", "wins": 16, "losses": 4, "winPercent": 0.8, "gamesBehind": nil, "streak": "1连胜"},
			map[string]interface{}{"group": "西部", "rank": 2, "team": "掘金", "wins": 15, "losses": 5, "winPercent": 0.75, "gamesBehind": 1, "streak": "1连负"},
		}}}
	}
	return map[string]interface{}{"tabs": tabs, "standing": map[string]interface{}{"leagueSlug": "premier-league", "league": "英超", "sport": "足球", "season": "2026-2027", "rows": []interface{}{
		map[string]interface{}{"rank": 1, "team": "阿森纳", "played": 11, "wins": 9, "draws": 1, "losses": 1, "goalsFor": 17, "goalsAgainst": 7, "points": 28},
		map[string]interface{}{"rank": 2, "team": "布莱顿", "played": 11, "wins": 7, "draws": 1, "losses": 3, "goalsFor": 26, "goalsAgainst": 9, "points": 22},
	}}}
}

func fixtureRoom(source, id, kind string) map[string]interface{} {
	if source == "xixi" {
		playKind := "live"
		status := "live"
		if kind == "replay" {
			playKind = "replay"
			status = "finished"
		}
		return map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"source": source, "status": status, "title": "西甲 巴萨 VS 皇马", "league": "西甲", "signals": []interface{}{map[string]interface{}{"name": "高清直播1", "resolve": "/api/v2/play/xixi/" + playKind + "/" + url.PathEscape(id) + "?signal=1"}, map[string]interface{}{"name": "原声直播1", "resolve": "/api/v2/play/xixi/" + playKind + "/" + url.PathEscape(id) + "?signal=2"}}}}
	}
	if source == "doubao" && kind == "replay" {
		return map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"source": source, "status": "finished", "signals": []interface{}{map[string]interface{}{"name": "中文高清回放", "resolve": "/api/v2/play/doubao/replay/87-1"}}}}
	}
	if source == "doubao" {
		return map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"source": source, "status": "live", "title": "CBA 辽宁 VS 四川", "signals": []interface{}{map[string]interface{}{"name": "高清直播1", "resolve": "/api/v2/play/doubao/live/90-1-2"}, map[string]interface{}{"name": "高清直播2", "resolve": "/api/v2/play/doubao/live/90-2-1"}}}}
	}
	return map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"source": source, "status": "live", "signals": []interface{}{map[string]interface{}{"name": "普通解说", "url": "https://test.invalid/live/demo.m3u8"}, map[string]interface{}{"name": "原声", "url": "https://test.invalid/live/demo-original.m3u8"}}}}
}

func kafeiCategory(category string) string {
	if category == "all" {
		return "all"
	}
	return category
}
func doubaoCategory(category string) string {
	switch category {
	case "1":
		return "football"
	case "2":
		return "basketball"
	case "hot":
		return "important"
	default:
		return "all"
	}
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
func normalizeDoubaoStatus(value interface{}) string {
	switch asInt(value) {
	case 1:
		return "live"
	case 2:
		return "finished"
	case 3:
		return "deferred"
	case 4:
		return "cancelled"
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
func normalizeDoubaoRoomStatus(data map[string]interface{}) string {
	if asBool(data["live"]) && asBool(data["playable"]) {
		return "live"
	}
	schedule := asMap(data["schedule"])
	if asInt(schedule["status"]) == 2 || strings.Contains(firstString(data, "state"), "结束") {
		return "finished"
	}
	return "upcoming"
}
func titleFallback(league, home, away string) string {
	if home == "" && away == "" {
		return league
	}
	return " " + league + " " + home + " VS " + away
}
func playIDFromURL(value string) string {
	value = strings.Trim(value, "/")
	if value == "" {
		return ""
	}
	base := path.Base(value)
	if strings.HasPrefix(base, "play") {
		return ""
	}
	return base
}
func teamFromTitle(title string, home bool) string {
	parts := strings.Split(title, " vs ")
	if len(parts) < 2 {
		parts = strings.Split(title, " VS ")
	}
	if len(parts) < 2 {
		return ""
	}
	value := strings.TrimSpace(parts[0])
	if strings.Contains(value, " ") {
		value = strings.TrimSpace(strings.SplitN(value, " ", 2)[1])
	}
	if !home {
		return strings.TrimSpace(parts[1])
	}
	return value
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
