package main

import (
	"testing"
	"time"
)

func TestPRejectAmbiguousACK(t *testing.T) {
	base := time.Now()
	for _, repeat := range []bool{true, false} {
		d := &edgeACKDiagnostic{start: base, until: base.Add(time.Second), slots: [2]ackDiagnosticSlots{{2, 5}, {4, 6}}}
		d.observe(base, true, diagReliable(2, 100))
		w := d.observe(base.Add(time.Millisecond), false, diagACK(5, 101, 0, nil))
		if repeat {
			d.observe(base.Add(2*time.Millisecond), false, diagACK(5, 101, 0, nil))
		}
		d.observe(base.Add(3*time.Millisecond), true, diagReliable(2, 100))
		if w.retired(102, base.Add(4*time.Millisecond), base.Add(5*time.Millisecond), base.Add(6*time.Millisecond)) {
			t.Fatal("wrong sequence")
		}
		ok := w.retired(100, base.Add(4*time.Millisecond), base.Add(5*time.Millisecond), base.Add(6*time.Millisecond))
		if ok == repeat {
			t.Fatal("invalid duplicate attribution")
		}
		s := d.finish().DFOToEdge
		if repeat && (s.RetryNoConsumerEvidence != 1 || s.RetryBeforeDequeue != 0) {
			t.Fatal("ambiguous ACK claimed")
		}
	}
}

func TestPGrantValidation(t *testing.T) {
	var e edgeClient
	e.cfg.peerOnly, e.peerCompact, e.roomPack, e.roomV2 = true, true, true, true
	r := pilotReply{Mode: "direct", RoomSource: true, PeerCompact: true, PeerMedia: peerMediaProfile, RoomPack: 7}
	if !e.validSourceGrant(r) {
		t.Fatal("valid source")
	}
	for _, alter := range []func(*pilotReply){
		func(v *pilotReply) { v.RoomSource = false }, func(v *pilotReply) { v.Mode = "direct_wss" },
		func(v *pilotReply) { v.PeerBatch = true }, func(v *pilotReply) { v.RoomPack = 0 },
		func(v *pilotReply) { v.PeerCompact = false }, func(v *pilotReply) { v.RoomPack |= 1 << 63 },
	} {
		q := r
		alter(&q)
		if e.validSourceGrant(q) {
			t.Fatal("invalid source accepted")
		}
	}
	e.combatPack = true
	r.RoomPack |= 1 << 63
	if !e.validSourceGrant(r) {
		t.Fatal("combat grant")
	}
	e.roomV2 = false
	if e.validSourceGrant(r) {
		t.Fatal("unexpected permission")
	}
}
