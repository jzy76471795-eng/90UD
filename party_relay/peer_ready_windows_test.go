//go:build windows

package main

import (
	"fmt"
	"testing"
	"time"
)

// Test the interval between the final server commit and client readiness.
// Each worker advertises all three peers as a real four-member team would.
func TestPeerOnlyWindowsReady(t *testing.T) {
	for _, delay := range []int{180, 650} {
		t.Run(fmt.Sprint(delay), func(t *testing.T) {
			m := newRecoveryMesh(t, 4, -1, true)
			waitUDP(t, 7, func() bool {
				m.tick(t)
				rows := m.s.trafficPage(0)["teams"].([]teamSample)
				return len(rows) == 1 && rows[0].Pairs["peer_udp"] == 6 && rows[0].Eligible == 4
			})
			m.spin(t, time.Duration(delay)*time.Millisecond)
			m.stable(t)
			if m.burst(t, 1) != 24 {
				t.Fatal("missing payloads")
			}
			m.noRelay(t)
			if m.status[429].Load() != 0 {
				t.Fatal("rate limited")
			}
		})
	}
}
