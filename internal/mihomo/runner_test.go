package mihomo

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestMeasureWithMihomo(t *testing.T) {
	binary := os.Getenv("MIHOMO_TEST_BIN")
	if binary == "" {
		t.Skip("set MIHOMO_TEST_BIN to exercise a real Mihomo process")
	}
	var requests atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			if err != nil || check.URL.Path != "/generate_204" {
				return
			}
			check.Body.Close()
			requests.Add(1)
			time.Sleep(25 * time.Millisecond)
			fmt.Fprint(buf, "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n")
			if buf.Flush() != nil {
				return
			}
		}
	}))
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
	got, err := (Runner{Binary: binary, TestURL: "http://example.test/generate_204"}).Measure(ctx, []map[string]any{
		{"name": "local-fixture", "type": "http", "server": host, "port": port},
	})
	if err != nil || len(got) != 1 || got[0].Status != "ok" || got[0].MS == 0 || requests.Load() == 0 {
		t.Fatalf("readings = %+v, requests = %d, err = %v", got, requests.Load(), err)
	}
}
