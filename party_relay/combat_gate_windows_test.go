package main

import (
	"partyrelay/directparty"
	"testing"
	"time"
)

func TestCombatBatchDoesNotAuthorizeUpgrade(t *testing.T) {
	const phase = uint64(1<<63 + 18)
	rows := []peerRoomMember{{1, phase}, {2, phase}}
	p := directparty.Pair{Low: 1, High: 2}
	s := Snapshot{Members: []Member{{ID: 1, Scope: 3, Epoch: 4, Active: true}, {ID: 2, Scope: 3, Epoch: 4, Active: true}}}
	now := time.Now()
	fresh := func() { s.setMediaGate([]peerRoomMember{}, []uint32{}) }
	fresh()
	if !s.combatBatch(rows) {
		t.Fatal("combat rejected")
	}
	g := s.mediaGate
	g.until = now.Add(600 * time.Millisecond)
	a := Authority{mediaGate: g}
	if phase, town, batch := a.mediaPhase(p, now); phase != 0 || town || batch {
		t.Fatal("combat leaked to town or upgrade")
	}
	if g.combatPhase(p, now) != phase || g.combatPhase(p, now.Add(101*time.Millisecond)) != 0 {
		t.Fatal("expiry boundary")
	}
	for _, bad := range [][]peerRoomMember{{{1, 1}}, {{1, phase}, {1, phase}}, {{0, phase}}, {{3, phase}}, {{1, 1 << 63}}} {
		fresh()
		if s.combatBatch(bad) {
			t.Fatal("invalid phase")
		}
	}
	fresh()
	s.mediaGate.rooms[1] = 4
	if s.combatBatch(rows) || len(s.mediaGate.rooms) > 0 {
		t.Fatal("ambiguous phase")
	}
}
func TestPeerOnlyWindowsFightGate(t *testing.T) {
	m := newRecoveryMesh(t, 2, -1, true)
	m.rooms = []peerRoomMember{}
	m.batch = []uint32{}
	p := meshLink{0, 1}
	m.waitPairs(t, 1, 0, 0, 0)
	m.fallback(t, p, "probing_wss")
	m.waitPairs(t, 0, 1, 0, 0)
	before := m.stable(t)[p]
	count := func() uint64 { return m.s.peerMetrics.snapshot()["ordered_combat_batch_responses"] }
	phase := uint64(1<<63 + 27)
	m.combat = []peerRoomMember{{m.members[0].ID, phase}, {m.members[1].ID, phase + 1}}
	m.next = time.Time{}
	m.spin(t, 1200*time.Millisecond)
	if count() != 0 {
		t.Fatal("different phases")
	}
	m.combat[1].Phase = phase
	m.next = time.Time{}
	n := 0
	for k := byte(0); k < 16; k++ {
		m.spin(t, time.Second)
		n += m.burst(t, k)
	}
	if count() == 0 || before.Revision != m.stable(t)[p].Revision || m.s.peerMetrics.snapshot()["upgrade_udp_started"] != 0 {
		t.Fatal("combat permission missing or displaced carrier")
	}
	m.combat = []peerRoomMember{}
	m.next = time.Time{}
	m.spin(t, 700*time.Millisecond)
	at := count()
	m.spin(t, 1100*time.Millisecond)
	if count() != at {
		t.Fatal("not revoked")
	}
	n += m.burst(t, 17)
	m.noRelay(t)
	t.Logf("combat permission enabled and revoked with same WSS: %d deliveries, no relay", n)
}
