package main

import (
	"os"
	"testing"
	"time"
)

func TestPeerOnlyWindowsQualityHold(t *testing.T) {
	if os.Getenv("PEER_LOCAL_LOST_SAMPLES") != "fixture" {
		t.Skip("needs local adverse path overlay")
	}
	m := newRecoveryMesh(t, 2, -1, true)
	m.waitPairs(t, 1, 0, 0, 0)
	p := meshLink{0, 1}
	m.fallback(t, p, "probing_wss")
	m.waitPairs(t, 0, 1, 0, 0)
	initial := m.stable(t)[p]
	for _, a := range m.members {
		if !m.s.registry.lookup(a.ID).peerTrial {
			t.Fatal("quality not negotiated")
		}
		m.town = append(m.town, a.ID)
	}
	n := 0
	for i := byte(0); i < 26; i++ {
		m.spin(t, time.Second)
		if m.stable(t)[p].Revision != initial.Revision {
			t.Fatal("bad candidate displaced WSS")
		}
		n += m.burst(t, i)
	}
	ev := m.s.peerMetrics.snapshot()
	if ev["upgrade_udp_started"] != 1 {
		t.Fatalf("unexpected trial count %d", ev["upgrade_udp_started"])
	}
	m.noRelay(t)
	t.Logf("all optional UDP samples unanswered, WSS retained %d deliveries no relay", n)
}
