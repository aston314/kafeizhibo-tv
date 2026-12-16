package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// IDs and fallback seasons verified against the official competition directory
// and Chinese feeds on 2026-12-16. Seasons are refreshed from the official page.
type footballCompetition struct {
	Slug, Name, ID, PageSlug, SeedSeason string
}

var footballCompetitions = []footballCompetition{
	{"premier-league", "英超", "9", "premier-league", "43541"},
	{"laliga", "西甲", "10", "laliga", "43574"},
	{"bundesliga", "德甲", "1", "bundesliga", "43581"},
	{"serie-a", "意甲", "13", "serie-a", "43504"},
	{"ligue-1", "法甲", "23", "ligue-1", "43516"},
	{"champions-league", "欧冠", "5", "uefa-champions-league", "43530"},
	{"europa-league", "欧联", "7", "uefa-europa-league", "43531"},
	{"liga-portugal", "葡超", "35", "liga-portugal", "43587"},
	{"eredivisie", "荷甲", "36", "eredivisie", "43511"},
	{"efl-championship", "英冠", "27", "efl-championship", "43559"},
	{"2-bundesliga", "德乙", "2", "2-bundesliga", "43583"},
	{"scottish-premiership", "苏超", "39", "scottish-premiership", "43540"},
	{"pro-league", "比甲", "58", "pro-league", "43544"},
	{"saudi-professional-league", "沙特联", "111", "saudi-pro-league", "43643"},
	{"chinese-super-league", "中超", "112", "chinese-super-league", "43404"},
	{"china-league-one", "中甲", "2851", "china-league-one", "43415"},
	{"j1-league", "日职J1", "38", "j1-league", "43525"},
	{"j2-league", "日乙J2", "141", "j2-league", "43526"},
	{"a-league-men", "澳超", "84", "a-league-men", "43621"},
	{"mls", "美职联", "15", "major-league-soccer", "43279"},
	{"brasileirao", "巴甲", "16", "brasileirao", "43318"},
	{"world-cup", "世界杯", "12", "world-cup", "43241"},
	{"afc-asian-cup", "亚洲杯", "156", "afc-asian-cup", "43455"},
}

func findFootballCompetition(slug string) (footballCompetition, bool) {
	for _, competition := range footballCompetitions {
		if slug == competition.Slug || slug == competition.PageSlug {
			return competition, true
		}
	}
	return footballCompetition{}, false
}

func standingsTabs() []map[string]interface{} {
	tabs := make([]map[string]interface{}, 0, len(footballCompetitions)+2)
	for i, competition := range footballCompetitions {
		tabs = append(tabs, map[string]interface{}{"leagueSlug": competition.Slug, "league": competition.Name, "sport": "足球"})
		if i == 4 {
			tabs = append(tabs, map[string]interface{}{"leagueSlug": "nba", "league": "NBA", "sport": "篮球"}, map[string]interface{}{"leagueSlug": "cba", "league": "CBA", "sport": "篮球"})
		}
	}
	return tabs
}

type competitionSeason struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

var numericFootballID = regexp.MustCompile(`^[1-9][0-9]{0,11}$`)
var footballSeasonLabel = regexp.MustCompile(`\b(20[0-9]{2})[/–-](20[0-9]{2}|[0-9]{2})\b`)

// Discovery is optional and capped separately: a slow HTML page must not use
// the entire table budget. The feed's own meta.seasonId remains authoritative.
func (s *Server) onefootballSeason(ctx context.Context, competition footballCompetition) competitionSeason {
	key := "onefootball-season|" + s.cfg.OneFootballSite + "|" + competition.ID
	if body, ok := s.cached(key); ok {
		var season competitionSeason
		if json.Unmarshal(body, &season) == nil && numericFootballID.MatchString(season.ID) {
			return season
		}
	}
	season := competitionSeason{ID: competition.SeedSeason}
	pageURL, err := upstreamURL(s.cfg.OneFootballSite, "/en/competition/"+competition.PageSlug+"-"+competition.ID+"/table", nil)
	if err == nil {
		pageCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		request, requestErr := http.NewRequestWithContext(pageCtx, http.MethodGet, pageURL, nil)
		if requestErr == nil {
			request.Header.Set("Accept", "text/html")
			request.Header.Set("User-Agent", "Mozilla/5.0")
			response, fetchErr := s.competitionClient.Do(request)
			if fetchErr == nil {
				body, readErr := io.ReadAll(io.LimitReader(response.Body, maxUpstreamBody+1))
				_ = response.Body.Close()
				if readErr == nil && len(body) <= maxUpstreamBody && response.StatusCode == http.StatusOK {
					if discovered, parseErr := parseCompetitionSeason(body, competition.ID); parseErr == nil {
						season = discovered
						encoded, _ := json.Marshal(season)
						s.store(key, encoded, 6*time.Hour)
						return season
					}
				}
			}
		}
	}
	// Avoid repeatedly waiting on unavailable discovery. No guessed season label.
	if ctx.Err() == nil {
		encoded, _ := json.Marshal(season)
		s.store(key, encoded, 5*time.Minute)
	}
	return season
}

func parseCompetitionSeason(body []byte, competitionID string) (competitionSeason, error) {
	tokenizer := html.NewTokenizer(strings.NewReader(string(body)))
	season := competitionSeason{}
	var title string
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			if numericFootballID.MatchString(season.ID) {
				if match := footballSeasonLabel.FindString(title); match != "" {
					season.Label = strings.ReplaceAll(strings.ReplaceAll(match, "/", "-"), "–", "-")
				}
				return season, nil
			}
			return season, errors.New("competition page has no current season")
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokenizer.Token()
			if token.Data != "meta" && token.Data != "title" {
				continue
			}
			if token.Data == "title" && tokenizer.Next() == html.TextToken {
				title = string(tokenizer.Text())
			}
			for _, attr := range token.Attr {
				if attr.Key != "content" || !strings.HasPrefix(attr.Val, "onefootball://competition/") {
					continue
				}
				link, err := url.Parse(attr.Val)
				if err == nil && strings.TrimPrefix(link.Path, "/") == competitionID && numericFootballID.MatchString(link.Query().Get("seasonId")) {
					season.ID = link.Query().Get("seasonId")
				}
			}
		}
	}
}

type onefootballTable struct {
	Meta struct {
		CompetitionID string `json:"competitionId"`
		SeasonID      string `json:"seasonId"`
	} `json:"meta"`
	Groups []struct {
		Name    string `json:"groupName"`
		Ranking []struct {
			Index *int `json:"index"`
			Team  struct {
				Name       string `json:"name"`
				IDInternal string `json:"idInternal"`
				Stats      struct {
					Played       *int `json:"played"`
					Wins         *int `json:"won"`
					Draws        *int `json:"drawn"`
					Losses       *int `json:"lost"`
					GoalsFor     *int `json:"goalsShot"`
					GoalsAgainst *int `json:"goalsGot"`
					Points       *int `json:"points"`
				} `json:"teamstats"`
			} `json:"team"`
		} `json:"ranking"`
	} `json:"groups"`
}

func normalizeOnefootball(body []byte, competition footballCompetition, season competitionSeason) (map[string]interface{}, error) {
	var table onefootballTable
	if err := json.Unmarshal(body, &table); err != nil {
		return nil, err
	}
	if table.Meta.CompetitionID != competition.ID || !numericFootballID.MatchString(table.Meta.SeasonID) || table.Groups == nil {
		return nil, errors.New("invalid OneFootball competition metadata")
	}
	rows := make([]map[string]interface{}, 0)
	for groupIndex, group := range table.Groups {
		name := footballGroupName(group.Name)
		if name == "" && competition.ID == "156" && groupIndex > 0 && len(table.Groups) > 1 {
			name = "小组第三名比较"
		}
		for _, entry := range group.Ranking {
			if strings.TrimSpace(entry.Team.Name) == "" {
				return nil, errors.New("OneFootball team has no name")
			}
			stats := entry.Team.Stats
			row := map[string]interface{}{
				"group": name, "rank": entry.Index, "team": entry.Team.Name,
				"played": stats.Played, "wins": stats.Wins, "draws": stats.Draws, "losses": stats.Losses,
				"goalsFor": stats.GoalsFor, "goalsAgainst": stats.GoalsAgainst, "points": stats.Points,
			}
			if numericFootballID.MatchString(entry.Team.IDInternal) {
				// Use the official page's image path; the feed's old /icons/56
				// template returns 403 for some teams.
				row["logoPath"] = "https://images.onefootball.com/icons/teams/164/" + entry.Team.IDInternal + ".png"
			}
			rows = append(rows, row)
		}
	}
	label := season.Label
	if table.Meta.SeasonID != season.ID {
		// Some feed paths are aliases for the latest season, not historical data.
		label = ""
	}
	return map[string]interface{}{
		"tabs": standingsTabs(),
		"standing": map[string]interface{}{
			"leagueSlug": competition.Slug, "league": competition.Name, "sport": "足球",
			"season": label, "seasonId": table.Meta.SeasonID, "competitionId": competition.ID,
			"provider": "onefootball", "rows": rows,
		},
	}, nil
}

func (s *Server) onefootballStandings(ctx context.Context, competition footballCompetition) (map[string]interface{}, bool, error) {
	season := s.onefootballSeason(ctx, competition)
	requestPath := fmt.Sprintf("/feeds/il/zh/competitions/%s/%s/standings.json", competition.ID, season.ID)
	body, stale, err := s.fetchSource(ctx, "onefootball", requestPath, nil, true)
	if err != nil {
		return nil, false, err
	}
	data, err := normalizeOnefootball(body, competition, season)
	return data, stale, err
}

func footballGroupName(name string) string {
	name = strings.TrimSpace(name)
	switch name {
	case "East":
		return "东部"
	case "West":
		return "西部"
	case "Best 3rd placed teams":
		return "小组第三名比较"
	}
	if len(name) == 7 && strings.HasPrefix(name, "Group ") && name[6] >= 'A' && name[6] <= 'Z' {
		return name[6:] + "组"
	}
	if len(name) == 1 && name[0] >= 'A' && name[0] <= 'Z' {
		return name + "组"
	}
	return name
}
