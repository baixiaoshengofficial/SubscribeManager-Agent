package main

import (
	"context"
	"errors"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"subscribemanager-agent/internal/mihomo"
)

func TestEndpoint(t *testing.T) {
	token := "12345678-1234-1234-1234-123456789abc." + strings.Repeat("x", 43)
	endpoint, err := endpointFor("https://subscribe.example.com:9443/ignored?x=3", token)
	if err != nil || endpoint != "wss://subscribe.example.com:9443/api/latency-device/socket" {
		t.Fatalf("endpoint = %q, err = %v", endpoint, err)
	}
	for _, invalid := range []string{"http://subscribe.example.com", "https://user@subscribe.example.com", "subscribe.example.com"} {
		if _, err := endpointFor(invalid, token); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}

func TestProbeRejectsLocalNodes(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "10.0.0.10", "100.100.100.200", "169.254.169.254",
		"168.63.129.16", "192.168.3.4", "::1", "::ffff:127.0.0.1", "fe80::1", "fd00::1", "2002:7f00:1::1"} {
		if publicAddress(netip.MustParseAddr(address)) {
			t.Errorf("accepted reserved address %s", address)
		}
	}
	targets := []target{
		{NodeID: 1, Proxy: map[string]any{"type": "ss", "server": "127.0.0.1", "port": float64(443)}},
		{NodeID: 2, Status: "invalid"},
	}
	got, err := performJob(context.Background(), targets, methodProxy, func(_ context.Context, _ []map[string]any) ([]mihomo.Reading, error) {
		return nil, errors.New("restricted and invalid nodes must stay out of Mihomo")
	}, nil)
	status := make(map[int64]string)
	for _, reading := range got {
		status[reading.NodeID] = reading.Status
	}
	if err != nil || len(got) != 2 || status[1] != "restricted" || status[2] != "invalid" {
		t.Fatalf("results = %+v, err = %v", got, err)
	}
}

func TestProbeUsesValidatedAddresses(t *testing.T) {
	original := map[string]any{"name": "名", "type": "ss", "server": "1.1.1.1", "port": float64(443)}
	got, err := performJob(context.Background(), []target{{NodeID: 8, Proxy: original}}, methodProxy, func(_ context.Context, config []map[string]any) ([]mihomo.Reading, error) {
		if len(config) != 1 || config[0]["server"] != "1.1.1.1" || config[0]["name"] != "node-8" {
			return nil, errors.New("invalid Mihomo config")
		}
		return []mihomo.Reading{{Status: "ok", MS: 190}}, nil
	}, nil)
	if err != nil || len(got) != 1 || got[0].NodeID != 8 || got[0].MS != 190 || original["name"] != "名" {
		t.Fatalf("results = %+v, err = %v, original = %+v", got, err, original)
	}
}

func TestProbeAcceptsOnlyKnownTailnetPeers(t *testing.T) {
	peers := parseTailnet([]byte(`{
		"BackendState": "Running", "TUN": true,
		"Peer": {
			"first": {"DNSName": "router.home.ts.net.", "TailscaleIPs": ["100.83.10.11", "fd7a:115c:a1e0::11"]},
			"second": {"DNSName": "router.other.ts.net.", "TailscaleIPs": ["100.83.10.12"]},
			"third": {"DNSName": "proxy.home.ts.net.", "TailscaleIPs": ["100.83.10.13"]},
			"services": {"TailscaleIPs": ["100.100.100.100", "fd7a:115c:a1e0::53", "192.168.10.2"]}
		}
	}`))
	local := map[netip.Addr]bool{netip.MustParseAddr("100.83.10.12"): true}
	for _, entry := range []struct{ host, accepted string }{
		{"100.83.10.11", "100.83.10.11"},
		{"fd7a:115c:a1e0::11", "fd7a:115c:a1e0::11"},
		{"ROUTER.home.ts.net.", "100.83.10.11"},
		{"proxy", "100.83.10.13"},
		{"router", ""},
		{"100.83.10.12", ""},
		{"100.83.10.14", ""},
		{"100.100.100.100", ""},
		{"fd7a:115c:a1e0::53", ""},
		{"192.168.10.2", ""},
	} {
		got := resolve(context.Background(), entry.host, addressPolicy{local: local, peers: func() tailnetPeers { return peers }})
		if len(got.ips) == 0 && entry.accepted == "" && got.status == "restricted" {
			continue
		}
		if len(got.ips) == 0 || got.ips[0].String() != entry.accepted {
			t.Errorf("%s resolved to %v, want %q", entry.host, got, entry.accepted)
		}
	}
}

func TestTailnetNeedsSystemTunnel(t *testing.T) {
	for _, state := range []string{
		`"BackendState":"Stopped","TUN":true`,
		`"BackendState":"Running","TUN":false`,
	} {
		peers := parseTailnet([]byte(`{` + state + `,"Peer":{"peer":{"TailscaleIPs":["100.83.10.11"]}}}`))
		if len(peers.addresses) != 0 {
			t.Fatalf("tailnet addresses available with %s", state)
		}
	}
}

func TestProbeKeepsAnAlternateAddressPerFamily(t *testing.T) {
	raw := []string{"2606:4700::1111", "8.8.8.8", "2606:4700::1111", "1.1.1.1", "2001:4860::8888", "10.0.0.8"}
	var ips []netip.Addr
	for _, address := range raw {
		ips = append(ips, netip.MustParseAddr(address))
	}
	policy := addressPolicy{peers: func() tailnetPeers { return tailnetPeers{} }}
	got := permittedAddresses(context.Background(), ips, policy)
	want := []netip.Addr{ips[1], ips[0], ips[3], ips[4]}
	if len(got) != len(want) {
		t.Fatalf("addresses = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("addresses = %v, want %v", got, want)
		}
	}
}

func TestIPv6PingReplyMatchesCanonicalAddress(t *testing.T) {
	ip := netip.MustParseAddr("2606:4700::1111")
	for _, line := range []string{
		"64 bytes from 2606:4700:0000:0000:0000:0000:0000:1111: icmp_seq=1 time=2.2 ms",
		"Reply from 2606:4700::1111: time=2ms",
		"64 bytes from endpoint.example (2606:4700::1111): icmp_seq=1 time=2.2 ms",
	} {
		if !pingReplyFrom(line, ip) {
			t.Errorf("did not match %q", line)
		}
	}
	if pingReplyFrom("64 bytes from 2606:4700::11112: time=2ms", ip) {
		t.Fatal("matched an address that only shares the requested address's prefix")
	}
}

func TestTailnetRecognizesOnlyCurrentDirectLANEndpoints(t *testing.T) {
	peers := parseTailnet([]byte(`{
		"BackendState": "Running", "TUN": true,
		"TailscaleIPs": ["100.83.10.10"],
		"Peer": {
			"direct": {
				"TailscaleIPs": ["100.83.10.11"], "Addrs": ["192.168.10.99:41641"],
				"CurAddr": "192.168.10.11:41641", "Relay": "fra", "Active": true, "InNetworkMap": true
			},
			"ipv6": {
				"TailscaleIPs": ["100.83.10.12"], "CurAddr": "[fd12:3456::12]:41641",
				"Active": true, "InNetworkMap": true
			},
			"relay": {
				"TailscaleIPs": ["100.83.10.13"], "CurAddr": "192.168.10.13:41641",
				"PeerRelay": "relay", "Active": true, "InNetworkMap": true
			},
			"inactive": {
				"TailscaleIPs": ["100.83.10.14"], "CurAddr": "192.168.10.14:41641", "InNetworkMap": true
			},
			"expired": {
				"TailscaleIPs": ["100.83.10.15"], "CurAddr": "192.168.10.15:41641",
				"Active": true, "InNetworkMap": true, "Expired": true
			},
			"unknown": {
				"TailscaleIPs": ["100.83.10.16"], "CurAddr": "192.168.10.16:41641", "Active": true
			},
			"service": {
				"TailscaleIPs": ["100.100.100.100"], "CurAddr": "192.168.10.17:41641",
				"Active": true, "InNetworkMap": true
			},
			"tailnet-endpoint": {
				"TailscaleIPs": ["100.83.10.18"], "CurAddr": "[fd7a:115c:a1e0::99]:41641",
				"Active": true, "InNetworkMap": true
			}
		}
	}`))
	want := map[netip.Addr]bool{
		netip.MustParseAddr("192.168.10.11"): true,
		netip.MustParseAddr("fd12:3456::12"): true,
	}
	if !maps.Equal(peers.directLAN, want) {
		t.Fatalf("direct LAN addresses = %v, want %v", peers.directLAN, want)
	}
}

func TestProbeUsesPrivateOptInAndDualStackFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the local CLI fixture is a shell script")
	}
	for _, disallowed := range []string{"127.0.0.1", "169.254.169.254", "100.100.100.100", "fd7a:115c:a1e0::53", "192.168.1.0/24"} {
		if _, err := parsePrivateHosts(disallowed); err == nil {
			t.Errorf("accepted explicit address %q", disallowed)
		}
	}
	private, err := parsePrivateHosts("192.168.1.4")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(`#!/bin/sh
echo '{"BackendState":"Running","TUN":true,"Peer":{"peer":{"DNSName":"relay.fixture.ts.net.","TailscaleIPs":["100.85.11.44","fd7a:115c:a1e0::44"]}}}'
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	targets := []target{
		{NodeID: 1, Proxy: map[string]any{"type": "vless", "server": "relay.fixture.ts.net", "port": float64(443), "tls": true}},
		{NodeID: 2, Proxy: map[string]any{"type": "ss", "server": "192.168.1.4", "port": float64(8443)}},
		{NodeID: 3, Proxy: map[string]any{"type": "ss", "server": "192.168.1.5", "port": float64(8443)}},
	}
	results, err := performJob(context.Background(), targets, methodProxy, func(_ context.Context, proxies []map[string]any) ([]mihomo.Reading, error) {
		if len(proxies) != 3 || proxies[0]["server"] != "100.85.11.44" ||
			proxies[1]["server"] != "fd7a:115c:a1e0::44" || proxies[2]["server"] != "192.168.1.4" ||
			proxies[1]["servername"] != "relay.fixture.ts.net" {
			return nil, errors.New("invalid or unpinned addresses in Mihomo request")
		}
		return []mihomo.Reading{
			{Status: "unreachable"}, {Status: "ok", MS: 89}, {Status: "ok", MS: 32},
		}, nil
	}, private)
	if err != nil || len(results) != 3 {
		t.Fatalf("got %+v, %v", results, err)
	}
	byID := make(map[int64]mihomo.Reading)
	for _, result := range results {
		byID[result.NodeID] = result.Reading
	}
	if byID[1].MS != 89 || byID[2].MS != 32 || byID[3].Status != "restricted" {
		t.Fatalf("unexpected results %+v", byID)
	}
}
