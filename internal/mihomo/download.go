package mihomo

import (
	"context"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

const (
	defaultDownloadBytes = 25_000_000
	maxRequestBytes      = 25_000_000
	minDownloadBytes     = 32_000
	downloadLimit        = 10 * time.Second
	defaultDownloadURL   = "https://speed.cloudflare.com/__down"
)

func measureDownloads(ctx context.Context, proxies []*url.URL, target string, streams int, budget int64) []Reading {
	readings := make([]Reading, len(proxies))
	remaining := budget
	for i, proxy := range proxies {
		if remaining < minDownloadBytes || ctx.Err() != nil {
			readings[i].Status = "unreachable"
			continue
		}
		reading, used := measureDownload(ctx, proxy, target, streams, remaining)
		readings[i] = reading
		remaining -= used
		if reading.Status == "ok" {
			for j := i + 1; j < len(readings); j++ {
				readings[j].Status = "unreachable"
			}
			break
		}
	}
	return readings
}

type downloadSample struct {
	bytes         int64
	start, finish time.Time
	failure       Reading
}

func measureDownload(ctx context.Context, proxy *url.URL, target string, streams int, budget int64) (Reading, int64) {
	address, err := url.Parse(target)
	if err != nil || address.Host == "" {
		return Reading{Status: "invalid"}, 0
	}
	probe, cancel := context.WithTimeout(ctx, downloadLimit)
	defer cancel()
	samples := make([]downloadSample, streams)
	var group sync.WaitGroup
	for i := range samples {
		allowance := budget / int64(streams)
		if int64(i) < budget%int64(streams) {
			allowance++
		}
		group.Add(1)
		go func() {
			defer group.Done()
			samples[i] = downloadStream(probe, proxy, *address, allowance)
		}()
	}
	group.Wait()
	var size int64
	var first, last time.Time
	failure := Reading{Status: "unreachable"}
	for _, sample := range samples {
		size += sample.bytes
		if sample.failure.Status != "" && sample.failure.BetterThan(failure) {
			failure = sample.failure
		}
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
	if size >= minDownloadBytes && last.After(first) && ctx.Err() == nil {
		return Reading{Status: "ok", BytesPerSecond: int64(float64(size) / last.Sub(first).Seconds())}, size
	}
	return failure, size
}

func downloadStream(ctx context.Context, proxy *url.URL, target url.URL, budget int64) downloadSample {
	probe := newProbeClient(proxy)
	defer probe.client.CloseIdleConnections()
	query := target.Query()
	var sample downloadSample
	for sample.bytes < budget && ctx.Err() == nil {
		limit := min(budget-sample.bytes, maxRequestBytes)
		query.Set("bytes", strconv.FormatInt(limit, 10))
		target.RawQuery = query.Encode()
		response, failure := probe.get(ctx, target.String())
		if response == nil {
			sample.failure = failure
			break
		}
		format, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
		switch {
		case response.StatusCode != http.StatusOK:
			sample.failure = Reading{Status: "probe_failed", Stage: "site_http", HTTPStatus: response.StatusCode}
		case format != "application/octet-stream":
			sample.failure = Reading{Status: "probe_failed", Stage: "content_type", HTTPStatus: response.StatusCode}
		}
		if sample.failure.Status != "" {
			response.Body.Close()
			break
		}
		start := time.Now()
		size, err := io.Copy(io.Discard, io.LimitReader(response.Body, limit))
		response.Body.Close()
		if size > 0 {
			if sample.start.IsZero() {
				sample.start = start
			}
			sample.bytes += size
			sample.finish = time.Now()
		}
		if err != nil || size != limit {
			if ctx.Err() == context.DeadlineExceeded {
				sample.failure = Reading{Status: "timeout", Stage: "body"}
			} else {
				sample.failure = Reading{Status: "unreachable", Stage: "body"}
			}
			break
		}
	}
	return sample
}
