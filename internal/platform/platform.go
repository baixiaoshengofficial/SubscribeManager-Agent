package platform

import (
	_ "embed"
	"encoding/json"
)

//go:embed targets.json
var definitions []byte

type Target struct {
	ID        string `json:"id"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Variant   string `json:"variant,omitempty"`
	Label     string `json:"label"`
	OpenWrt   bool   `json:"openwrt,omitempty"`
	CoreAsset string `json:"coreAsset"`
	SHA256    string `json:"sha256"`
}

const CoreVersion = "v1.19.34"

func Targets() []Target {
	var targets []Target
	if err := json.Unmarshal(definitions, &targets); err != nil {
		panic(err)
	}
	return targets
}

func (t Target) Filename() string {
	name := "subscribemanager-agent-" + t.ID
	if t.OS == "windows" {
		name += ".exe"
	}
	return name
}
