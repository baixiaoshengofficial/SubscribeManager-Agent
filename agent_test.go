package main

import (
	"context"
	"errors"
	"net/netip"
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
	got, err := performJob(context.Background(), targets, func(_ context.Context, _ []map[string]any) ([]mihomo.Reading, error) {
		return nil, errors.New("restricted and invalid nodes must stay out of Mihomo")
	})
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
	got, err := performJob(context.Background(), []target{{NodeID: 8, Proxy: original}}, func(_ context.Context, config []map[string]any) ([]mihomo.Reading, error) {
		if len(config) != 1 || config[0]["server"] != "1.1.1.1" || config[0]["name"] != "node-8" {
			return nil, errors.New("invalid Mihomo config")
		}
		return []mihomo.Reading{{Status: "ok", MS: 190}}, nil
	})
	if err != nil || len(got) != 1 || got[0].NodeID != 8 || got[0].MS != 190 || original["name"] != "名" {
		t.Fatalf("results = %+v, err = %v, original = %+v", got, err, original)
	}
}
