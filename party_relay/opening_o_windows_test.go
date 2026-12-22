//go:build windows

package main

import (
	"os"
	"testing"
	"time"
)

func TestOOpeningWindows(t *testing.T) {
	if os.Getenv("O_OPENING") != "1" {
		t.Skip("opt-in isolated process test")
	}
	prior := *openingScore
	defer func() { *openingScore = prior }()
	*openingScore = true
	t.Setenv("TEST_N_opening-wss-score", "1")
	m := newRecoveryMesh(t, 2, -1, true)
	m.waitPairs(t, 1, 0, 0, 0)
	m.spin(t, 200*time.Millisecond)
	reg := m.s.registry
	reg.mu.RLock()
	for _, s := range reg.byID {
		t.Log("optin,trial,loop", s.openingScore, s.peerTrial, s.directIngress.IsLoopback())
	}
	reg.mu.RUnlock()
	events := m.s.peerMetrics.snapshot()
	t.Log(events, m.status[400].Load(), m.status[409].Load())
	n := m.burst(t, 1)
	m.noRelay(t)
	t.Logf("direct UDP delivered=%d WSS timing exchanges=%d actual comparisons=%d", n, events["opening_wss_exchange"], events["opening_compared_udp"])
	if events["opening_compared_udp"] < 1 || n != 4 || m.status[429].Load() != 0 {
		t.Fatal("no complete comparison, delivery failure or budget exceeded")
	}
}
