package mihomo

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMeasureTriesAnotherProbeURL(t *testing.T) {
	var targets []string
	request := func(_ context.Context, path string) (*http.Response, error) {
		u, err := url.Parse(path)
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(u.Path, "/delay") {
			const state = `{"extra":{"https://cp.cloudflare.com/generate_204":{"alive":false},"https://www.gstatic.com/generate_204":{"alive":true}}}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(state))}, nil
		}
		targets = append(targets, u.Query().Get("url"))
		if len(targets) == 1 {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"delay":19}`))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"delay":48}`))}, nil
	}
	got := measureProxy(context.Background(), request, "test", []string{DefaultTestURL, fallbackTestURL})
	if len(targets) != 2 || targets[0] != DefaultTestURL || targets[1] != fallbackTestURL || got.Status != "ok" || got.MS != 48 {
		t.Fatalf("targets = %v, reading = %+v", targets, got)
	}
}

func TestMeasureWithMihomo(t *testing.T) {
	binary := os.Getenv("MIHOMO_TEST_BIN")
	if binary == "" {
		t.Skip("set MIHOMO_TEST_BIN to exercise a real Mihomo process")
	}
	for _, family := range []string{"tcp4", "tcp6"} {
		t.Run(family, func(t *testing.T) { testMihomoTransport(t, binary, family) })
	}
}

func testMihomoTransport(t *testing.T, binary string, family string) {
	var requests atomic.Int32
	var downloads atomic.Int32
	var multiRequests atomic.Int32
	allStreamsReady := make(chan struct{})
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprint(buf, "HTTP/1.1 200 Connection Established\r\n\r\n")
		if buf.Flush() != nil {
			return
		}
		for {
			check, err := http.ReadRequest(buf.Reader)
			if err != nil {
				return
			}
			check.Body.Close()
			if check.URL.Path == "/download" {
				downloads.Add(1)
				switch check.URL.Query().Get("bytes") {
				case "125000000":
					stream := multiRequests.Add(1)
					if stream == 8 {
						close(allStreamsReady)
					}
					// The requests must be in flight together, through the
					// configured proxy, before the fixture sends any bytes.
					select {
					case <-allStreamsReady:
					case <-time.After(5 * time.Second):
						return
					}
					if stream == 1 {
						fmt.Fprint(buf, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n")
						_ = buf.Flush()
						return
					}
				case "25000000":
				default:
					return
				}
				body := strings.Repeat("a", 64000)
				fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Type: application/octet-stream\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
				_ = buf.Flush()
				return
			}
			if check.URL.Path != "/generate_204" {
				return
			}
			requests.Add(1)
			time.Sleep(25 * time.Millisecond)
			fmt.Fprint(buf, "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n")
			if buf.Flush() != nil {
				return
			}
		}
	}))
	if family == "tcp6" {
		proxy.Listener.Close()
		listener, err := net.Listen("tcp6", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback unavailable: %v", err)
		}
		proxy.Listener = listener
	}
	proxy.Start()
	defer proxy.Close()
	host, portText, err := net.SplitHostPort(proxy.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	runner := Runner{Binary: binary, TestURL: "http://example.test/generate_204", DownloadURL: "http://example.test/download"}
	proxies := []map[string]any{
		{"name": "local-fixture", "type": "http", "server": host, "port": port},
	}
	got, err := runner.Measure(ctx, proxies)
	if err != nil || len(got) != 1 || got[0].Status != "ok" || got[0].MS == 0 || requests.Load() == 0 {
		t.Fatalf("readings = %+v, requests = %d, err = %v", got, requests.Load(), err)
	}
	got, err = runner.MeasureDownload(ctx, proxies, 1, 0)
	if err != nil || len(got) != 1 || got[0].Status != "ok" || got[0].BytesPerSecond <= 0 || downloads.Load() != 1 {
		t.Fatalf("readings = %+v, downloads = %d, err = %v", got, downloads.Load(), err)
	}
	got, err = runner.MeasureDownload(ctx, proxies, 8, 1_000_000_000)
	if err != nil || len(got) != 1 || got[0].Status != "ok" || got[0].BytesPerSecond <= 0 ||
		multiRequests.Load() != 8 || downloads.Load() != 9 {
		t.Fatalf("readings = %+v, concurrent requests = %d, err = %v", got, multiRequests.Load(), err)
	}
}
