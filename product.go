package kafzitv

import (
	_ "embed"
	"encoding/json"
	"os"
)

//go:embed app.json
var productManifest []byte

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
	var cfg Config
	if err := json.Unmarshal(productManifest, &cfg); err != nil {
		panic("invalid embedded product manifest: " + err.Error())
	}
	cfg.DataDir = envOr("KAFEI_DATA_DIR", "")
	cfg.Upstream = envOr("KAFEI_UPSTREAM", cfg.Upstream)
	cfg.StandingsUpstream = envOr("STANDINGS_UPSTREAM", envOr("XIXI_UPSTREAM", cfg.StandingsUpstream))
	cfg.OneFootballFeed = envOr("ONEFOOTBALL_FEED", cfg.OneFootballFeed)
	cfg.OneFootballSite = envOr("ONEFOOTBALL_SITE", cfg.OneFootballSite)
	cfg.RaketUpstream = envOr("RAKET_UPSTREAM", cfg.RaketUpstream)
	cfg.HiqiuUpstream = envOr("HIQIU_UPSTREAM", cfg.HiqiuUpstream)
	cfg.UpdateManifest = envOr("UPDATE_MANIFEST_URL", cfg.UpdateManifest)
	return cfg
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
