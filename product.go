package kafzitv

import "os"

type Config struct {
	DataDir           string `json:"-"`
	ProductID         string `json:"productId"`
	DisplayName       string `json:"displayName"`
	ApplicationID     string `json:"applicationId"`
	VersionName       string `json:"versionName"`
	VersionCode       int    `json:"versionCode"`
	Upstream          string `json:"upstream"`
	StandingsUpstream string `json:"standingsUpstream"`
	OneFootballFeed   string `json:"oneFootballFeed"`
	OneFootballSite   string `json:"oneFootballSite"`
	RaketUpstream     string `json:"raketUpstream"`
	HiqiuUpstream     string `json:"hiqiuUpstream"`
	UpdateManifest    string `json:"updateManifest"`
}

func Load() Config {
	standingsUpstream := envOr("STANDINGS_UPSTREAM", envOr("XIXI_UPSTREAM", "https://www.xixizb.com"))
	return Config{
		DataDir:           envOr("KAFEI_DATA_DIR", ""),
		ProductID:         "sports-live-tv",
		DisplayName:       "球赛直播",
		ApplicationID:     "cc.kafeizhibo.tv",
		VersionName:       "0.1.38",
		VersionCode:       39,
		Upstream:          envOr("KAFEI_UPSTREAM", "https://kafeizhibo.cc"),
		StandingsUpstream: standingsUpstream,
		OneFootballFeed:   envOr("ONEFOOTBALL_FEED", "https://feedmonster.onefootball.com"),
		OneFootballSite:   envOr("ONEFOOTBALL_SITE", "https://onefootball.com"),
		RaketUpstream:     envOr("RAKET_UPSTREAM", "https://rakettv.win"),
		HiqiuUpstream:     envOr("HIQIU_UPSTREAM", "https://hiqiu.app"),
		UpdateManifest:    envOr("UPDATE_MANIFEST_URL", "https://github.com/aston314/kafeizhibo-tv/releases/latest/download/update.json"),
	}
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
