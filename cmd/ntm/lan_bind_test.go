package main

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"
)

func TestLANDialRequiresApprovedDestination(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	dial := lanDialContext(map[string]net.IP{"127.0.0.1": net.ParseIP("127.0.0.1")})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn, err := dial(ctx, "tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if _, err := dial(ctx, "tcp", "127.0.0.2:1234"); err == nil {
		t.Fatal("unmapped destination accepted")
	}
	if lanDialContext(nil) != nil {
		t.Fatal("default networking changed")
	}
}

func TestLANSourceMapUsesOnlyLocalAdvertisedAddresses(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var local string
	for _, addr := range addrs {
		ip, _, err := net.ParseCIDR(addr.String())
		if err == nil && ip.To4() != nil && ip.IsPrivate() {
			local = ip.String()
			break
		}
	}
	if local == "" {
		t.Skip("no private IPv4 interface")
	}
	remote := "10.254.254.253"
	if local == remote {
		remote = "10.254.254.252"
	}
	raw, _ := json.Marshal(map[string]string{remote: local})
	t.Setenv("NTM_LAN_SOURCE_MAP", string(raw))
	cfg := config{Origin: "https://" + net.JoinHostPort(local, "18543")}
	sources, listeners, err := lanSourcesFromEnv(cfg)
	if err != nil || !sources[remote].Equal(net.ParseIP(local)) || len(listeners) != 1 ||
		listeners[0] != net.JoinHostPort(local, "18543") {
		t.Fatal("valid local source rejected", err)
	}
	cfg.Origin = "https://0.0.0.0:18543"
	if _, _, err := lanSourcesFromEnv(cfg); err == nil {
		t.Fatal("wildcard listener accepted")
	}
}

func TestLANSourceMapRejectsInvalidOrNonlocalSources(t *testing.T) {
	for _, value := range []string{
		"invalid", "{}", `{"8.8.8.8":"192.168.1.2"}`,
		`{"192.168.1.3":"0.0.0.0"}`,
		`{"192.168.1.3":"10.254.254.254"}`,
	} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("NTM_LAN_SOURCE_MAP", value)
			if _, _, err := lanSourcesFromEnv(config{}); err == nil {
				t.Fatal("invalid map accepted")
			}
		})
	}
}
