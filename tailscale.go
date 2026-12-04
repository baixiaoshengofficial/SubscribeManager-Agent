package main

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

var (
	tailIPv4      = netip.MustParsePrefix("100.64.0.0/10")
	tailIPv6      = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	tailServiceV4 = []netip.Prefix{
		netip.MustParsePrefix("100.100.0.0/24"),
		netip.MustParsePrefix("100.100.100.0/24"),
		netip.MustParsePrefix("100.115.92.0/23"),
	}
	tailServiceV6 = netip.MustParseAddr("fd7a:115c:a1e0::53")
)

type tailnetPeers struct {
	addresses map[netip.Addr]bool
	names     map[string][]netip.Addr
	subnets   []netip.Prefix
	localIPs  []netip.Addr
}

func tailnetAddress(ip netip.Addr) bool {
	if ip.Zone() != "" || ip.Is4In6() {
		return false
	}
	if tailIPv6.Contains(ip) {
		return ip != tailServiceV6
	}
	if !tailIPv4.Contains(ip) {
		return false
	}
	for _, reserved := range tailServiceV4 {
		if reserved.Contains(ip) {
			return false
		}
	}
	return true
}

func tailscaleCLI() (string, error) {
	file, err := exec.LookPath("tailscale")
	if err == nil {
		return file, nil
	}
	switch runtime.GOOS {
	case "darwin":
		return exec.LookPath("/Applications/Tailscale.app/Contents/MacOS/Tailscale")
	case "windows":
		if programs := os.Getenv("ProgramFiles"); programs != "" {
			return exec.LookPath(filepath.Join(programs, "Tailscale", "tailscale.exe"))
		}
	}
	return "", err
}

func localTailnet(ctx context.Context) tailnetPeers {
	file, err := tailscaleCLI()
	if err != nil {
		return tailnetPeers{}
	}
	query, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(query, file, "status", "--json")
	if runtime.GOOS == "darwin" {
		cmd.Env = append(os.Environ(), "TAILSCALE_BE_CLI=1")
	}
	body, err := cmd.Output()
	if err != nil {
		return tailnetPeers{}
	}
	return parseTailnet(body)
}

func parseTailnet(body []byte) tailnetPeers {
	var status struct {
		BackendState string
		TUN          bool
		TailscaleIPs []netip.Addr
		Peer         map[string]struct {
			DNSName       string
			TailscaleIPs  []netip.Addr
			PrimaryRoutes []netip.Prefix
		}
	}
	if err := json.Unmarshal(body, &status); err != nil || status.BackendState != "Running" || !status.TUN {
		return tailnetPeers{}
	}
	peers := tailnetPeers{addresses: make(map[netip.Addr]bool), names: make(map[string][]netip.Addr), localIPs: status.TailscaleIPs}
	remember := func(name string, addresses []netip.Addr) {
		if _, exists := peers.names[name]; exists {
			peers.names[name] = nil
		} else {
			peers.names[name] = addresses
		}
	}
	for _, peer := range status.Peer {
		peers.subnets = append(peers.subnets, peer.PrimaryRoutes...)
		var addresses []netip.Addr
		for _, ip := range peer.TailscaleIPs {
			if tailnetAddress(ip) {
				peers.addresses[ip] = true
				addresses = append(addresses, ip)
			}
		}
		name := strings.TrimSuffix(strings.ToLower(peer.DNSName), ".")
		if name == "" || len(addresses) == 0 {
			continue
		}
		remember(name, addresses)
		if short, _, qualified := strings.Cut(name, "."); qualified {
			remember(short, addresses)
		}
	}
	return peers
}

// The primary route advertised by a peer is not sufficient. Linux can prefer
// a local route or ignore advertised routes, so inspect its selected interface.
func (peers tailnetPeers) routesTo(ctx context.Context, ip netip.Addr) bool {
	if runtime.GOOS != "linux" || len(peers.localIPs) == 0 || !slices.ContainsFunc(peers.subnets, func(prefix netip.Prefix) bool {
		return prefix.Bits() > 0 && prefix.Contains(ip)
	}) {
		return false
	}
	lookup, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	out, err := exec.CommandContext(lookup, "ip", "route", "get", ip.String()).Output()
	if err != nil {
		return false
	}
	fields := strings.Fields(string(out))
	device := slices.Index(fields, "dev")
	if device < 0 || device+1 >= len(fields) {
		return false
	}
	tunnel, err := net.InterfaceByName(fields[device+1])
	if err != nil || tunnel.Flags&net.FlagUp == 0 {
		return false
	}
	addresses, _ := tunnel.Addrs()
	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address.String())
		if err == nil && slices.Contains(peers.localIPs, prefix.Addr().Unmap()) {
			return true
		}
	}
	return false
}
