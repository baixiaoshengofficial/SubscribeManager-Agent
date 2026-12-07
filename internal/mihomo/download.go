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
	"sync"
	"time"
)

const (
	defaultDownloadBytes = 25_000_000
	minDownloadBytes     = 32_000
	downloadLimit        = 10 * time.Second
	defaultDownloadURL   = "https://speed.cloudflare.com/__down"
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

func measureDownloads(ctx context.Context, proxies []*url.URL, target string, streams int, budget int64) []Reading {
	readings := make([]Reading, len(proxies))
	remaining := budget
	// All variants belong to one node. Each family shares the same total byte budget.
	succeeded := false
	for i, proxy := range proxies {
		readings[i].Status = "unreachable"
		if succeeded || remaining < minDownloadBytes || ctx.Err() != nil {
			continue
		}
		reading, used := measureDownload(ctx, proxy, target, streams, remaining)
		readings[i] = reading
		remaining -= used
		succeeded = reading.Status == "ok"
	}
	return readings
}

type downloadSample struct {
	bytes         int64
	start, finish time.Time
	rejected      bool
}

func measureDownload(ctx context.Context, proxy *url.URL, target string, streams int, budget int64) (Reading, int64) {
	u, err := url.Parse(target)
	if err != nil {
		return Reading{Status: "invalid"}, 0
	}
	perStream := budget / int64(streams)
	query := u.Query()
	query.Set("bytes", strconv.FormatInt(perStream, 10))
	u.RawQuery = query.Encode()
	probe, cancel := context.WithTimeout(ctx, downloadLimit)
	defer cancel()
	httpClient := &http.Client{
		// A separate CONNECT for each request keeps the streams independent.
		Transport:     &http.Transport{Proxy: http.ProxyURL(proxy), DisableCompression: true, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer httpClient.CloseIdleConnections()
	samples := make([]downloadSample, streams)
	var group sync.WaitGroup
	for i := range samples {
		group.Add(1)
		go func() {
			defer group.Done()
			samples[i] = readDownload(probe, httpClient, u.String(), perStream)
		}()
	}
	group.Wait()
	var bytes int64
	var first, last time.Time
	var rejected bool
	for _, sample := range samples {
		bytes += sample.bytes
		rejected = rejected || sample.rejected
		if sample.bytes == 0 {
			continue
		}
		if first.IsZero() || sample.start.Before(first) {
			first = sample.start
		}
		if sample.finish.After(last) {
			last = sample.finish
		}
	}
	if bytes >= minDownloadBytes && last.After(first) && ctx.Err() == nil {
		return Reading{Status: "ok", BytesPerSecond: int64(float64(bytes) / last.Sub(first).Seconds())}, bytes
	}
	if errors.Is(probe.Err(), context.DeadlineExceeded) {
		return Reading{Status: "timeout"}, bytes
	}
	if rejected {
		return Reading{Status: "probe_failed"}, bytes
	}
	return Reading{Status: "unreachable"}, bytes
}

func readDownload(ctx context.Context, client *http.Client, target string, limit int64) downloadSample {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return downloadSample{}
	}
	response, err := client.Do(request)
	if err != nil {
		return downloadSample{}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "application/octet-stream") {
		return downloadSample{rejected: true}
	}
	start := time.Now()
	bytes, _ := io.Copy(io.Discard, io.LimitReader(response.Body, limit))
	// Streams that stop early still contribute their measured payload.
	return downloadSample{bytes: bytes, start: start, finish: time.Now()}
}
