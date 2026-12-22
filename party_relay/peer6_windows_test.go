//go:build windows

package main

import (
	"net"
	"net/netip"
	"os"
	"testing"
	"time"
)

func TestPeerOnlyWindowsIPv6(t *testing.T) {
	if os.Getenv("NINETYUS_TEST_IPV6_ALT") == "" {
		t.Skip("two local addresses required")
	}
	rows, _ := net.InterfaceAddrs()
	own := map[netip.Addr]bool{}
	for _, x := range rows {
		if addr, ok := x.(*net.IPNet); ok {
			ip, _ := netip.AddrFromSlice(addr.IP)
			if global6(ip) {
				own[ip] = true
			}
		}
	}
	if len(own) < 2 {
		t.Skip("requires two IPv6 addresses on this host")
	}
	m := newRecoveryMesh(t, 2, -1, true)
	seen := 0
	m.s.registry.mu.RLock()
	for _, s := range m.s.registry.byID {
		if own[s.peer6] {
			seen++
		}
	}
	m.s.registry.mu.RUnlock()
	if seen != 2 {
		t.Fatalf("negotiated v6 endpoints %d", seen)
	}
	m.waitPairs(t, 1, 0, 0, 0)
	if m.s.peerMetrics.snapshot()["ipv6_both_verified"] != 1 {
		t.Fatal("did not select v6")
	}
	for i := byte(0); i < 12; i++ {
		m.spin(t, 300*time.Millisecond)
		if m.burst(t, i) != 4 {
			t.Fatal("missing")
		}
	}
	m.noRelay(t)
	t.Log("IPv4-only loopback signaller, verified local IPv6 pair, 48 exact deliveries, no server forwarding")
}

func TestPeerOnlyWindowsDualStack(t *testing.T) {
	if os.Getenv("NINETYUS_TEST_IPV6_ALT") == "" {
		t.Skip("two local addresses required")
	}
	rows, _ := net.InterfaceAddrs()
	own := map[netip.Addr]bool{}
	for _, x := range rows {
		if addr, ok := x.(*net.IPNet); ok {
			ip, _ := netip.AddrFromSlice(addr.IP)
			if global6(ip) {
				own[ip] = true
			}
		}
	}
	if len(own) < 2 {
		t.Skip("requires two IPv6 addresses on this host")
	}
	m := newRecoveryMesh(t, 4, -1, true)
	seen := 0
	m.s.registry.mu.RLock()
	for _, s := range m.s.registry.byID {
		if own[s.peer6] {
			seen++
		}
	}
	m.s.registry.mu.RUnlock()
	if seen != 3 {
		t.Fatalf("negotiated v6 endpoints %d", seen)
	}
	m.waitPairs(t, 6, 0, 0, 0)
	if m.s.peerMetrics.snapshot()["ipv6_both_verified"] != 2 {
		t.Fatal("did not select v6")
	}
	for i := byte(0); i < 12; i++ {
		m.spin(t, 300*time.Millisecond)
		if m.burst(t, i) != 24 {
			t.Fatal("missing")
		}
	}
	m.noRelay(t)
	t.Log("IPv4-only loopback signaller, two v6 pairs and four v4 pairs, 288 exact deliveries, no server forwarding")
}
