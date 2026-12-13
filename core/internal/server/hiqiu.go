package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type hiqiuCategory struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type hiqiuLeague struct {
	Name    string   `json:"name"`
	Sport   string   `json:"sport"`
	Aliases []string `json:"aliases"`
}

func (s *Server) hiqiuCategories(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := upstreamIdleContext(r.Context(), s.feedTimeout, maxUpstreamRequestTime)
	defer cancel()
	categories := []hiqiuCategory{
		{ID: "all", Label: "全部"},
		{ID: "hot", Label: "热门"},
		{ID: "football", Label: "足球"},
		{ID: "basketball", Label: "篮球"},
	}
	partial := false
	if !s.fixture {
		body, _, err := s.fetchSource(ctx, "hiqiu", "/api/config", url.Values{}, true)
		if err != nil {
			partial = true
		} else {
			var config struct {
				Leagues []hiqiuLeague `json:"leagues"`
			}
			if json.Unmarshal(body, &config) != nil {
				partial = true
			} else {
				seen := make(map[string]bool, len(categories)+len(config.Leagues))
				for _, category := range categories {
					seen[category.ID] = true
				}
				for _, league := range config.Leagues {
					name := strings.TrimSpace(league.Name)
					if name == "" {
						continue
					}
					id := "league:" + name
					if seen[id] {
						continue
					}
					seen[id] = true
					categories = append(categories, hiqiuCategory{ID: id, Label: name})
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"data":    map[string]interface{}{"categories": categories, "partial": partial},
	})
}

func (s *Server) hiqiuFeed(r *http.Request, view, category string, page, size int) feedResult {
	result := feedResult{Source: "hiqiu", Items: []feedItem{}, Total: intPtr(0), State: sourceState{Status: "ok"}}
	if view != "home" && view != "live" && view != "schedule" && view != "replay" {
		return result
	}
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 12
	}
	if size > 30 {
		size = 30
	}
	if s.fixture {
		items := fixtureFeedItems("hiqiu", view, category)
		return pageHiqiuItems(result, items, page, size)
	}

	tab := "fixtures"
	if view == "replay" {
		tab = "results"
	}
	query := url.Values{"tab": {tab}, "view": {"list"}}
	ctx, cancel := upstreamIdleContext(r.Context(), s.feedTimeout, maxUpstreamRequestTime)
	defer cancel()
	body, stale, err := s.fetchSource(ctx, "hiqiu", "/api/matches", query, true)
	if err != nil {
		code, message := upstreamFailure("hiqiu", err)
		result.State = sourceState{Status: "error", Code: code, Message: message}
		return result
	}
	var rows []interface{}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&rows); err != nil || rows == nil {
		result.State = sourceState{Status: "error", Code: http.StatusBadGateway, Message: "嗨球直播：赛事列表格式无效"}
		return result
	}
	items := make([]feedItem, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for _, raw := range rows {
		match := asMap(raw)
		if match == nil {
			continue
		}
		item, ok := normalizeHiqiuMatch(match, view)
		if !ok || item.ID == "" || seen[item.ID] || !hiqiuCategoryMatches(category, match, item.LeagueName) {
			continue
		}
		seen[item.ID] = true
		items = append(items, item)
	}
	result = pageHiqiuItems(result, items, page, size)
	result.State.Stale = stale
	if stale {
		result.State.Status = "stale"
		result.State.Message = "嗨球直播：显示最近可用数据"
	}
	return result
}

func pageHiqiuItems(result feedResult, items []feedItem, page, size int) feedResult {
	total := len(items)
	start := (page - 1) * size
	end := start + size
	if start >= total {
		result.Items = []feedItem{}
	} else {
		if end > total {
			end = total
		}
		result.Items = items[start:end]
	}
	result.Total = intPtr(total)
	result.HasMore = end < total
	result.State.Count = len(result.Items)
	return result
}

func normalizeHiqiuMatch(match map[string]interface{}, view string) (feedItem, bool) {
	id := firstString(match, "id")
	status := normalizeHiqiuStatus(firstString(match, "status"))
	hasReplay := asBool(match["hasReplay"])
	if (view == "home" || view == "live") && status != "live" {
		return feedItem{}, false
	}
	if view == "schedule" && status != "live" && status != "upcoming" {
		return feedItem{}, false
	}
	if view == "replay" && !hasReplay {
		return feedItem{}, false
	}
	home, away := asMap(match["home"]), asMap(match["away"])
	homeName, awayName := firstString(home, "name"), firstString(away, "name")
	league := firstString(match, "league")
	kind := "live"
	if view == "schedule" {
		kind = "match"
	} else if view == "replay" {
		kind = "replay"
	}
	startTime := ""
	timestamp := asInt64(match["ts"])
	if timestamp > 0 {
		startTime = time.UnixMilli(timestamp).UTC().Format(time.RFC3339)
	} else if start := firstString(match, "start"); start != "" {
		if parsed, err := time.ParseInLocation("2006-01-02 15:04", start, time.FixedZone("CST", 8*60*60)); err == nil {
			startTime = parsed.Format(time.RFC3339)
		}
	}
	title := strings.TrimSpace(league + " " + homeName + " VS " + awayName)
	recordingCount := 0
	if hasReplay {
		recordingCount = 1
	}
	heat := value(match, "heat")
	if _, isBool := heat.(bool); isBool {
		heat = nil
	}
	return feedItem{
		ID: id, Source: "hiqiu", SourceLabel: "嗨球直播", Kind: kind,
		RoomID: id, MatchID: id, ReplayID: replayIdForView(id, view), Title: title,
		LeagueName: league, Sport: hiqiuSportLabel(firstString(match, "sport")),
		HomeTeam: homeName, AwayTeam: awayName,
		HomeTeamLogo: absoluteURL("https://hiqiu.app", firstString(home, "logo")),
		AwayTeamLogo: absoluteURL("https://hiqiu.app", firstString(away, "logo")),
		HomeScore:    value(match, "hs"), AwayScore: value(match, "as"),
		Status: status, StartTime: startTime, Heat: heat,
		SignalCount: len(asSlice(match["signals"])), RecordingCount: recordingCount,
		MatchDate: timestamp, Event: false,
	}, true
}

func replayIdForView(id, view string) string {
	if view == "replay" {
		return id
	}
	return ""
}

func hiqiuCategoryMatches(category string, match map[string]interface{}, league string) bool {
	switch category {
	case "", "all":
		return true
	case "hot":
		return asBool(match["hot"])
	case "football":
		return strings.EqualFold(firstString(match, "sport"), "football")
	case "basketball":
		return strings.EqualFold(firstString(match, "sport"), "basketball")
	default:
		return strings.HasPrefix(category, "league:") && strings.TrimPrefix(category, "league:") == league
	}
}

func hiqiuSportLabel(sport string) string {
	switch strings.ToLower(sport) {
	case "football":
		return "足球"
	case "basketball":
		return "篮球"
	default:
		return sport
	}
}

func normalizeHiqiuStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "live", "playing", "in_progress":
		return "live"
	case "end", "ended", "finished", "complete", "completed":
		return "finished"
	case "postponed", "deferred":
		return "deferred"
	case "cancelled", "canceled":
		return "cancelled"
	default:
		return "upcoming"
	}
}

func asInt64(value interface{}) int64 {
	switch value := value.(type) {
	case int:
		return int64(value)
	case int64:
		return value
	case float64:
		return int64(value)
	case json.Number:
		n, _ := value.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(value, 10, 64)
		return n
	default:
		return 0
	}
}

func (s *Server) hiqiuMatch(ctx context.Context, id string) (map[string]interface{}, error) {
	if id == "" || len(id) > 32 {
		return nil, errors.New("嗨球比赛编号无效")
	}
	for _, ch := range id {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && ch != '-' && ch != '_' {
			return nil, errors.New("嗨球比赛编号无效")
		}
	}
	body, _, err := s.fetchSource(ctx, "hiqiu", "/api/matches/"+url.PathEscape(id), url.Values{}, false)
	if err != nil {
		return nil, err
	}
	var match map[string]interface{}
	if err := json.Unmarshal(body, &match); err != nil || match == nil || firstString(match, "id") != id {
		return nil, errors.New("嗨球比赛详情无效")
	}
	return match, nil
}

func (s *Server) hiqiuReplaySignals(ctx context.Context, id string) ([]interface{}, error) {
	body, _, err := s.fetchSource(ctx, "hiqiu", "/api/matches/"+url.PathEscape(id)+"/replays", url.Values{}, false)
	if err != nil {
		return nil, err
	}
	var signals []interface{}
	if err := json.Unmarshal(body, &signals); err != nil || signals == nil {
		return nil, errors.New("嗨球回放线路格式无效")
	}
	return signals, nil
}

func hiqiuSignalResolve(kind, id string, index int) string {
	return "/api/v2/play/hiqiu/" + kind + "/" + url.PathEscape(id) + "?signal=" + strconv.Itoa(index+1)
}

func normalizeHiqiuSignals(values []interface{}, kind, id string) []interface{} {
	signals := make([]interface{}, 0, len(values))
	for index, raw := range values {
		line := asMap(raw)
		if line == nil || !validHiqiuMediaURL(firstString(line, "src", "url")) {
			continue
		}
		signals = append(signals, map[string]interface{}{
			"name":    firstString(line, "name", "label", "title"),
			"resolve": hiqiuSignalResolve(kind, id, index),
		})
	}
	return signals
}

func validHiqiuMediaURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil &&
		(strings.HasSuffix(strings.ToLower(parsed.Path), ".m3u8") || parsed.Query().Get("format") == ".m3u8")
}

func (s *Server) hiqiuRoom(w http.ResponseWriter, r *http.Request, id string) {
	ctx, cancel := upstreamIdleContext(r.Context(), s.roomTimeout, maxUpstreamRequestTime)
	defer cancel()
	match, err := s.hiqiuMatch(ctx, id)
	if err != nil {
		writeUpstreamError(w, "hiqiu", err)
		return
	}
	status := normalizeHiqiuStatus(firstString(match, "status"))
	kind := "live"
	lines := asSlice(match["signals"])
	if r.URL.Query().Get("kind") == "replay" {
		kind = "replay"
		lines, err = s.hiqiuReplaySignals(ctx, id)
		if err != nil {
			writeUpstreamError(w, "hiqiu", err)
			return
		}
		status = "finished"
	}
	home, away := asMap(match["home"]), asMap(match["away"])
	title := strings.TrimSpace(firstString(match, "league") + " " + firstString(home, "name") + " VS " + firstString(away, "name"))
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true, "code": 0,
		"data": map[string]interface{}{
			"source": "hiqiu", "status": status, "title": title, "league": firstString(match, "league"),
			"signals": normalizeHiqiuSignals(lines, kind, id),
		},
	})
}

func (s *Server) hiqiuPlay(w http.ResponseWriter, r *http.Request, kind, id string) {
	if s.fixture {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"url": "https://test.invalid/live/demo.m3u8", "kind": "hls", "status": "live"}})
		return
	}
	ctx, cancel := upstreamIdleContext(r.Context(), s.playbackTimeout, maxUpstreamRequestTime)
	defer cancel()
	match, err := s.hiqiuMatch(ctx, id)
	if err != nil {
		writeUpstreamError(w, "hiqiu", err)
		return
	}
	status := normalizeHiqiuStatus(firstString(match, "status"))
	if kind == "live" && status == "finished" {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "data": map[string]interface{}{"status": "finished"}})
		return
	}
	lines := asSlice(match["signals"])
	if kind == "replay" {
		lines, err = s.hiqiuReplaySignals(ctx, id)
		if err != nil {
			writeUpstreamError(w, "hiqiu", err)
			return
		}
		status = "finished"
	}
	index := intQuery(r.URL.Query(), "signal", 1) - 1
	if index < 0 || index >= len(lines) {
		http.Error(w, "该嗨球线路已不可用，请重新选择", http.StatusBadGateway)
		return
	}
	line := asMap(lines[index])
	media := firstString(line, "src", "url")
	if !validHiqiuMediaURL(media) {
		http.Error(w, "嗨球线路地址无效", http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "code": 0, "data": map[string]interface{}{"url": media, "kind": "hls", "status": status}})
}
