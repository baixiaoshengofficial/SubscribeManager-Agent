package main

import (
	"context"
	"errors"
	"maps"
	"math"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"subscribemanager-agent/internal/mihomo"
)

var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}
var globalIPv6 = netip.MustParsePrefix("2000::/3")
var supported = []string{"ss", "socks5", "vmess", "vless", "trojan", "hysteria2", "tuic", "anytls"}

func publicAddress(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" || ip.Is4In6() || (ip.Is6() && !globalIPv6.Contains(ip)) {
		return false
	}
	return !slices.ContainsFunc(reserved, func(prefix netip.Prefix) bool { return prefix.Contains(ip) })
}

func interfaceIPs() map[netip.Addr]bool {
	local := make(map[netip.Addr]bool)
	addresses, _ := net.InterfaceAddrs()
	for _, addr := range addresses {
		if prefix, err := netip.ParsePrefix(addr.String()); err == nil {
			local[prefix.Addr().Unmap()] = true
		}
	}
	return local
}

type addressResult struct {
	ip     netip.Addr
	status string
}

func resolve(ctx context.Context, host string, local map[netip.Addr]bool, peers func() tailnetPeers) addressResult {
	var addresses []netip.Addr
	if parsed, err := netip.ParseAddr(host); err == nil {
		addresses = []netip.Addr{parsed}
	} else {
		if strings.ContainsAny(host, "/\\@:#?% \t\r\n") || len(host) > 253 {
			return addressResult{status: "restricted"}
		}
		name := strings.TrimSuffix(strings.ToLower(host), ".")
		if !strings.Contains(name, ".") || strings.HasSuffix(name, ".ts.net") {
			addresses = peers().names[name]
		}
		if len(addresses) == 0 {
			if !strings.Contains(name, ".") {
				return addressResult{status: "restricted"}
			}
			query, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			addresses, err = net.DefaultResolver.LookupNetIP(query, "ip", host)
			if err != nil {
				return addressResult{status: "unreachable"}
			}
		}
	}
	var ipv6 netip.Addr
	for _, ip := range addresses {
		if local[ip] || !(publicAddress(ip) || (tailnetAddress(ip) && peers().addresses[ip])) {
			continue
		}
		if ip.Is4() {
			return addressResult{ip: ip}
		}
		if !ipv6.IsValid() {
			ipv6 = ip
		}
	}
	if ipv6.IsValid() {
		return addressResult{ip: ipv6}
	}
	return addressResult{status: "restricted"}
}

func performJob(ctx context.Context, targets []target, measure measureFunc) ([]result, error) {
	if len(targets) == 0 || len(targets) > 16 {
		return nil, errors.New("测速任务格式不正确")
	}
	seen := make(map[int64]bool)
	local := interfaceIPs()
	peers := sync.OnceValue(func() tailnetPeers { return localTailnet(ctx) })
	results := make([]result, 0, len(targets))
	// Each distinct hostname is resolved once, in parallel within the job limit.
	pending := make(map[string]*addressResult)
	type candidate struct {
		target
		host, kind string
	}
	var candidates []candidate
	var proxies []map[string]any
	var ids []int64
	for _, target := range targets {
		if target.NodeID < 1 || seen[target.NodeID] {
			return nil, errors.New("测速任务包含不正确的节点")
		}
		seen[target.NodeID] = true
		host, _ := target.Proxy["server"].(string)
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
		kind, _ := target.Proxy["type"].(string)
		port, _ := target.Proxy["port"].(float64)
		_, dialer := target.Proxy["dialer-proxy"]
		if target.Status == "invalid" || host == "" || !slices.Contains(supported, kind) ||
			port < 1 || port > 65535 || math.Trunc(port) != port || dialer {
			results = append(results, result{target.NodeID, mihomo.Reading{Status: "invalid"}})
			continue
		}
		pending[host] = new(addressResult)
		candidates = append(candidates, candidate{target, host, kind})
	}
	var lookups sync.WaitGroup
	for host, address := range pending {
		lookups.Add(1)
		go func() {
			defer lookups.Done()
			*address = resolve(ctx, host, local, peers)
		}()
	}
	lookups.Wait()
	for _, item := range candidates {
		target, host, kind := item.target, item.host, item.kind
		address := pending[host]
		if !address.ip.IsValid() {
			results = append(results, result{target.NodeID, mihomo.Reading{Status: address.status}})
			continue
		}
		proxy := maps.Clone(target.Proxy)
		proxy["server"], proxy["name"] = address.ip.String(), "node-"+strconv.FormatInt(target.NodeID, 10)
		if _, err := netip.ParseAddr(host); err != nil && proxy["servername"] == nil && proxy["sni"] == nil {
			switch kind {
			case "vmess", "vless":
				if proxy["tls"] == true {
					proxy["servername"] = host
				}
			case "trojan", "anytls", "hysteria2", "tuic":
				proxy["sni"] = host
			}
		}
		proxies, ids = append(proxies, proxy), append(ids, target.NodeID)
	}
	if len(proxies) == 0 {
		return results, nil
	}
	readings, err := measure(ctx, proxies)
	if err != nil {
		return nil, err
	}
	if len(readings) != len(ids) {
		return nil, errors.New("Mihomo 返回的测速结果不完整")
	}
	for i, reading := range readings {
		results = append(results, result{ids[i], reading})
	}
	return results, nil
}
