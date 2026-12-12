package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type raketCategory struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Sport string `json:"-"`
}

var raketSports = []raketCategory{
	{"all", "全部", "0"}, {"1", "足球", "1"}, {"2", "篮球", "2"}, {"6", "板球", "6"},
	{"so-motogp", "摩托车赛", "so-motogp"}, {"so-f1", "F1赛车", "so-f1"},
	{"3", "网球", "so-tennis"}, {"19", "斯诺克", "so-snooker"},
	{"so-ufc", "综合格斗", "so-ufc"}, {"so-boxing", "拳击", "so-boxing"},
	{"so-golf", "高尔夫", "so-golf"}, {"so-volleyball", "排球", "so-volleyball"},
	{"so-handball", "手球", "so-handball"}, {"so-badminton", "羽毛球", "so-badminton"},
	{"so-hockey", "冰球", "so-hockey"}, {"so-baseball", "棒球", "so-baseball"},
	{"so-nfl", "美式橄榄球", "so-nfl"}, {"so-rugby", "英式橄榄球", "so-rugby"},
	{"so-motorsport", "赛车", "so-motorsport"}, {"so-darts", "飞镖", "so-darts"},
	{"so-cycling", "自行车", "so-cycling"}, {"so-wrestling", "摔跤", "so-wrestling"},
	{"so-other", "其他体育", "so-other"},
}

func raketSport(category string) (string, bool) {
	for _, c := range raketSports {
		if c.ID == category {
			return c.Sport, true
		}
	}
	return "", false
}

func (s *Server) raketData(ctx context.Context, query url.Values, cache bool) (map[string]interface{}, bool, error) {
	if s.fixture {
		return fixtureRaketData(query), false, nil
	}
	body, stale, err := s.fetchSource(ctx, "raket", "/api/sports-stream", query, cache)
	if err != nil {
		return nil, false, err
	}
	var data map[string]interface{}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&data); err != nil {
		return nil, false, err
	}
	if data == nil || data["error"] != nil {
		return nil, false, errors.New("Raket TV 接口暂不可用")
	}
	return data, stale, nil
}

func (s *Server) raketCategories(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("source") != "raket" {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := upstreamIdleContext(r.Context(), s.feedTimeout, maxUpstreamRequestTime)
	defer cancel()
	data, _, err := s.raketData(ctx, url.Values{"action": {"sportsonline-tabs"}}, true)
	// The base categories remain usable if supplemental category discovery fails.
	available := map[string]bool{"0": true, "1": true, "2": true, "6": true, "so-motogp": true, "so-f1": true}
	for _, raw := range asSlice(data["tabs"]) {
		available[firstString(asMap(raw), "id")] = true
	}
	categories := []raketCategory{}
	for _, c := range raketSports {
		if available[c.Sport] {
			categories = append(categories, c)
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "data": map[string]interface{}{"categories": categories, "partial": err != nil}})
}

// Raket accepts a date timestamp, without a pagination cursor. Canonicalize the
// selected local day so scrolling and rapid navigation reuse one metadata flight.
func raketDay(r *http.Request) int64 {
	if value, err := strconv.ParseInt(r.URL.Query().Get("date"), 10, 64); err == nil && value > 0 && value < 4102444800000 {
		return value
	}
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.UTC).UnixMilli()
}

func (s *Server) raketFeed(r *http.Request, view, category string, page, size int) feedResult {
	result := feedResult{Source: "raket", Items: []feedItem{}, Total: intPtr(0), State: sourceState{Status: "ok"}}
	sport, supported := raketSport(category)
	if !supported || view == "replay" {
		return result
	}
	day := raketDay(r)
	ctx, cancel := upstreamIdleContext(r.Context(), s.feedTimeout, maxUpstreamRequestTime)
	defer cancel()
	data, stale, err := s.raketData(ctx, url.Values{"action": {"live"}, "sportType": {sport}, "date": {strconv.FormatInt(day, 10)}}, true)
	if err != nil {
		code, message := upstreamFailure("raket", err)
		result.State = sourceState{Status: "error", Code: code, Message: message}
		return result
	}
	rows := asSlice(data["matches"])
	if rows == nil {
		result.State = sourceState{Status: "error", Code: 502, Message: "Raket TV 响应格式无效"}
		return result
	}
	items := []feedItem{}
	seen := map[string]bool{}
	for _, raw := range rows {
		m := asMap(raw)
		id := firstString(m, "id")
		status := normalizeKafeiStatus(firstString(m, "status"))
		if id == "" || seen[id] || (view == "home" || view == "live") && status != "live" || view == "schedule" && status != "live" && status != "upcoming" {
			continue
		}
		seen[id] = true
		item := feedItem{ID: id, Source: "raket", SourceLabel: "Raket TV", RoomID: id, MatchID: id, Kind: "live", Title: firstString(m, "title"), LeagueName: firstString(m, "league", "category"), HomeTeam: firstString(m, "homeName"), AwayTeam: firstString(m, "awayName"), HomeTeamLogo: firstString(m, "homeBadge"), AwayTeamLogo: firstString(m, "awayBadge"), Status: status, SportType: firstString(m, "sportType"), MatchDate: day, Event: asBool(m["event"])}
		if status == "upcoming" {
			item.Kind = "match"
		}
		for _, c := range raketSports {
			if c.Sport == item.SportType {
				item.Sport = c.Label
				break
			}
		}
		if item.Sport == "全部" {
			item.Sport = "体育"
		}
		if stamp, err := strconv.ParseInt(asString(m["date"]), 10, 64); err == nil && stamp > 0 {
			item.StartTime = time.UnixMilli(stamp).UTC().Format(time.RFC3339)
		}
		if status != "upcoming" {
			scores := asSlice(asMap(m["stats"])["score"])
			if len(scores) == 2 {
				item.HomeScore = scores[0]
				item.AwayScore = scores[1]
			}
		}
		item.SignalCount = len(raketListedSignals(m))
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if (items[i].Status == "live") != (items[j].Status == "live") {
			return items[i].Status == "live"
		}
		return items[i].StartTime < items[j].StartTime
	})
	total := len(items)
	start := (page - 1) * size
	if start < total {
		end := start + size
		if end > total {
			end = total
		}
		result.Items = items[start:end]
	}
	result.Total = intPtr(total)
	result.HasMore = start+len(result.Items) < total
	result.State = sourceState{Status: "ok", Count: len(result.Items), Stale: stale}
	if stale {
		result.State.Status = "stale"
		result.State.Message = "Raket TV：显示最近数据"
	}
	return result
}

func raketListedSignals(match map[string]interface{}) []interface{} {
	result := []interface{}{}
	seen := map[string]bool{}
	for _, raw := range asSlice(match["sources"]) {
		signal := asMap(raw)
		id := firstString(signal, "id")
		media := firstString(signal, "url")
		if id == "" || seen[id] || media == "" && firstString(signal, "source") != "socolive" || media != "" && !raketHLS(media) {
			continue
		}
		seen[id] = true
		result = append(result, signal)
	}
	return result
}

func raketHLS(media string) bool {
	u, err := url.Parse(media)
	return err == nil && u.Scheme == "https" && u.Host == "stream.rakettv.win" && u.User == nil && (strings.HasSuffix(strings.ToLower(u.Path), ".m3u8") || u.Query().Get("format") == ".m3u8")
}

func (s *Server) raketMatch(ctx context.Context, r *http.Request, id string) (map[string]interface{}, error) {
	sport := r.URL.Query().Get("sport")
	if sport == "" {
		sport = "0"
	}
	data, _, err := s.raketData(ctx, url.Values{"action": {"detail"}, "matchId": {id}, "sportType": {sport}, "date": {strconv.FormatInt(raketDay(r), 10)}}, false)
	if err != nil {
		return nil, err
	}
	match := asMap(data["match"])
	if firstString(match, "id") != id {
		return nil, errors.New("Raket TV 赛事暂不可用")
	}
	return match, nil
}

func (s *Server) raketSignals(ctx context.Context, match map[string]interface{}) []interface{} {
	signals := raketListedSignals(match)
	// Supplementary RBTV HLS can stay available when a listed commentary fails.
	// Resolve it on opening the match, never while listing cards.
	if normalizeKafeiStatus(firstString(match, "status")) != "live" {
		return signals
	}
	if len(signals) > 0 {
		// Optional fallback discovery must not hold an existing commentary list
		// behind its own full timeout.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
	}
	var wait sync.WaitGroup
	var mu sync.Mutex
	actions := []string{"rbtv"}
	if len(signals) == 0 {
		actions = append(actions, "sportsonline")
	}
	for _, action := range actions {
		wait.Add(1)
		go func(action string) {
			defer wait.Done()
			query := url.Values{"action": {action}, "matchId": {firstString(match, "id")}, "home": {firstString(match, "homeName")}, "away": {firstString(match, "awayName")}, "date": {asString(match["date"])}}
			data, _, err := s.raketData(ctx, query, false)
			if err != nil {
				return
			}
			mu.Lock()
			for _, raw := range asSlice(data["streams"]) {
				if raketHLS(firstString(asMap(raw), "url")) {
					signals = append(signals, raw)
				}
			}
			mu.Unlock()
		}(action)
	}
	wait.Wait()
	sort.SliceStable(signals, func(i, j int) bool {
		a, b := firstString(asMap(signals[i]), "id"), firstString(asMap(signals[j]), "id")
		if strings.HasPrefix(a, "rbtv-") != strings.HasPrefix(b, "rbtv-") {
			return strings.HasPrefix(a, "rbtv-")
		}
		return false
	})
	return signals
}

func (s *Server) raketRoom(w http.ResponseWriter, r *http.Request, id string) {
	ctx, cancel := upstreamIdleContext(r.Context(), s.roomTimeout, maxUpstreamRequestTime)
	defer cancel()
	match, err := s.raketMatch(ctx, r, id)
	if err != nil {
		writeUpstreamError(w, "raket", err)
		return
	}
	signals := []interface{}{}
	if normalizeKafeiStatus(firstString(match, "status")) != "finished" {
		for _, raw := range s.raketSignals(ctx, match) {
			signal := asMap(raw)
			query := url.Values{"signalId": {firstString(signal, "id")}, "sport": {firstString(match, "sportType")}, "date": {strconv.FormatInt(raketDay(r), 10)}}
			signals = append(signals, map[string]interface{}{"name": firstString(signal, "label", "id"), "resolve": "/api/v2/play/raket/live/" + url.PathEscape(id) + "?" + query.Encode()})
		}
	}
	writeJSON(w, 200, map[string]interface{}{"success": true, "data": map[string]interface{}{"title": firstString(match, "title"), "league": firstString(match, "league", "category"), "status": normalizeKafeiStatus(firstString(match, "status")), "signals": signals}})
}

func (s *Server) raketPlay(w http.ResponseWriter, r *http.Request, id string) {
	ctx, cancel := upstreamIdleContext(r.Context(), s.playbackTimeout, maxUpstreamRequestTime)
	defer cancel()
	match, err := s.raketMatch(ctx, r, id)
	if err != nil {
		writeUpstreamError(w, "raket", err)
		return
	}
	status := normalizeKafeiStatus(firstString(match, "status"))
	if status == "finished" {
		writeJSON(w, 200, map[string]interface{}{"success": true, "data": map[string]interface{}{"status": "finished"}})
		return
	}
	for _, raw := range s.raketSignals(ctx, match) {
		signal := asMap(raw)
		if firstString(signal, "id") != r.URL.Query().Get("signalId") {
			continue
		}
		// Supplementary endpoints already return resolved HLS URLs, whereas
		// Socolive/Cola/primary list entries use the stream resolver action.
		listed := false
		for _, entry := range raketListedSignals(match) {
			if firstString(asMap(entry), "id") == firstString(signal, "id") {
				listed = true
				break
			}
		}
		if !listed && raketHLS(firstString(signal, "url")) {
			writeJSON(w, 200, map[string]interface{}{"success": true, "data": map[string]interface{}{"url": firstString(signal, "url"), "kind": "hls", "status": status}})
			return
		}
		query := url.Values{"action": {"stream"}, "matchId": {id}, "sportType": {firstString(match, "sportType")}, "streamId": {firstString(signal, "id")}, "streamUrl": {firstString(signal, "url")}, "fresh": {"true"}}
		data, _, err := s.raketData(ctx, query, false)
		if err != nil {
			writeUpstreamError(w, "raket", err)
			return
		}
		media := firstString(data, "proxiedUrl")
		if media == "" {
			media = firstString(signal, "url")
		}
		if !raketHLS(media) {
			http.Error(w, "当前没有可用 HLS 线路", 502)
			return
		}
		writeJSON(w, 200, map[string]interface{}{"success": true, "data": map[string]interface{}{"url": media, "kind": "hls", "status": status}})
		return
	}
	http.Error(w, "该直播线路已不可用，请重新选择", 502)
}

func fixtureRaketData(query url.Values) map[string]interface{} {
	if query.Get("action") == "sportsonline-tabs" {
		tabs := []interface{}{}
		for _, c := range raketSports[6:] {
			tabs = append(tabs, map[string]interface{}{"id": c.Sport})
		}
		return map[string]interface{}{"tabs": tabs}
	}
	if query.Get("action") == "stream" {
		return map[string]interface{}{"proxiedUrl": "https://stream.rakettv.win/api/sp/fixture.m3u8"}
	}
	rows := []interface{}{}
	for i := 0; i < 30; i++ {
		sport := query.Get("sportType")
		if sport == "" || sport == "0" {
			sport = "1"
		}
		status := "live"
		if i >= 24 {
			status = "upcoming"
		}
		rows = append(rows, map[string]interface{}{"id": "raket-fixture-" + strconv.Itoa(i), "homeName": "主队 " + strconv.Itoa(i+1), "awayName": "客队", "title": "体育赛事 " + strconv.Itoa(i+1), "date": time.Now().UnixMilli(), "sportType": sport, "category": "Raket 体育联赛", "status": status, "sources": []interface{}{map[string]interface{}{"id": "soco-fixture", "source": "socolive", "label": "高清直播", "url": ""}}})
	}
	if query.Get("action") == "detail" {
		m := asMap(rows[0])
		m["id"] = query.Get("matchId")
		return map[string]interface{}{"match": m}
	}
	return map[string]interface{}{"matches": rows}
}
