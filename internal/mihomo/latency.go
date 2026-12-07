package mihomo

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const DefaultTestURL = "https://cp.cloudflare.com/generate_204"

type latencyTarget struct {
	url    string
	status int
}

var latencyTargets = []latencyTarget{
	{DefaultTestURL, http.StatusNoContent},
	{"https://www.gstatic.com/generate_204", http.StatusNoContent},
	{"https://www.apple.com/library/test/success.html", http.StatusOK},
}

func measureLatencies(ctx context.Context, endpoints []*url.URL, testURL string) []Reading {
	targets := latencyTargets
	if testURL != "" {
		targets = []latencyTarget{{testURL, http.StatusNoContent}}
	}
	readings := make([]Reading, len(endpoints))
	var group sync.WaitGroup
	for i, endpoint := range endpoints {
		group.Add(1)
		go func() {
			defer group.Done()
			readings[i] = measureLatency(ctx, endpoint, targets)
		}()
	}
	group.Wait()
	return readings
}

func measureLatency(ctx context.Context, endpoint *url.URL, targets []latencyTarget) Reading {
	probe := newProbeClient(endpoint)
	defer probe.client.CloseIdleConnections()
	best := Reading{Status: "unreachable"}
	for _, target := range targets {
		if ctx.Err() != nil {
			return best
		}
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		start := time.Now()
		response, reading := probe.get(attempt, target.url)
		elapsed := int(time.Since(start).Milliseconds())
		if response != nil {
			response.Body.Close()
			if response.StatusCode == target.status {
				cancel()
				return Reading{Status: "ok", MS: elapsed}
			}
			reading = Reading{Status: "probe_failed", Stage: "site_http", HTTPStatus: response.StatusCode}
		}
		cancel()
		if reading.BetterThan(best) {
			best = reading
		}
	}
	return best
}
