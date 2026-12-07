package mihomo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const DefaultTestURL = "https://cp.cloudflare.com/generate_204"
const fallbackTestURL = "https://www.gstatic.com/generate_204"
const appleTestURL = "https://www.apple.com/library/test/success.html"

type Reading struct {
	Status         string `json:"status"`
	MS             int    `json:"ms"`
	BytesPerSecond int64  `json:"bytesPerSecond,omitempty"`
}

type Runner struct {
	Binary      string
	TestURL     string
	DownloadURL string
}

func (r Runner) Measure(ctx context.Context, proxies []map[string]any) ([]Reading, error) {
	return r.measure(ctx, proxies, 0, 0)
}

func (r Runner) MeasureDownload(ctx context.Context, proxies []map[string]any, streams int, budget int64) ([]Reading, error) {
	if streams != 1 && streams != 8 {
		return nil, errors.New("无效的下载连接数")
	}
	if budget == 0 {
		budget = defaultDownloadBytes
	}
	switch budget {
	case defaultDownloadBytes, 250_000_000, 1_000_000_000:
		return r.measure(ctx, proxies, streams, budget)
	default:
		return nil, errors.New("无效的下载流量上限")
	}
}

func (r Runner) measure(ctx context.Context, proxies []map[string]any, streams int, budget int64) ([]Reading, error) {
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	dir, err := os.MkdirTemp("", "sm-agent-probe-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	addr, err := controllerAddress()
	if err != nil {
		return nil, err
	}
	key := make([]byte, 24)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	secret := hex.EncodeToString(key)
	config := map[string]any{
		"external-controller": addr, "secret": secret, "allow-lan": false, "log-level": "error",
		"unified-delay": true, "ipv6": true, "tun": map[string]bool{"enable": false},
		"proxies": proxies, "rules": []string{"MATCH,DIRECT"},
	}
	var downloadProxies []*url.URL
	if streams > 0 {
		listeners, endpoints, err := downloadListeners(proxies, secret)
		if err != nil {
			return nil, err
		}
		config["listeners"], config["rules"] = listeners, []string{"MATCH,REJECT"}
		downloadProxies = endpoints
	}
	content, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(dir, "config.json")
	if err := os.WriteFile(file, content, 0o600); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(runCtx, r.Binary, "-d", dir, "-f", file)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	defer func() { stop(); <-done }()
	httpClient := &http.Client{Transport: &http.Transport{}}
	defer httpClient.CloseIdleConnections()
	request := func(ctx context.Context, endpoint string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		return httpClient.Do(req)
	}
	readyCtx, finishReady := context.WithTimeout(runCtx, 6*time.Second)
	defer finishReady()
	names := make([]string, len(proxies))
	for i, proxy := range proxies {
		names[i], _ = proxy["name"].(string)
	}
	if err := awaitController(readyCtx, done, request, names); err != nil {
		return nil, err
	}
	if streams > 0 {
		target := r.DownloadURL
		if target == "" {
			target = defaultDownloadURL
		}
		return measureDownloads(runCtx, downloadProxies, target, streams, budget), nil
	}
	targets := []string{r.TestURL}
	if r.TestURL == "" {
		targets = []string{DefaultTestURL, fallbackTestURL, appleTestURL}
	}
	values := make([]Reading, len(proxies))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			values[i] = measureProxy(runCtx, request, name, targets)
		}()
	}
	wg.Wait()
	return values, nil
}

type requester func(context.Context, string) (*http.Response, error)

func awaitController(ctx context.Context, done <-chan struct{}, request requester, names []string) error {
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()
	for {
		attempt, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
		res, err := request(attempt, "/proxies")
		if err == nil {
			ready := res.StatusCode == http.StatusOK && hasLoadedProxies(res.Body, names)
			res.Body.Close()
			if ready {
				cancel()
				return nil
			}
		}
		cancel()
		select {
		case <-ctx.Done():
			return errors.New("Mihomo 未在规定时间内启动")
		case <-done:
			return errors.New("Mihomo 已退出，无法开始测速")
		case <-ticker.C:
		}
	}
}

func hasLoadedProxies(body io.Reader, names []string) bool {
	var state struct {
		Proxies map[string]json.RawMessage `json:"proxies"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 512<<10)).Decode(&state); err != nil {
		return false
	}
	for _, name := range names {
		if _, ok := state.Proxies[name]; !ok {
			return false
		}
	}
	return true
}

func measureProxy(ctx context.Context, request requester, name string, targets []string) Reading {
	reading := Reading{Status: "unreachable"}
	for _, target := range targets {
		if ctx.Err() != nil {
			return reading
		}
		next := measureOne(ctx, request, name, target)
		if next.Status == "ok" {
			return next
		}
		if reading.Status == "unreachable" || next.Status == "probe_failed" {
			reading = next
		}
	}
	return reading
}

func measureOne(ctx context.Context, request requester, name, target string) Reading {
	ctx, cancel := context.WithTimeout(ctx, 6500*time.Millisecond)
	defer cancel()
	proxyPath := "/proxies/" + url.PathEscape(name)
	expected := "204"
	if target == appleTestURL {
		expected = "200"
	}
	params := url.Values{"url": {target}, "timeout": {"5000"}, "expected": {expected}}
	res, err := request(ctx, proxyPath+"/delay?"+params.Encode())
	if errors.Is(err, context.DeadlineExceeded) {
		return Reading{Status: "timeout"}
	}
	if err != nil {
		return Reading{Status: "unreachable"}
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusGatewayTimeout {
		return Reading{Status: "timeout"}
	}
	if res.StatusCode != http.StatusOK {
		return Reading{Status: "unreachable"}
	}
	var payload struct {
		Delay int `json:"delay"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&payload); err != nil || payload.Delay <= 0 {
		return Reading{Status: "unreachable"}
	}
	if rejectedByProbe(ctx, request, proxyPath, target) {
		return Reading{Status: "probe_failed"}
	}
	return Reading{Status: "ok", MS: payload.Delay}
}

// Mihomo can return elapsed milliseconds even when the response status did not
// match expected. The per-URL state records whether the probe passed.
func rejectedByProbe(ctx context.Context, request requester, path, target string) bool {
	res, err := request(ctx, path)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var state struct {
		Extra map[string]struct {
			Alive *bool `json:"alive"`
		} `json:"extra"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&state) != nil {
		return false
	}
	alive := state.Extra[target].Alive
	return alive != nil && !*alive
}

func controllerAddress() (string, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	return "127.0.0.1:" + strconv.Itoa(port), listener.Close()
}
