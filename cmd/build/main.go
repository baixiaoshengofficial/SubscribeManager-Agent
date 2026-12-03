// The builder publishes one executable per target and a manifest for the web UI.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"

	"subscribemanager-agent/internal/platform"
)

type artifact struct {
	ID       string `json:"id"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Label    string `json:"label"`
	OpenWrt  bool   `json:"openwrt,omitempty"`
	Filename string `json:"filename"`
	SHA256   string `json:"sha256"`
}

func main() {
	out := flag.String("out", "dist", "output directory")
	only := flag.String("target", "", "space-separated target IDs (default: all)")
	parallel := flag.Int("jobs", min(4, runtime.NumCPU()), "concurrent cross builds")
	version := flag.String("version", "dev", "Agent release version")
	flag.Parse()
	if *parallel < 1 {
		log.Fatal("jobs must be positive")
	}
	if *version != "dev" && !regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(*version) {
		log.Fatal("version must be dev or a release tag such as v0.1.4")
	}
	if err := buildAll(*out, strings.Fields(*only), *parallel, *version); err != nil {
		log.Fatal(err)
	}
}

func buildAll(out string, filter []string, parallel int, version string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	targets := platform.Targets()
	selected := make(map[string]bool)
	for _, id := range filter {
		selected[id] = true
	}
	var builds []platform.Target
	for _, target := range targets {
		if len(filter) == 0 || selected[target.ID] {
			builds = append(builds, target)
			delete(selected, target.ID)
		}
	}
	if len(selected) != 0 {
		return errors.New("unknown Agent target")
	}
	stage, err := os.MkdirTemp(out, ".build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	results := make([]artifact, len(builds))
	var wait sync.WaitGroup
	slots := make(chan struct{}, parallel)
	failures := make(chan error, len(builds))
	for i, target := range builds {
		slots <- struct{}{}
		wait.Add(1)
		go func() {
			defer wait.Done()
			defer func() { <-slots }()
			item, err := build(stage, target, version)
			if err != nil {
				failures <- err
				return
			}
			results[i] = item
		}()
	}
	wait.Wait()
	close(failures)
	var errs []error
	for err := range failures {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	body, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, "manifest.json"), append(body, '\n'), 0o644); err != nil {
		return err
	}
	for _, result := range results {
		if err := os.Rename(filepath.Join(stage, result.Filename), filepath.Join(out, result.Filename)); err != nil {
			return err
		}
	}
	return os.Rename(filepath.Join(stage, "manifest.json"), filepath.Join(out, "manifest.json"))
}

func build(stage string, target platform.Target, version string) (artifact, error) {
	file := filepath.Join(stage, target.Filename())
	linkerFlags := "-s -w -X main.targetID=" + target.ID + " -X main.agentVersion=" + version
	cmd := exec.Command("go", "build", "-p", "2", "-trimpath", "-ldflags", linkerFlags, "-o", file, ".")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target.OS, "GOARCH="+target.Arch)
	switch target.Arch {
	case "arm":
		cmd.Env = append(cmd.Env, "GOARM="+target.Variant)
	case "mips", "mipsle":
		cmd.Env = append(cmd.Env, "GOMIPS="+target.Variant)
	}
	log.Print("Building ", target.ID)
	if err := cmd.Run(); err != nil {
		return artifact{}, err
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return artifact{}, err
	}
	sum := sha256.Sum256(content)
	return artifact{target.ID, target.OS, target.Arch, target.Label, target.OpenWrt, target.Filename(), hex.EncodeToString(sum[:])}, nil
}
