//go:build windows

package main

import (
	"os"
	"testing"
	"time"
)

func TestNRosterChangeWindows(t *testing.T) {
	if os.Getenv("N_ROSTER_CHANGE") != "1" {
		t.Skip("opt-in process fixture")
	}
	m := newRecoveryMesh(t, 4, -1, true)
	workers, members := m.workers, m.members
	delivered := 0
	for step, n := range []int{2, 3, 4, 3, 2} {
		m.workers, m.members = workers[:n], members[:n]
		m.next = time.Time{}
		for i := range m.members {
			m.members[i].Epoch = uint64(7 + step)
		}
		started := time.Now()
		m.waitPairs(t, n*(n-1)/2, 0, 0, 0)
		count := m.burst(t, byte(2*step+1))
		m.spin(t, time.Second)
		count += m.burst(t, byte(2*step+2))
		delivered += count
		t.Logf("members=%d delivered=%d elapsed=%s", n, count, time.Since(started))
		m.noRelay(t)
	}
	if delivered != 112 {
		t.Fatalf("delivered %d", delivered)
	}
}
