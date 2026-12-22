//go:build windows

package main

import (
	"testing"
	"time"
)

func TestPeerOnlyWindowsRejoin(t *testing.T) {
	m := newRecoveryMesh(t, 4, -1, true)
	m.waitPairs(t, 6, 0, 0, 0)
	initial := m.stable(t)
	p := meshLink{0, 1}
	m.fallback(t, p, "probing_wss")
	m.waitPairs(t, 5, 1, 0, 0)
	m.fallback(t, p, "unavailable")
	m.spin(t, 200*time.Millisecond)
	m.waitPairs(t, 6, 0, 0, 0)
	delete(m.down, p)
	for k, v := range m.stable(t) {
		if (k == p) != (initial[k].Revision != v.Revision) {
			t.Fatal("unexpected revision change")
		}
	}
	t.Logf("%d deliveries", m.burst(t, 1))
	m.noRelay(t)
	checkWSSProofOnly(t, m)
}
func TestPeerOnlyWindowsUpgrade(t *testing.T) {
	m := newRecoveryMesh(t, 2, -1, true)
	m.waitPairs(t, 1, 0, 0, 0)
	p := meshLink{0, 1}
	m.fallback(t, p, "probing_wss")
	m.waitPairs(t, 0, 1, 0, 0)
	initial := m.stable(t)[p]
	m.town = []uint32{m.members[0].ID}
	m.spin(t, 16*time.Second)
	if m.stable(t)[p].Revision != initial.Revision {
		t.Fatal("upgraded without both in town")
	}
	n := m.burst(t, 1)
	m.town = append(m.town, m.members[1].ID)
	m.waitPairs(t, 1, 0, 0, 0)
	m.spin(t, 2*time.Second)
	n += m.burst(t, 2)
	t.Logf("%d deliveries", n)
	m.noRelay(t)
	checkWSSProofOnly(t, m)
}

func TestPeerOnlyWindowsGroupUpgrade(t *testing.T) {
	m := newRecoveryMesh(t, 4, -1, true)
	m.waitPairs(t, 6, 0, 0, 0)
	for i := 0; i < 4; i++ {
		for j := i + 1; j < 4; j++ {
			m.fallback(t, meshLink{i, j}, "probing_wss")
		}
		m.town = append(m.town, m.members[i].ID)
	}
	m.waitPairs(t, 0, 6, 0, 0)
	initial := m.stable(t)
	n := m.burst(t, 1)
	defer func() {
		t.Logf("control signals 200=%d 409=%d 429=%d", m.status[200].Load(), m.status[409].Load(), m.status[429].Load())
	}()
	m.spin(t, 12500*time.Millisecond)
	for round := byte(3); round <= 128; round++ {
		m.spin(t, 40*time.Millisecond)
		n += m.burst(t, round)
	}
	m.waitPairs(t, 6, 0, 0, 0)
	m.spin(t, 3*time.Second)
	for k, v := range m.stable(t) {
		if v.Revision != initial[k].Revision+3 {
			t.Fatal("unexpected renegotiation")
		}
	}
	n += m.burst(t, 2)
	t.Logf("%d deliveries", n)
	m.noRelay(t)
	checkWSSProofOnly(t, m)
	if m.status[429].Load() != 0 {
		t.Fatal("control requests over budget")
	}
}

func TestPeerOnlyWindowsCrossing(t *testing.T) {
	m := newRecoveryMesh(t, 2, -1, true)
	m.waitPairs(t, 1, 0, 0, 0)
	p := meshLink{0, 1}
	m.fallback(t, p, "probing_wss")
	m.waitPairs(t, 0, 1, 0, 0)
	m.town = []uint32{m.members[0].ID, m.members[1].ID}
	m.spin(t, 13200*time.Millisecond)
	n := 0
	for i := byte(1); i <= 85; i++ {
		m.spin(t, 35*time.Millisecond)
		n += m.burst(t, i)
	}
	if m.stable(t)[p].Revision != 9 {
		t.Fatal("missing upgrade")
	}
	m.waitPairs(t, 1, 0, 0, 0)
	t.Logf("%d deliveries", n)
	m.noRelay(t)
	checkWSSProofOnly(t, m)
}

func checkWSSProofOnly(t *testing.T, m *meshFixture) {
	t.Helper()
	total := &m.s.registry.authority.traffic.total
	if total.udpProbe.snapshot() != (byteSnapshot{}) || total.wssProbe.snapshot() == (byteSnapshot{}) {
		t.Fatal("expected WSS proofs with no duplicated UDP probes")
	}
}
