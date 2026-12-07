package mihomo

import (
	"context"
	"errors"
	"net/url"
)

type Reading struct {
	Status         string `json:"status"`
	MS             int    `json:"ms"`
	BytesPerSecond int64  `json:"bytesPerSecond,omitempty"`
	Stage          string `json:"stage,omitempty"`
	HTTPStatus     int    `json:"httpStatus,omitempty"`
	IPFamily       int    `json:"ipFamily,omitempty"`
}

type Runner struct {
	Binary      string
	TestURL     string
	DownloadURL string
}

func (r Runner) Measure(ctx context.Context, proxies []map[string]any) ([]Reading, error) {
	return r.withProxies(ctx, proxies, func(ctx context.Context, endpoints []*url.URL) []Reading {
		return measureLatencies(ctx, endpoints, r.TestURL)
	})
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
	default:
		return nil, errors.New("无效的下载流量上限")
	}
	target := r.DownloadURL
	if target == "" {
		target = defaultDownloadURL
	}
	return r.withProxies(ctx, proxies, func(ctx context.Context, endpoints []*url.URL) []Reading {
		return measureDownloads(ctx, endpoints, target, streams, budget)
	})
}

func (r Reading) BetterThan(previous Reading) bool {
	switch {
	case previous.Status == "ok":
		return r.Status == "ok" && r.MS < previous.MS
	case r.Status == "ok", r.Status == "probe_failed":
		return true
	case previous.Status == "unreachable":
		return r.Status == "timeout" || previous.Stage == ""
	default:
		return false
	}
}
