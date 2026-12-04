package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"subscribemanager-agent/internal/mihomo"
	"subscribemanager-agent/internal/platform"
)

var targetID string
var agentVersion = "dev"

func main() {
	log.SetFlags(0)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil && ctx.Err() == nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	url := flag.String("server", "", "SubscribeManager HTTPS address")
	token := flag.String("token", "", "Agent pairing token")
	tokenFile := flag.String("token-file", "", "file containing the pairing token")
	binary := flag.String("mihomo", os.Getenv("MIHOMO_BIN"), "path to an installed Mihomo")
	dataDir := flag.String("data-dir", "", "directory for the downloaded Mihomo binary")
	privateHosts := flag.String("allow-private", "", "comma-separated private proxy IP addresses")
	version := flag.Bool("version", false, "show Agent target and bundled Mihomo version")
	flag.Parse()
	target, err := currentTarget()
	if err != nil {
		return err
	}
	if *version {
		fmt.Printf("SubscribeManager Agent %s (%s) · Mihomo %s\n", agentVersion, target.ID, platform.CoreVersion)
		return nil
	}
	if *token != "" && *tokenFile != "" {
		return errors.New("请使用 --token 或 --token-file")
	}
	if *tokenFile != "" {
		body, err := os.ReadFile(*tokenFile)
		if err != nil {
			return err
		}
		*token = strings.TrimSpace(string(body))
	}
	private, err := parsePrivateHosts(*privateHosts)
	if err != nil {
		return err
	}
	endpoint, err := endpointFor(*url, *token)
	if err != nil {
		return err
	}
	if *dataDir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return errors.New("请通过 --data-dir 指定 Mihomo 缓存目录")
		}
		*dataDir = filepath.Join(cache, "subscribemanager-agent")
	}
	cache, err := filepath.Abs(*dataDir)
	if err != nil {
		return err
	}
	bin, err := mihomo.Ensure(ctx, target, *binary, cache)
	if err != nil {
		return fmt.Errorf("准备 Mihomo 失败: %w", err)
	}
	return connectForever(ctx, endpoint, *token, mihomo.Runner{Binary: bin}, private)
}

func currentTarget() (platform.Target, error) {
	for _, target := range platform.Targets() {
		if target.ID == targetID || (targetID == "" && target.OS == runtime.GOOS &&
			target.Arch == runtime.GOARCH && target.Variant == "") {
			return target, nil
		}
	}
	return platform.Target{}, fmt.Errorf("未配置 Agent 构建目标 %s/%s", runtime.GOOS, runtime.GOARCH)
}
