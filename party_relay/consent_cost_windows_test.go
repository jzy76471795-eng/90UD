package main

import (
	"testing"
	"time"
)

func TestPeerOnlyWindowsCost(t *testing.T) {
	m := newRecoveryMesh(t, 4, -1, true)
	m.waitPairs(t, 6, 0, 0, 0)
	m.spin(t, 2*time.Second)
	old := m.stable(t)
	a := m.s.controlTraffic.direct.snapshot()
	start := time.Now()
	delivered := 0
	for j := byte(0); j < 10; j++ {
		m.spin(t, time.Second)
		delivered += m.burst(t, j)
		for p, v := range m.stable(t) {
			if v.Revision != old[p].Revision || v.Mode != old[p].Mode {
				t.Fatal("unexpected route change")
			}
		}
	}
	elapsed := time.Since(start)
	b := m.s.controlTraffic.direct.snapshot()
	m.noRelay(t)
	if b.Requests <= a.Requests || m.status[400].Load() != 0 || m.status[429].Load() != 0 {
		t.Fatal("invalid sample")
	}
	t.Logf("control signals: elapsed=%.3fs requests=%d body_rx=%d body_tx=%d deliveries=%d", elapsed.Seconds(), b.Requests-a.Requests, b.RequestBytes-a.RequestBytes, b.ResponseBytes-a.ResponseBytes, delivered)
}
