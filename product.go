package kafzitv

import "os"

type Config struct {
	ProductID      string `json:"productId"`
	DisplayName    string `json:"displayName"`
	ApplicationID  string `json:"applicationId"`
	VersionName    string `json:"versionName"`
	VersionCode    int    `json:"versionCode"`
	Upstream       string `json:"upstream"`
	DoubaoUpstream string `json:"doubaoUpstream"`
	XixiUpstream   string `json:"xixiUpstream"`
	RaketUpstream  string `json:"raketUpstream"`
	UpdateManifest string `json:"updateManifest"`
}

func Load() Config {
	return Config{ProductID: "sports-live-tv", DisplayName: "球赛直播", ApplicationID: "cc.kafeizhibo.tv", VersionName: "0.1.20", VersionCode: 21, Upstream: envOr("KAFEI_UPSTREAM", "https://kafeizhibo.cc"), DoubaoUpstream: envOr("DOUBAO_UPSTREAM", "https://www.doubaozhibo.com"), XixiUpstream: envOr("XIXI_UPSTREAM", "https://www.xixizb.com"), RaketUpstream: envOr("RAKET_UPSTREAM", "https://rakettv.win"), UpdateManifest: envOr("UPDATE_MANIFEST_URL", "https://github.com/aston314/kafeizhibo-tv/releases/latest/download/update.json")}
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
