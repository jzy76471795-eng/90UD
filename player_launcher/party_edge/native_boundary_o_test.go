package main

import (
	"bytes"
	"net"
	"testing"
	"time"
)

func TestOACKLocalCounts(t *testing.T) {
	a := &peerMediaAudit{}
	key := &peerMediaLink{}
	a.observeNative(key, partyWireDirectUDP, true, diagACK(3, 100, 7, []byte{0x80}), 0, 50*time.Microsecond)
	a.observeNative(key, partyWireDirectUDP, true, diagACK(3, 100, 8, []byte{0x80}), 0, 75*time.Microsecond)
	a.observeNative(key, partyWireDirectUDP, true, diagACK(3, 0xffffffff, 7, []byte{0x80}), 0, time.Second)
	a.observeNative(key, partyWireDirectUDP, true, []byte("12345678"), 0, time.Second)
	a.observeNative(key, partyWireDirectUDP, false, diagACK(3, 1, 0, nil), 0, 0)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.timer.Stop()
	tx := a.lanes[0].dirs[0].counts.Seconds[0]
	rx := a.lanes[0].dirs[1].counts.Seconds[0]
	if tx.StandaloneACK != 2 || tx.MaxACKQueueUS != 75 || tx.Tiny != 3 || rx.StandaloneACK != 1 || rx.MaxACKQueueUS != 0 {
		t.Fatal("wrong ACK counters")
	}
}

func TestOACKConsumerBoundaries(t *testing.T) {
	start := time.Now()
	at := func(n int) time.Time { return start.Add(time.Duration(n) * time.Millisecond) }
	d := &edgeACKDiagnostic{start: start, until: at(1000), slots: [2]ackDiagnosticSlots{{2, 5}, {4, 6}}}
	send := func(n int, id uint32) { d.observe(at(n), true, diagReliable(2, id)) }
	send(0, 1)
	w := d.observe(at(1), false, diagACK(5, 2, 0, nil))
	if w.applied(at(3)) || w.queueRead(at(0)) || !w.queueRead(at(3)) || w.queueRead(at(4)) || w.applied(at(2)) || !w.applied(at(5)) || w.applied(at(6)) {
		t.Fatal("receipt ordering")
	}
	for i := 2; i <= 6; i++ {
		send(i, 1)
	}
	send(7, 2)
	d.observe(at(8), false, diagACK(5, 3, 0, nil))
	send(9, 2)
	if d.observe(at(10), true, diagACK(5, 3, 0, nil)).queueRead(at(10)) ||
		d.observe(at(11), false, append(diagACK(5, 3, 0, nil), diagACK(5, 3, 0, nil)...)).queueRead(at(11)) {
		t.Fatal("other direction or compound packet accepted")
	}
	r := d.finish().DFOToEdge
	if r.RetryAfterObservedACK != 6 || r.RetryBeforeDequeue != 1 || r.RetryBeforeConsumption != 1 || r.RetryAfterConsumption != 1 || r.RetryConsumerTie != 2 || r.RetryNoConsumerEvidence != 1 || w.applied(at(15)) {
		t.Fatalf("incorrect timing summary %+v", r)
	}
}

func TestOSourceRoomTwin(t *testing.T) {
	e, ctx, fail := nativeEdgeFixture(t)
	game, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	e.native.Port = uint16(game.LocalAddr().(*net.UDPAddr).Port)
	e.peerMedia, e.cfg.peerOnly, e.roomPack, e.peerCompact = true, true, true, true
	if e.installRemote(ctx, peerView(1), fail) != nil {
		t.Fatal("install")
	}
	native := e.native
	native.Installed = 1
	e.nativeExchange(native)
	out := make(chan Packet, 3)
	n := e.nodes[2]
	start := time.Now()
	s := &nativeRoomProof{node: n, revision: 1, generation: 21, committed: start, until: start.Add(time.Second)}
	s.outbound = Header{Kind: 1, Source: e.cfg.Grant.Member, Target: 2, Scope: n.Route.Scope, Epoch: n.Route.Epoch}
	r := partyWireRoute{node: n, mode: partyWireDirectUDP, revision: 1, out: out, until: start.Add(2 * time.Second), peerMedia: true, peerCompact: true, source: s}
	if e.installPartyWire(r) {
		t.Fatal("unilateral grant")
	}
	s.bilateral = true
	if !e.installPartyWire(r) {
		t.Fatal("route")
	}
	h := Header{Kind: 1, Source: e.cfg.Grant.Member, Target: 2, Scope: n.Route.Scope, Epoch: n.Route.Epoch}
	rx := h
	rx.Source, rx.Target = h.Target, h.Source
	n.batchStart = time.Time{}
	hint := pilotReply{RoomPack: s.generation, Mode: "direct", Revision: r.revision, PeerMedia: peerMediaProfile, batchUntil: s.until, until: r.until}
	e.refreshPeerBatch(r, hint)
	raw := []byte("12345678")
	if _, ok := s.created(r, h, raw, start.Add(-1)); ok {
		t.Fatal("before source")
	}
	if _, ok := s.created(r, h, raw, s.until); ok {
		t.Fatal("expired")
	}
	now := time.Now()
	a, ok := s.created(r, h, raw, now)
	if !ok {
		t.Fatal("missing source")
	}
	raw[0] = 'x'
	b, ok := s.created(r, h, []byte("87654321"), now)
	if !ok {
		t.Fatal("missing source")
	}
	var q peerLookahead
	var wire []byte
	write := func(data []byte, framed bool) error { wire = append([]byte(nil), data...); return nil }
	for _, proof := range []*nativeRoomProof{nil, &nativeRoomProof{generation: 22}} {
		other := b
		other.source = proof
		out <- other
		done, err := e.tryPeerTwin(r, a, out, &q, write)
		if err != nil || done || (<-q.source(out)).source != proof {
			t.Fatal("crossed source boundary or lost packet")
		}
	}
	out <- b
	if err := e.writePeerMedia(r, a, out, &q, write); err != nil || len(wire) != 25 || wire[0] != peerRoomTwin || len(out) != 0 {
		t.Fatal("missing frame")
	}
	if e.receivePeerMedia(r, rx, wire[:24]) != errWire {
		t.Fatal("short frame")
	}
	bad := append([]byte(nil), wire...)
	bad[8]++
	if e.receivePeerMedia(r, rx, bad) != errWire {
		t.Fatal("mismatched generation")
	}
	if e.receivePeerMedia(r, rx, append([]byte{peerTwin}, wire[9:]...)) != errWire {
		t.Fatal("untagged twin")
	}
	if err := e.receivePeerMedia(r, rx, wire); err != nil {
		t.Fatal(err)
	}
	if err := game.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"12345678", "87654321"} {
		var buf [32]byte
		count, _, err := game.ReadFromUDP(buf[:])
		if err != nil || !bytes.Equal(buf[:count], []byte(want)) {
			t.Fatalf("native boundary %v", err)
		}
	}
	hint.RoomPack++
	e.refreshPeerBatch(r, hint)
	if err := e.receivePeerMedia(r, rx, wire); err != nil || e.received.Load() != 2 {
		t.Fatal("stale generation delivered")
	}
	out <- b
	if done, _ := e.tryPeerTwin(r, a, out, &q, write); done || len(out) != 1 {
		t.Fatal("stale queue coalesced")
	}
	<-out
	wire = nil
	if e.offerCreated(r, a) || e.writePeerMedia(r, a, out, &q, write) != nil || wire != nil {
		t.Fatal("stale source emitted as single")
	}
	r2 := r
	r2.source = nil
	if e.installPartyWire(r2) {
		t.Fatal("same revision replaced source")
	}
	r2.revision++
	if !e.installPartyWire(r2) {
		t.Fatal("revision advance")
	}
	wire = nil
	if err := e.writePeerMedia(r2, a, out, &q, write); err != nil || wire != nil {
		t.Fatal("old queued packet escaped onto new route")
	}
}
