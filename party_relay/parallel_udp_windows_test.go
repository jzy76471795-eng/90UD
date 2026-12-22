//go:build windows

package main

import (
	"net"
	"net/netip"
	"os"
	"testing"
	"time"
)

func TestParallelUDPWindows(t *testing.T) {
	kind := os.Getenv("NINETYUS_ROUTE_FIXTURE")
	if os.Getenv("NINETYUS_TEST_IPV6_ALT") == "" || (kind != "alt" && kind != "drop" && kind != "legacy") {
		t.Skip("requires two distinct local IPv6 addresses and route fixtures")
	}
	rows, _ := net.InterfaceAddrs()
	own := map[netip.Addr]bool{}
	for _, x := range rows {
		if addr, ok := x.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(addr.IP); ok && global6(ip) {
				own[ip] = true
			}
		}
	}
	if len(own) < 2 {
		t.Skip("two distinct local IPv6 addresses required")
	}
	m := newRecoveryMesh(t, 2, -1, true)
	reg := m.s.registry
	reg.mu.RLock()
	negotiated := 0
	local := map[netip.Addr]bool{}
	for _, s := range reg.byID {
		if own[s.peer6] {
			local[s.peer6] = true
		}
		if s.parallelUDP {
			negotiated++
		}
	}
	reg.mu.RUnlock()
	if len(local) != 2 || kind == "legacy" && negotiated != 1 || kind != "legacy" && negotiated != 2 {
		t.Fatal("unexpected negotiated local profiles")
	}
	m.waitPairs(t, 1, 0, 0, 0)
	rev := m.stable(t)[meshLink{0, 1}].Revision
	sent := 0
	for i := byte(0); i < 12; i++ {
		m.spin(t, 300*time.Millisecond)
		sent += m.burst(t, i)
		if m.stable(t)[meshLink{0, 1}].Revision != rev {
			t.Fatal("committed path changed")
		}
	}
	events := m.s.peerMetrics.snapshot()
	if events["parallel_mapping_offered"] != 0 || events["udp_active_committed"] != 1 || sent != 48 || m.status[429].Load() != 0 {
		t.Fatal("unexpected traffic", events)
	}
	if kind == "legacy" {
		if events["parallel_loopback_offered"] != 0 || events["ipv6_both_verified"] != 1 {
			t.Fatal("legacy path changed", events)
		}
	} else if events["parallel_loopback_offered"] != 2 || (events["parallel_ipv6_selected"] == 1) != (kind == "alt") || (events["parallel_returned_to_ipv4"] == 1) != (kind == "drop") || (events["ipv6_both_verified"] == 1) != (kind == "alt") {
		t.Fatal("unexpected dual-stack choice", events)
	}
	m.noRelay(t)
	t.Logf("fixture=%s, %d exact deliveries; stable UDP, no relay", kind, sent)
}
