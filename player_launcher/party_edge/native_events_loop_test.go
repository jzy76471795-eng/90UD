//go:build nativeeventloop

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"net"
	"sync/atomic"
	"testing"
	"time"

	partypayload "90us.local/direct-party-payload"
	"partyice"
)

// Only this test build has an implementation of nativeLoopReceiptSource.
// The namespace is private to a disposable loopback consumer. The native
// datagram itself stays unchanged on the authenticated peer connection.
type loopConsumer struct {
	socket  *net.UDPConn
	next    atomic.Uint64
	written chan loopReceipt
}
type loopReceipt struct {
	id     uint64
	ticket nativeACKReceipt
}

func (c *loopConsumer) prepareLocalReceipt(port uint16, body []byte) ([]byte, func(nativeACKReceipt)) {
	addr, ok := c.socket.LocalAddr().(*net.UDPAddr)
	if !ok || !addr.IP.IsLoopback() || addr.Port != int(port) || !standaloneNativeACK(body) {
		return body, nil
	}
	id := c.next.Add(1)
	tag := make([]byte, 12+len(body))
	copy(tag, "Oevt")
	binary.BigEndian.PutUint64(tag[4:], id)
	copy(tag[12:], body)
	return tag, func(ticket nativeACKReceipt) {
		select {
		case c.written <- loopReceipt{id, ticket}:
		default:
		}
	}
}

func readLoopPayload(t *testing.T, conn *net.UDPConn, peer *edgeRoute) []byte {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, maxNative+16)
	n, src, err := conn.ReadFromUDP(buf)
	if err != nil || !src.IP.IsLoopback() || src.Port != peer.Conn.LocalAddr().(*net.UDPAddr).Port {
		t.Fatalf("loop receive: %v", err)
	}
	return buf[:n]
}

type loopQueuedACK struct {
	record ackDiagnosticRecord
	ticket nativeACKReceipt
}

// A tag travels with the socket datagram, so two byte-identical ACKs can
// never acquire one another's receipts. A missing tag is an unknown event.
func (c *loopConsumer) read(t *testing.T, peer *edgeRoute) loopQueuedACK {
	t.Helper()
	data := readLoopPayload(t, c.socket, peer)
	if len(data) < 20 || string(data[:4]) != "Oevt" {
		t.Fatal("missing local receipt tag")
	}
	var rows [1]ackDiagnosticRecord
	acks, ok := parseACKDiagnosticDatagram(data[12:], &[32]byte{}, rows[:0])
	if !ok || len(acks) != 1 || acks[0].kind != 0 {
		t.Fatal("invalid controlled ACK")
	}
	select {
	case got := <-c.written:
		if got.id != binary.BigEndian.Uint64(data[4:]) {
			t.Fatal("refuse mismatched receipt")
		}
		return loopQueuedACK{acks[0], got.ticket}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("missing successful write receipt")
	}
	return loopQueuedACK{}
}

// Apply the actual received ACK to the fixture's pending reliable data.
// Reading the UDP socket or draining the queue is not sufficient.
func (q loopQueuedACK) apply(pending map[uint32]bool) bool {
	changed := false
	for seq := range pending {
		if q.record.confirms(seq) {
			delete(pending, seq)
			changed = true
		}
	}
	return changed && q.ticket.applied(time.Now())
}

func TestOOptInNativeEventLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	var attempt [16]byte
	var key [32]byte
	if _, err := rand.Read(attempt[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	type endpoint struct {
		e      *edgeClient
		g      *net.UDPConn
		ice    *partyice.Endpoint
		signal partyice.Signal
		conn   *refMeasured
		out    chan Packet
		route  partyWireRoute
		codec  *partypayload.Pair
	}
	var sides [2]endpoint
	const mtu = 1200
	for i := range sides {
		p := &sides[i]
		me, peer := uint32(i+1), uint32(2-i)
		e, edgeCtx, fail := nativeEdgeFixture(t)
		p.e = e
		game, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer game.Close()
		p.g = game
		e.cfg.Grant.Member = me
		e.cfg.peerOnly, e.roomPack, e.peerMedia, e.peerCompact, e.peerUDPReference = true, true, true, true, true
		e.native.Port = uint16(game.LocalAddr().(*net.UDPAddr).Port)
		v := peerView(1)
		v.Member, v.Peers[0].Member = me, peer
		if err = e.installRemote(edgeCtx, v, fail); err != nil {
			t.Fatal(err)
		}
		native := e.native
		native.Installed = 1
		e.nativeExchange(native)
		role := partyice.Controlling
		if i == 1 {
			role = partyice.Controlled
		}
		p.ice, err = partyice.New(partyice.Config{Mode: partyice.Loopback, Role: role, Attempt: attempt, LocalMember: me, RemoteMember: peer})
		if err != nil {
			t.Fatal(err)
		}
		defer p.ice.Close()
		if p.signal, err = p.ice.Gather(ctx); err != nil {
			t.Fatal(err)
		}
		p.codec, err = partypayload.New(key, partypayload.Route{Local: me, Peer: peer, Scope: 9, Epoch: 1, Revision: 1}, mtu)
		if err != nil {
			t.Fatal(err)
		}
		p.out = make(chan Packet, 8)
		p.route = partyWireRoute{node: e.nodes[peer], out: p.out, revision: 1, mode: partyWireDirectUDP, peerMedia: true, peerCompact: true, peerUDPReference: true}
	}
	connected := make(chan error, 2)
	for i := range sides {
		go func(p *endpoint, signal partyice.Signal) {
			conn, err := p.ice.Connect(ctx, signal)
			if err == nil {
				p.conn = &refMeasured{Conn: conn}
			}
			connected <- err
		}(&sides[i], sides[1-i].signal)
	}
	for range sides {
		if err := <-connected; err != nil {
			t.Fatal(err)
		}
	}
	a, b := &sides[0], &sides[1]
	consumer := &loopConsumer{socket: a.g, written: make(chan loopReceipt, 4)}
	for i := range sides {
		p := &sides[i]
		start := time.Now()
		p.route.until = start.Add(4 * time.Second)
		s := &nativeRoomProof{node: p.route.node, revision: 1, generation: 71, committed: start, until: p.route.until, bilateral: true}
		s.outbound = Header{Kind: 1, Source: uint32(i + 1), Target: uint32(2 - i), Scope: 9, Epoch: 1}
		if i == 0 {
			s.local = consumer
		}
		p.route.source = s
		if !p.e.installPartyWire(p.route) {
			t.Fatal("cannot install negotiated route")
		}
		p.e.refreshPeerBatch(p.route, pilotReply{RoomPack: 71, Mode: "direct", Revision: 1, PeerMedia: peerMediaProfile, batchUntil: s.until, until: s.until})
	}
	// Allow the original post-install quiet period to expire, then refresh
	// the fixture's synthetic host and lease before the measured run.
	time.Sleep(1050 * time.Millisecond)
	for i := range sides {
		e := sides[i].e
		e.mu.Lock()
		e.nativeAt = time.Now()
		e.deadline = e.nativeAt.Add(750 * time.Millisecond)
		e.mu.Unlock()
	}
	h := Header{Kind: 1, Source: 1, Target: 2, Scope: 9, Epoch: 1}
	for _, body := range []string{"12345678", "87654321"} {
		packet, ok := a.route.source.created(a.route, h, []byte(body), time.Now())
		if !ok || !a.e.offerCreated(a.route, packet) {
			t.Fatal("producer admission")
		}
	}
	done := make(chan error, 2)
	for i := range sides {
		go func(p *endpoint) { done <- p.e.runPartyUDP(ctx, p.conn, p.route, p.out, p.codec, mtu) }(&sides[i])
	}
	defer func() {
		cancel()
		for range sides {
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("bridge failed to stop")
			}
		}
	}()
	for _, want := range []string{"12345678", "87654321"} {
		if !bytes.Equal(readLoopPayload(t, b.g, b.route.node), []byte(want)) {
			t.Fatal("sender/receiver mismatch")
		}
	}
	waitUDP(t, 1, func() bool { return a.conn.wire.Load() >= 89 })
	if n := a.conn.wire.Load(); n != 89 {
		t.Fatalf("room twin wire=%d expected 89", n)
	}
	// Same bytes from a legacy local socket carry no source proof.
	for _, body := range []string{"12345678", "87654321"} {
		transferSyntheticNative(t, a.e, b.e, a.g, b.g, []byte(body))
	}
	waitUDP(t, 1, func() bool { return a.conn.wire.Load() >= 89+144 })
	if n := a.conn.wire.Load() - 89; n != 144 {
		t.Fatalf("untagged singles wire=%d expected 144", n)
	}
	e := a.e
	e.mu.RLock()
	audit := &edgeACKDiagnostic{node: a.route.node, path: e.remote.Transport, view: e.remote.Version, nativeSocket: e.native.Socket, start: time.Now(), slots: [2]ackDiagnosticSlots{{2, 5}, {4, 6}}}
	e.mu.RUnlock()
	audit.until = audit.start.Add(2 * time.Second)
	if _, err := rand.Read(audit.key[:]); err != nil {
		t.Fatal(err)
	}
	if !e.ackDiagnostic.CompareAndSwap(nil, audit) {
		t.Fatal("diagnostic busy")
	}
	defer e.ackDiagnostic.CompareAndSwap(audit, nil)
	payload := diagReliable(2, 100)
	retry := func() { transferSyntheticNative(t, a.e, b.e, a.g, b.g, payload) }
	pending := map[uint32]bool{100: true, 101: true}
	retry()
	ack := diagACK(5, 101, 0, nil)
	if n, err := b.g.WriteToUDP(ack, b.route.node.Conn.LocalAddr().(*net.UDPAddr)); err != nil || n != len(ack) {
		t.Fatalf("native ACK write: %v", err)
	}
	queue := make(chan loopQueuedACK, 1)
	queue <- consumer.read(t, a.route.node)
	// Separate synthetic stimuli beyond the Windows timer tick. The
	// diagnostic itself must keep coincident observations ambiguous.
	time.Sleep(3 * time.Millisecond)
	retry()
	time.Sleep(3 * time.Millisecond)
	q := <-queue
	if !q.ticket.queueRead(time.Now()) {
		t.Fatal("queue read")
	}
	time.Sleep(3 * time.Millisecond)
	retry()
	time.Sleep(3 * time.Millisecond)
	if !q.apply(pending) || pending[100] || !pending[101] || q.apply(pending) {
		t.Fatal("consumer application")
	}
	time.Sleep(3 * time.Millisecond)
	retry()
	waitUDP(t, 1, func() bool { audit.mu.Lock(); defer audit.mu.Unlock(); return len(audit.records) == 5 })
	e.ackDiagnostic.CompareAndSwap(audit, nil)
	r := audit.finish().DFOToEdge
	if r.RetryAfterObservedACK != 3 || r.RetryBeforeDequeue != 1 || r.RetryBeforeConsumption != 1 || r.RetryAfterConsumption != 1 || r.RetryNoConsumerEvidence != 0 {
		t.Fatalf("timing split %+v", r)
	}
	t.Logf("two created packets, one authenticated 89 B room datagram, two local deliveries, untagged control 144 B; repeated before dequeue=%d after dequeue=%d after application=%d", r.RetryBeforeDequeue, r.RetryBeforeConsumption, r.RetryAfterConsumption)
}
