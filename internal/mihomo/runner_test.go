package mihomo

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMeasureTriesAnotherProbeURL(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rejected":
			w.WriteHeader(http.StatusForbidden)
		case "/ok":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer proxy.Close()
	endpoint, _ := url.Parse(proxy.URL)
	first := latencyTarget{"http://test.example/rejected", http.StatusNoContent}
	got := measureLatency(context.Background(), endpoint, []latencyTarget{first})
	if got.Status != "probe_failed" || got.Stage != "site_http" || got.HTTPStatus != http.StatusForbidden {
		t.Fatalf("rejected probe = %+v", got)
	}
	second := latencyTarget{"http://test.example/ok", http.StatusNoContent}
	if got = measureLatency(context.Background(), endpoint, []latencyTarget{first, second}); got.Status != "ok" {
		t.Fatalf("fallback probe = %+v", got)
	}
}

func TestDownloadUsesBoundedRequests(t *testing.T) {
	var mu sync.Mutex
	var sizes []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := r.URL.Query().Get("bytes")
		mu.Lock()
		sizes = append(sizes, n)
		mu.Unlock()
		count, _ := strconv.Atoi(n)
		if count > maxRequestBytes {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", n)
		chunk := make([]byte, count)
		_, _ = w.Write(chunk)
	}))
	defer proxy.Close()
	endpoint, _ := url.Parse(proxy.URL)
	const budget = 32_000_000
	reading, bytes := measureDownload(context.Background(), endpoint, "http://test.example/download", 1, budget)
	mu.Lock()
	defer mu.Unlock()
	if reading.Status != "ok" || bytes != budget || strings.Join(sizes, ",") != "25000000,7000000" {
		t.Fatalf("reading = %+v, bytes = %d, sizes = %v", reading, bytes, sizes)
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
				if check.URL.Query().Get("bytes") != "25000000" {
					fmt.Fprint(buf, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
					_ = buf.Flush()
					return
				}
				if check.URL.Query().Get("case") == "multi" {
					stream := multiRequests.Add(1)
					if stream == 8 {
						close(allStreamsReady)
					}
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
	runner.DownloadURL += "?case=multi"
	got, err = runner.MeasureDownload(ctx, proxies, 8, 1_000_000_000)
	if err != nil || len(got) != 1 || got[0].Status != "ok" || got[0].BytesPerSecond <= 0 ||
		multiRequests.Load() != 8 || downloads.Load() != 9 {
		t.Fatalf("readings = %+v, concurrent requests = %d, err = %v", got, multiRequests.Load(), err)
	}
}
