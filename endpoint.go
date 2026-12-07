package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"subscribemanager-agent/internal/mihomo"
)

const (
	methodProxy    = "proxy"
	methodTCP      = "tcp"
	methodICMP     = "icmp"
	methodDownload = "download"
	methodMulti    = "download-multi"
)

func measureEndpoints(ctx context.Context, method string, proxies []map[string]any) ([]mihomo.Reading, error) {
	readings := make([]mihomo.Reading, len(proxies))
	var group sync.WaitGroup
	for i, proxy := range proxies {
		group.Add(1)
		go func() {
			defer group.Done()
			host := proxy["server"].(string)
			probe, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			if method == methodTCP {
				port := strconv.Itoa(int(proxy["port"].(float64)))
				readings[i] = tcpPing(probe, net.JoinHostPort(host, port))
				return
			}
			readings[i] = icmpPing(probe, netip.MustParseAddr(host))
		}()
	}
	group.Wait()
	return readings, nil
}

func tcpPing(ctx context.Context, address string) mihomo.Reading {
	start := time.Now()
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return mihomo.Reading{Status: "timeout"}
		}
		return mihomo.Reading{Status: "unreachable"}
	}
	defer conn.Close()
	return mihomo.Reading{Status: "ok", MS: int(time.Since(start).Milliseconds())}
}

var pingTime = regexp.MustCompile(`[=<][ \t]*([0-9]+(?:[.,][0-9]+)?)[ \t]*ms\b`)

func icmpPing(ctx context.Context, ip netip.Addr) mihomo.Reading {
	command := "ping"
	args := []string{"-n", "-c", "1"}
	switch runtime.GOOS {
	case "windows":
		args = []string{"-n", "1", "-w", "2600"}
	case "darwin":
		if ip.Is6() {
			command = "ping6"
		}
	case "linux":
		if ip.Is6() {
			if _, err := exec.LookPath("ping6"); err == nil {
				command = "ping6"
			} else {
				args = append(args, "-6")
			}
		}
	}
	cmd := exec.CommandContext(ctx, command, append(args, ip.String())...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return mihomo.Reading{Status: "timeout"}
	}
	if err != nil {
		var exit *exec.ExitError
		message := strings.ToLower(string(out))
		if !errors.As(err, &exit) || strings.Contains(message, "not permitted") ||
			strings.Contains(message, "permission denied") || strings.Contains(message, "invalid option") {
			return mihomo.Reading{Status: "unavailable"}
		}
		return mihomo.Reading{Status: "unreachable"}
	}
	for _, line := range strings.Split(string(out), "\n") {
		// Native ping may exit successfully for a destination-unreachable
		// reply. Require a reply line with the target IP and a measured RTT.
		if !pingReplyFrom(line, ip) {
			continue
		}
		match := pingTime.FindStringSubmatch(line)
		if len(match) == 2 {
			ms, err := strconv.ParseFloat(strings.ReplaceAll(match[1], ",", "."), 64)
			if err == nil {
				return mihomo.Reading{Status: "ok", MS: int(ms + 0.5)}
			}
		}
	}
	return mihomo.Reading{Status: "unreachable"}
}

func pingReplyFrom(line string, ip netip.Addr) bool {
	for _, field := range strings.Fields(line) {
		for _, address := range []string{field, strings.TrimSuffix(field, ":")} {
			if parsed, err := netip.ParseAddr(strings.Trim(address, "()[]")); err == nil && parsed.Unmap() == ip.Unmap() {
				return true
			}
		}
	}
	return false
}
