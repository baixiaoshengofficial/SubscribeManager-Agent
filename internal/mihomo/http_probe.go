package mihomo

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
)

type probeClient struct {
	client        *http.Client
	connectStatus atomic.Int32
}

func newProbeClient(proxy *url.URL) *probeClient {
	probe := &probeClient{}
	probe.client = &http.Client{
		Transport: &http.Transport{
			Proxy:              http.ProxyURL(proxy),
			DisableCompression: true,
			MaxConnsPerHost:    1,
			OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
				probe.connectStatus.Store(int32(response.StatusCode))
				return nil
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return probe
}

func (probe *probeClient) get(ctx context.Context, target string) (*http.Response, Reading) {
	probe.connectStatus.Store(0)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, Reading{Status: "invalid"}
	}
	response, err := probe.client.Do(request)
	if err == nil {
		return response, Reading{}
	}
	if status := int(probe.connectStatus.Load()); status >= 300 {
		return nil, Reading{Status: "unreachable", Stage: "tunnel_http", HTTPStatus: status}
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return nil, Reading{Status: "timeout", Stage: "request"}
	}
	return nil, Reading{Status: "unreachable", Stage: "request"}
}
