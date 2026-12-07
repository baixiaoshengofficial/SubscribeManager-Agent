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
	"time"
)

func (r Runner) withProxies(ctx context.Context, proxies []map[string]any, measure func(context.Context, []*url.URL) []Reading) ([]Reading, error) {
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
	listeners, endpoints, err := proxyListeners(proxies, secret)
	if err != nil {
		return nil, err
	}
	config := map[string]any{
		"external-controller": addr, "secret": secret, "allow-lan": false, "log-level": "error",
		"ipv6": true, "tun": map[string]bool{"enable": false}, "proxies": proxies,
		"listeners": listeners, "rules": []string{"MATCH,REJECT"},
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
	return measure(runCtx, endpoints), nil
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

func proxyListeners(proxies []map[string]any, secret string) ([]map[string]any, []*url.URL, error) {
	listeners := make([]map[string]any, 0, len(proxies))
	endpoints := make([]*url.URL, 0, len(proxies))
	for i, proxy := range proxies {
		port, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return nil, nil, err
		}
		defer port.Close()
		listeners = append(listeners, map[string]any{
			"name": "probe-" + strconv.Itoa(i), "type": "http",
			"listen": "127.0.0.1", "port": port.Addr().(*net.TCPAddr).Port,
			"proxy": proxy["name"], "users": []map[string]string{{"username": "agent", "password": secret}},
		})
		endpoints = append(endpoints, &url.URL{
			Scheme: "http", Host: port.Addr().String(), User: url.UserPassword("agent", secret),
		})
	}
	return listeners, endpoints, nil
}

func controllerAddress() (string, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	return "127.0.0.1:" + strconv.Itoa(port), listener.Close()
}
