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
	ips    []netip.Addr
	status string
}

type addressPolicy struct {
	local, private map[netip.Addr]bool
	peers          func() tailnetPeers
}

func privateHost(ip netip.Addr) bool {
	return ip.Zone() == "" && !ip.Is4In6() && ip.IsPrivate() &&
		(!tailIPv6.Contains(ip) || tailnetAddress(ip))
}

func parsePrivateHosts(raw string) (map[netip.Addr]bool, error) {
	hosts := make(map[netip.Addr]bool)
	for _, entry := range strings.Split(raw, ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		ip, err := netip.ParseAddr(entry)
		if err != nil || !privateHost(ip) {
			return nil, errors.New("--allow-private 只接受以逗号分隔的内网 IP 地址")
		}
		hosts[ip] = true
	}
	return hosts, nil
}

func (policy addressPolicy) allows(ctx context.Context, ip netip.Addr) bool {
	if policy.local[ip] {
		return false
	}
	return publicAddress(ip) || policy.private[ip] ||
		(tailnetAddress(ip) && policy.peers().addresses[ip]) ||
		(privateHost(ip) && policy.peers().allowsPrivate(ctx, ip))
}

func resolve(ctx context.Context, host string, policy addressPolicy) addressResult {
	var addresses []netip.Addr
	if parsed, err := netip.ParseAddr(host); err == nil {
		addresses = []netip.Addr{parsed}
	} else {
		if strings.ContainsAny(host, "/\\@:#?% \t\r\n") || len(host) > 253 {
			return addressResult{status: "restricted"}
		}
		name := strings.TrimSuffix(strings.ToLower(host), ".")
		if !strings.Contains(name, ".") || strings.HasSuffix(name, ".ts.net") {
			addresses = policy.peers().names[name]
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
	allowed := permittedAddresses(ctx, addresses, policy)
	if len(allowed) == 0 {
		return addressResult{status: "restricted"}
	}
	return addressResult{ips: allowed}
}

func permittedAddresses(ctx context.Context, addresses []netip.Addr, policy addressPolicy) []netip.Addr {
	const perFamily = 2
	var ipv4, ipv6 []netip.Addr
	seen := make(map[netip.Addr]bool)
	for _, ip := range addresses {
		family := &ipv4
		if ip.Is6() {
			family = &ipv6
		}
		if len(*family) == perFamily || seen[ip] || !policy.allows(ctx, ip) {
			continue
		}
		seen[ip] = true
		*family = append(*family, ip)
		if len(ipv4) == perFamily && len(ipv6) == perFamily {
			break
		}
	}
	allowed := make([]netip.Addr, 0, len(ipv4)+len(ipv6))
	for i := 0; i < perFamily; i++ {
		if i < len(ipv4) {
			allowed = append(allowed, ipv4[i])
		}
		if i < len(ipv6) {
			allowed = append(allowed, ipv6[i])
		}
	}
	return allowed
}

func performJob(ctx context.Context, targets []target, method string, measure measureFunc, private map[netip.Addr]bool) ([]result, error) {
	if len(targets) == 0 || len(targets) > 16 {
		return nil, errors.New("测速任务格式不正确")
	}
	seen := make(map[int64]bool)
	policy := addressPolicy{local: interfaceIPs(), private: private, peers: sync.OnceValue(func() tailnetPeers { return localTailnet(ctx) })}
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
		if method == methodTCP {
			transport, _ := target.Proxy["network"].(string)
			if kind == "tuic" || kind == "hysteria2" || transport == "quic" || transport == "kcp" {
				results = append(results, result{target.NodeID, mihomo.Reading{Status: "unsupported"}})
				continue
			}
		}
		pending[host] = new(addressResult)
		candidates = append(candidates, candidate{target, host, kind})
	}
	var lookups sync.WaitGroup
	for host, address := range pending {
		lookups.Add(1)
		go func() {
			defer lookups.Done()
			*address = resolve(ctx, host, policy)
		}()
	}
	lookups.Wait()
	for _, item := range candidates {
		target, host, kind := item.target, item.host, item.kind
		address := pending[host]
		if len(address.ips) == 0 {
			results = append(results, result{target.NodeID, mihomo.Reading{Status: address.status}})
			continue
		}
		proxy := maps.Clone(target.Proxy)
		name := "node-" + strconv.FormatInt(target.NodeID, 10)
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
		for index, ip := range address.ips {
			variant := maps.Clone(proxy)
			variant["server"], variant["name"] = ip.String(), name
			if index > 0 {
				variant["name"] = name + "-" + strconv.Itoa(index+1)
			}
			proxies, ids = append(proxies, variant), append(ids, target.NodeID)
		}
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
	best := make(map[int64]mihomo.Reading)
	for i, reading := range readings {
		id := ids[i]
		previous, found := best[id]
		if !found || prefersReading(reading, previous) {
			best[id] = reading
		}
	}
	for _, item := range candidates {
		if reading, ok := best[item.NodeID]; ok {
			results = append(results, result{item.NodeID, reading})
		}
	}
	return results, nil
}

func prefersReading(next, previous mihomo.Reading) bool {
	if previous.Status == "ok" {
		return next.Status == "ok" && next.MS < previous.MS
	}
	return next.Status == "ok" || next.Status == "probe_failed" ||
		(next.Status == "timeout" && previous.Status == "unreachable")
}
