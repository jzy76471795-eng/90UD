//go:build windows

package main

import (
	"sync/atomic"
	"testing"
	"time"
)

type roomInstallPause struct {
	count           atomic.Uint32
	pending, resume chan struct{}
}

func TestPeerRoomAbortWindows(t *testing.T) {
	m := newRecoveryMesh(t, 2, -1, true)
	m.rooms = []peerRoomMember{}
	m.batch = []uint32{}
	m.waitPairs(t, 1, 0, 0, 0)
	p := meshLink{0, 1}
	m.fallback(t, p, "probing_wss")
	m.waitPairs(t, 0, 1, 0, 0)
	start := m.stable(t)[p]
	pause := &roomInstallPause{pending: make(chan struct{}), resume: make(chan struct{})}
	m.roomPause.Store(pause)
	defer func() {
		if m.roomPause.Swap(nil) != nil {
			close(pause.resume)
		}
	}()
	m.rooms = []peerRoomMember{{m.members[0].ID, 71}, {m.members[1].ID, 71}}
	n := m.burst(t, 1)
	m.spin(t, 13*time.Second)
	waitUDP(t, 7, func() bool {
		m.tick(t)
		select {
		case <-pause.pending:
			return true
		default:
			return false
		}
	})
	// A signed change arrives after the first install and before accepting
	// the second. Do not change roster, incarnation, cooldown or lease.
	m.rooms = []peerRoomMember{}
	m.next = time.Time{}
	m.tick(t)
	m.roomPause.Store(nil)
	close(pause.resume)
	for i := byte(2); i <= 48; i++ {
		m.spin(t, 70*time.Millisecond)
		if live := m.stable(t)[p]; live.Mode != start.Mode || live.Revision != start.Revision {
			t.Fatal("room exit disturbed committed WSS")
		}
		n += m.burst(t, i)
	}
	events := m.s.peerMetrics.snapshot()
	if events["upgrade_room_started"] != 1 || events["upgrade_gate_revoked"] != 1 || events["upgrade_udp_committed"] != 0 || events["wss_active_fallback"] != 0 || m.status[401].Load() != 0 || m.status[429].Load() != 0 {
		t.Fatal("unexpected exit behavior", events)
	}
	m.noRelay(t)
	checkWSSProofOnly(t, m)
	t.Logf("cancelled in-flight UDP installation on room exit, original WSS stayed live; %d exact deliveries; no relay", n)
}

// Keep the full production cooldown. The peer games and controller are
// synthetic, but both UDP and WSS data paths use real x86 edge processes.
func TestPeerRoomWindows(t *testing.T) {
	m := newRecoveryMesh(t, 2, -1, true)
	m.rooms = []peerRoomMember{}
	m.batch = []uint32{}
	m.waitPairs(t, 1, 0, 0, 0)
	p := meshLink{0, 1}
	m.fallback(t, p, "probing_wss")
	m.waitPairs(t, 0, 1, 0, 0)
	start := m.stable(t)[p]
	m.rooms = []peerRoomMember{{m.members[0].ID, 60}, {m.members[1].ID, 61}}
	m.spin(t, 16*time.Second)
	if m.stable(t)[p].Revision != start.Revision || m.s.peerMetrics.snapshot()["upgrade_udp_started"] != 0 {
		t.Fatal("mismatched rooms started a trial")
	}
	n := m.burst(t, 1)
	m.rooms[0].Phase = 61
	m.next = time.Time{}
	for round := byte(2); round <= 64; round++ {
		m.spin(t, 40*time.Millisecond)
		n += m.burst(t, round)
	}
	m.waitPairs(t, 1, 0, 0, 0)
	m.rooms = []peerRoomMember{}
	m.next = time.Time{}
	m.spin(t, 350*time.Millisecond)
	n += m.burst(t, 65)
	events := m.s.peerMetrics.snapshot()
	if m.stable(t)[p].Revision != start.Revision+3 || events["upgrade_room_started"] != 1 || events["upgrade_room_committed"] != 1 || m.status[401].Load() != 0 || m.status[429].Load() != 0 {
		t.Fatal("unexpected room recovery sequence")
	}
	m.noRelay(t)
	checkWSSProofOnly(t, m)
	t.Logf("room trial committed after both phases matched, %d exact deliveries; no relay", n)
}
