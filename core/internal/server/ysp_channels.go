package server

import (
	_ "embed"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

//go:embed yangshipin_weishi.json
var yspWeishiSnapshot []byte

type yspChannelSnapshot struct {
	Name  string `json:"name"`
	PID   string `json:"pid"`
	Cnlid string `json:"cnlid"`
	Type  string `json:"type"`
	Logo  string `json:"logo"`
}

type yspChannelSnapshotFile struct {
	Generated string               `json:"generated"`
	Channels  []yspChannelSnapshot `json:"channels"`
}

var yspChannelIDPattern = regexp.MustCompile(`^[0-9]{6,16}$`)

var weishiChannels = loadWeishiChannels()

func loadWeishiChannels() []tvChannel {
	var snapshot yspChannelSnapshotFile
	if err := json.Unmarshal(yspWeishiSnapshot, &snapshot); err != nil {
		panic("invalid embedded Yangshipin channel snapshot: " + err.Error())
	}
	channels := make([]tvChannel, 0, len(snapshot.Channels))
	for _, item := range snapshot.Channels {
		name := strings.TrimSpace(item.Name)
		if item.Type != "weishi" || name == "" ||
			!yspChannelIDPattern.MatchString(item.PID) ||
			!yspChannelIDPattern.MatchString(item.Cnlid) {
			continue
		}
		number := strings.TrimSuffix(name, "卫视")
		if strings.HasSuffix(name, "频道") {
			number = "教育1"
		}
		logo := ""
		if validYSPLogoURL(item.Logo) {
			logo = item.Logo
		}
		channels = append(channels, tvChannel{
			ID: "weishi-" + item.PID, Name: name, Number: number,
			Group: "卫视直播", Logo: logo, PID: item.PID, Cnlid: item.Cnlid,
		})
	}
	if len(channels) == 0 {
		panic("embedded Yangshipin satellite snapshot has no channels")
	}
	return channels
}

func validYSPLogoURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && parsed.Scheme == "https" &&
		strings.EqualFold(parsed.Hostname(), "resources.yangshipin.cn") &&
		parsed.User == nil && strings.HasPrefix(parsed.Path, "/assets/oms/image/")
}

func allTVChannels() []tvChannel {
	channels := make([]tvChannel, 0, len(cctvChannels)+len(weishiChannels))
	for _, channel := range cctvChannels {
		channel.Group = "央视直播"
		channels = append(channels, channel)
	}
	channels = append(channels, weishiChannels...)
	return channels
}

func findTVChannel(id string) (tvChannel, bool) {
	for _, channel := range cctvChannels {
		if channel.ID == id {
			channel.Group = "央视直播"
			return channel, true
		}
	}
	for _, channel := range weishiChannels {
		if channel.ID == id {
			return channel, true
		}
	}
	return tvChannel{}, false
}
