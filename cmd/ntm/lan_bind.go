package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"time"
)

// LAN source binding is opt-in. It requires the process to see the actual
// private LAN addresses (for example in a separately approved host-network
// deployment). Bridge containers must not silently fall back to another NIC.
func lanSourcesFromEnv(cfg config) (map[string]net.IP, []string, error) {
	raw := os.Getenv("NTM_LAN_SOURCE_MAP")
	if raw == "" {
		return nil, nil, nil
	}
	var pairs map[string]string
	if json.Unmarshal([]byte(raw), &pairs) != nil || len(pairs) < 1 || len(pairs) > 16 {
		return nil, nil, errors.New("invalid LAN source map")
	}
	interfaces, err := net.InterfaceAddrs()
	if err != nil {
		return nil, nil, err
	}
	local := map[string]bool{}
	for _, addr := range interfaces {
		if ip, _, err := net.ParseCIDR(addr.String()); err == nil {
			local[ip.String()] = true
		}
	}
	sources := make(map[string]net.IP, len(pairs))
	used := map[string]bool{}
	for destination, source := range pairs {
		dst, src := net.ParseIP(destination), net.ParseIP(source)
		if dst == nil || src == nil || dst.To4() == nil || src.To4() == nil ||
			!dst.IsPrivate() || !src.IsPrivate() || !local[source] || used[source] || destination == source {
			return nil, nil, errors.New("LAN source map requires distinct local private IPv4 addresses")
		}
		sources[destination] = src
		used[source] = true
	}
	origins := append([]string{cfg.Origin}, cfg.AlternateOrigins...)
	listeners := make([]string, 0, len(origins))
	for _, origin := range origins {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" || u.Port() == "" || !used[u.Hostname()] {
			return nil, nil, errors.New("each advertised origin must use a mapped local LAN address")
		}
		listeners = append(listeners, net.JoinHostPort(u.Hostname(), u.Port()))
	}
	if len(used) != len(origins) {
		return nil, nil, errors.New("LAN source map must match advertised origins")
	}
	return sources, listeners, nil
}

func lanDialContext(sources map[string]net.IP) func(context.Context, string, string) (net.Conn, error) {
	if len(sources) == 0 {
		return nil
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil || sources[host] == nil || (network != "tcp" && network != "tcp4") {
			return nil, errors.New("peer address has no approved LAN source")
		}
		dialer := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second,
			LocalAddr: &net.TCPAddr{IP: sources[host]}}
		return dialer.DialContext(ctx, "tcp4", address)
	}
}
