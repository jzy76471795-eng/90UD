package main

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// Use the same loopback relay and fixture for the previous and new x86 clients.
// HTTP/2 counts are encrypted socket bytes. WSS probes are measured separately.
func TestMControlCost(t *testing.T) {
	if os.Getenv("MEASURE_M") != "1" {
		t.Skip("local comparison only")
	}
	for _, n := range []int{3, 4, 2} {
		if only := os.Getenv("N_CONTROL_PLAYERS"); only != "" && only != fmt.Sprint(n) {
			continue
		}
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			var meter testH2Meter
			m := newMeteredRecoveryMesh(t, n, -1, true, &meter)
			pairs := n * (n - 1) / 2
			m.waitPairs(t, pairs, 0, 0, 0)
			m.spin(t, 3*time.Second)
			initial := m.stable(t)
			snapshot := func() [6]uint64 {
				c := &m.s.controlTraffic
				return [6]uint64{meter.sent.Load(), meter.received.Load(), c.keep.snapshot().Requests, c.direct.snapshot().Requests, c.report.snapshot().Requests, m.s.registry.authority.traffic.total.wssProbe.snapshot().Out}
			}
			start := time.Now()
			large := m.s.registry.authority.traffic.total.largeWSS.snapshot().Out
			a := snapshot()
			deliveries := 0
			rounds := 15
			if os.Getenv("N_CONTROL_LONG") == "1" {
				rounds = 300
			}
			for j := 0; j < rounds; j++ {
				m.spin(t, time.Second)
				deliveries += m.burst(t, byte(j))
				for p, v := range m.stable(t) {
					if v.Revision != initial[p].Revision || v.Mode != initial[p].Mode {
						t.Fatal("route changed")
					}
				}
			}
			b := snapshot()
			elapsed := time.Since(start).Seconds()
			t.Logf("large_probe_kbps=%.3f", float64(m.s.registry.authority.traffic.total.largeWSS.snapshot().Out-large)*.008/elapsed)
			m.noRelay(t)
			if b[0] <= a[0] || b[1] <= a[1] || b[4] <= a[4] || m.status[429].Load() != 0 || deliveries != rounds*4*pairs {
				t.Fatal("invalid sample")
			}
			t.Logf("players=%d seconds=%.3f H2_tx_kbps=%.3f H2_rx_kbps=%.3f keep=%d direct=%d reports=%d probe_tx_kbps=%.3f deliveries=%d", n, elapsed, float64(b[0]-a[0])*.008/elapsed, float64(b[1]-a[1])*.008/elapsed, b[2]-a[2], b[3]-a[3], b[4]-a[4], float64(b[5]-a[5])*.008/elapsed, deliveries)
		})
	}
}
