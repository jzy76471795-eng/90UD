package main

import (
	"testing"
	"time"
)

func TestPeerOnlyWindowsProofRate(t *testing.T) {
	m := newRecoveryMesh(t, 4, -1, true)
	m.waitPairs(t, 6, 0, 0, 0)
	m.spin(t, 2*time.Second)
	old := m.stable(t)
	total := &m.s.registry.authority.traffic.total
	before := total.largeWSS.snapshot()
	from := time.Now()
	var elapsed time.Duration
	sent := 0
	for j := byte(0); j < 24; j++ {
		m.spin(t, time.Second)
		sent += m.burst(t, j)
		for p, v := range m.stable(t) {
			if v.Revision != old[p].Revision || v.Mode != old[p].Mode {
				t.Fatal("unexpected route change")
			}
		}
	}
	elapsed = time.Since(from)
	after := total.largeWSS.snapshot()
	m.noRelay(t)
	if after.In <= before.In || after.Out <= before.Out {
		t.Fatal("no WSS proofs measured")
	}
	t.Logf("control signals: 8192 WSS subset seconds=%.3f in=%d out=%d deliveries=%d", elapsed.Seconds(), after.In-before.In, after.Out-before.Out, sent)
}
