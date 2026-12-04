package mihomo

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxDownloadBytes   = 25_000_000
	minDownloadBytes   = 32_000
	downloadLimit      = 8 * time.Second
	defaultDownloadURL = "https://speed.cloudflare.com/__down?bytes=25000000"
)

func downloadListeners(proxies []map[string]any, secret string) ([]map[string]any, []*url.URL, error) {
	listeners := make([]map[string]any, 0, len(proxies))
	endpoints := make([]*url.URL, 0, len(proxies))
	for i, proxy := range proxies {
		port, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return nil, nil, err
		}
		defer port.Close()
		listeners = append(listeners, map[string]any{
			"name": "download-" + strconv.Itoa(i), "type": "http",
			"listen": "127.0.0.1", "port": port.Addr().(*net.TCPAddr).Port,
			"proxy": proxy["name"], "users": []map[string]string{{"username": "agent", "password": secret}},
		})
		endpoints = append(endpoints, &url.URL{
			Scheme: "http", Host: port.Addr().String(), User: url.UserPassword("agent", secret),
		})
	}
	return listeners, endpoints, nil
}

func measureDownloads(ctx context.Context, proxies []*url.URL, target string) []Reading {
	readings := make([]Reading, len(proxies))
	// All variants belong to one node. Stop at the first successful family
	// so concurrent downloads do not compete for the same bandwidth.
	for i, proxy := range proxies {
		readings[i] = measureDownload(ctx, proxy, target)
		if readings[i].Status == "ok" {
			for j := i + 1; j < len(proxies); j++ {
				readings[j] = Reading{Status: "unreachable"}
			}
			break
		}
	}
	return readings
}

func measureDownload(ctx context.Context, proxy *url.URL, target string) Reading {
	probe, cancel := context.WithTimeout(ctx, downloadLimit)
	defer cancel()
	httpClient := &http.Client{
		Transport:     &http.Transport{Proxy: http.ProxyURL(proxy), DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer httpClient.CloseIdleConnections()
	request, err := http.NewRequestWithContext(probe, http.MethodGet, target, nil)
	if err != nil {
		return Reading{Status: "invalid"}
	}
	response, err := httpClient.Do(request)
	if err != nil {
		if errors.Is(probe.Err(), context.DeadlineExceeded) {
			return Reading{Status: "timeout"}
		}
		return Reading{Status: "unreachable"}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "application/octet-stream") {
		return Reading{Status: "unreachable"}
	}
	// Time the response body after headers, excluding the proxy handshake
	// and TLS setup. A slow link can still return a partial time-limited sample.
	start := time.Now()
	bytes, err := io.Copy(io.Discard, io.LimitReader(response.Body, maxDownloadBytes))
	timedOut := errors.Is(probe.Err(), context.DeadlineExceeded)
	if bytes >= minDownloadBytes && (err == nil || timedOut) && ctx.Err() == nil {
		return Reading{Status: "ok", BytesPerSecond: int64(float64(bytes) / time.Since(start).Seconds())}
	}
	if timedOut {
		return Reading{Status: "timeout"}
	}
	return Reading{Status: "unreachable"}
}
