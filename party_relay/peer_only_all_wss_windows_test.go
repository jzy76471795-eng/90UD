//go:build windows

package main

import (
	"testing"
	"time"
)

func TestPeerOnlyWindowsAllWSS(t *testing.T) {
	m := newPeerMesh(t, 4, -1)
	defer func() {
		t.Logf("control signals 200=%d 409=%d 429=%d", m.status[200].Load(), m.status[409].Load(), m.status[429].Load())
	}()
	m.waitPairs(t, 6, 0, 0, 0)
	for i := 0; i < 4; i++ {
		for j := i + 1; j < 4; j++ {
			m.fallback(t, meshLink{i, j}, "probing_wss")
		}
	}
	m.waitPairs(t, 0, 6, 0, 0)
	initial := m.stable(t)
	count := 0
	for i := byte(1); i <= 10; i++ {
		m.spin(t, 850*time.Millisecond)
		now := m.stable(t)
		if len(now) != 6 {
			t.Fatal("connection lost")
		}
		for k, v := range now {
			if initial[k].Mode != v.Mode || initial[k].Revision != v.Revision {
				t.Fatal("WSS pair changed")
			}
		}
		count += m.burst(t, i)
	}
	m.noRelay(t)
	if m.status[429].Load() != 0 {
		t.Fatal("control traffic over budget")
	}
	t.Logf("six WSS pairs, %d deliveries", count)
}
