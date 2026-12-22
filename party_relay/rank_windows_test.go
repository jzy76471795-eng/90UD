package main

import (
	"os"
	"testing"
	"time"
)

func TestPeerOnlyWindowsRank(t *testing.T) {
	k := os.Getenv("NINETYUS_ROUTE_FIXTURE")
	if os.Getenv("NINETYUS_TEST_IPV6_ALT") == "" || k != "alt" && k != "slow" && k != "drop" {
		t.Skip("requires K local dual stack test programs")
	}
	m := newRecoveryMesh(t, 2, -1, true)
	m.waitPairs(t, 1, 0, 0, 0)
	before := m.stable(t)[meshLink{0, 1}]
	deliveries := 0
	for i := byte(0); i < 10; i++ {
		m.spin(t, 170*time.Millisecond)
		deliveries += m.burst(t, i)
	}
	if before.Revision != m.stable(t)[meshLink{0, 1}].Revision {
		t.Fatal("restarted")
	}
	ev := m.s.peerMetrics.snapshot()
	if ev["parallel_loopback_offered"] != 2 || (ev["rank_ipv6_preferred"] == 1) != (k == "alt") || (ev["rank_ipv4_preferred"] == 1) != (k == "slow") || (ev["ipv6_both_verified"] == 1) != (k == "alt") || m.status[429].Load() != 0 {
		t.Fatalf("bad initial decision %s, v6=%d v4=%d valid6=%d offers=%d", k, ev["rank_ipv6_preferred"], ev["rank_ipv4_preferred"], ev["ipv6_both_verified"], ev["parallel_loopback_offered"])
	}
	m.noRelay(t)
	t.Logf("initial candidate=%s, %d deliveries, no relay", k, deliveries)
}
