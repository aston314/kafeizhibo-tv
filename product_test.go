package kafzitv

import (
	"encoding/json"
	"os"
	"testing"
)

func TestLoadUsesSharedProductManifestAndEnvironmentOverrides(t *testing.T) {
	for _, key := range []string{"KAFEI_DATA_DIR", "KAFEI_UPSTREAM", "STANDINGS_UPSTREAM", "XIXI_UPSTREAM", "ONEFOOTBALL_FEED", "ONEFOOTBALL_SITE", "RAKET_UPSTREAM", "HIQIU_UPSTREAM", "UPDATE_MANIFEST_URL"} {
		t.Setenv(key, "")
	}
	body, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest Config
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatal(err)
	}
	if got := Load(); got != manifest {
		t.Fatalf("Go and Android configuration differ: got %+v want %+v", got, manifest)
	}
	t.Setenv("XIXI_UPSTREAM", "https://legacy.example")
	if Load().StandingsUpstream != "https://legacy.example" {
		t.Fatal("legacy environment override lost")
	}
	t.Setenv("STANDINGS_UPSTREAM", "https://standings.example")
	t.Setenv("ONEFOOTBALL_FEED", "https://feed.example")
	t.Setenv("KAFEI_DATA_DIR", "/tmp/product-test")
	got := Load()
	if got.StandingsUpstream != "https://standings.example" || got.OneFootballFeed != "https://feed.example" || got.DataDir != "/tmp/product-test" || got.VersionCode != manifest.VersionCode {
		t.Fatalf("override precedence or version changed: %+v", got)
	}
}
