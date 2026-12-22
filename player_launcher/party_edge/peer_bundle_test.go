package main

import (
	"bytes"
	"errors"
	"math/rand"
	"net"
	"testing"
	"time"
)

func seedTownTwins(edge *edgeClient, r partyWireRoute, out chan Packet) {
	edge.mu.Lock()
	defer edge.mu.Unlock()
	now := time.Now()
	r.node.batchStart = now.Add(-time.Second)
	r.node.batchUntil = now.Add(time.Second)
	for _, data := range []string{"jointAAA", "jointBBB"} {
		out <- Packet{H: Header{Kind: 1, Source: edge.cfg.Grant.Member, Target: r.node.Route.Member, Scope: r.node.Route.Scope, Epoch: r.node.Route.Epoch}, Data: []byte(data), At: now}
	}
}
func verifyTownTwins(t *testing.T, game *net.UDPConn) {
	t.Helper()
	for _, want := range []string{"jointAAA", "jointBBB"} {
		buf := make([]byte, 128)
		_ = game.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, _, err := game.ReadFromUDP(buf)
		if err != nil || string(buf[:n]) != want {
			t.Fatal("lost town pair or FIFO order", err)
		}
	}
}

func TestPeerBundleEnvelope(t *testing.T) {
	for _, mode := range []partyWireMode{partyWireDirectUDP, partyWireDirectWSS} {
		data := bytes.Repeat([]byte("sample native event"), 60)
		for i := 0; i < 22; i++ {
			data[17] = byte(i / 2)
			frame := packPeerSingle(mode, data)
			a, b, err := unpackPeerMedia(mode, frame)
			if err != nil || b != nil || !bytes.Equal(a, data) {
				t.Fatal("lost retry or dynamic event")
			}
			for _, bad := range [][]byte{frame[:len(frame)-1], append(bytes.Clone(frame), 0), nil, make([]byte, maxNative+1)} {
				if _, _, err := unpackPeerMedia(mode, bad); err == nil {
					t.Fatal("invalid single")
				}
			}
			if i == 0 {
				t.Logf("mode=%d fixture native=%d frame=%d", mode, len(data), len(frame))
			}
		}
		opaque := make([]byte, 2048)
		rand.New(rand.NewSource(7)).Read(opaque)
		for _, raw := range [][]byte{opaque, make([]byte, 8), make([]byte, maxNative), make([]byte, maxNative+1)} {
			if packPeerSingle(mode, raw) != nil {
				t.Fatal("should preserve raw")
			}
		}
		for _, bad := range [][]byte{{peerTwin}, {3, 4}, append([]byte{peerTwin}, make([]byte, 17)...), append([]byte{peerTwin}, make([]byte, 15)...), {2, 0xff, 0xff, 1, 2}} {
			if a, b, err := unpackPeerMedia(mode, peerMediaFrame(mode, bad)); err == nil || a != nil || b != nil {
				t.Fatal("partially parsed malformed pair")
			}
		}
	}
}

func TestPeerBundleCapabilities(t *testing.T) {
	var e edgeClient
	r := pilotReply{Mode: "direct", PeerMedia: peerMediaProfile}
	if e.validPeerMedia(r) {
		t.Fatal("unnegotiated")
	}
	e.peerMedia = true
	if e.validPeerMedia(r) {
		t.Fatal("wrong profile")
	}
	e.cfg.peerOnly = true
	for _, mode := range []string{"direct", "direct_wss"} {
		r.Mode = mode
		if !e.validPeerMedia(r) {
			t.Fatal("active pair")
		}
	}
	for _, bad := range []pilotReply{{Mode: "direct", PeerBatch: true}, {Mode: "direct", PeerMedia: "future"}, {Mode: "installing", PeerMedia: peerMediaProfile}, {Mode: "relay_wss", PeerMedia: peerMediaProfile}} {
		if e.validPeerMedia(bad) {
			t.Fatal("unsupported profile")
		}
	}
	if !e.validPeerMedia(pilotReply{Mode: "direct"}) {
		t.Fatal("legacy")
	}
}

func TestLegacyPeerBundleGrantBatchesOnlyUDP(t *testing.T) {
	for _, mode := range []partyWireMode{partyWireDirectUDP, partyWireDirectWSS} {
		e, ctx, failures := nativeEdgeFixture(t)
		e.peerMedia, e.cfg.peerOnly = true, true
		if err := e.installRemote(ctx, peerView(1), failures); err != nil {
			t.Fatal(err)
		}
		native := e.native
		native.Installed = 1
		e.nativeExchange(native)
		out := make(chan Packet, 8)
		n := e.nodes[2]
		r := partyWireRoute{node: n, mode: mode, revision: 1, out: out, until: time.Now().Add(time.Second), peerMedia: true}
		if !e.installPartyWire(r) {
			t.Fatal("install")
		}
		other := r
		other.peerMedia = false
		if e.installPartyWire(other) {
			t.Fatal("changed negotiated profile")
		}
		var q peerLookahead
		var got [][]byte
		var wrote, processed int
		write := func(body []byte, framed bool) error {
			wrote++
			if !framed {
				got = append(got, body)
				return nil
			}
			a, b, err := unpackPeerMedia(mode, body)
			if err != nil {
				return err
			}
			got = append(got, a)
			if b != nil {
				got = append(got, b)
			}
			return nil
		}
		base := Packet{H: Header{Kind: 1, Source: e.cfg.Grant.Member, Target: 2, Scope: n.Route.Scope, Epoch: n.Route.Epoch}, At: time.Now(), Data: []byte("test0001")}
		grant := pilotReply{Mode: "direct", Revision: r.revision, PeerMedia: peerMediaProfile, PeerBatch: true, batchUntil: time.Now().Add(time.Second), until: r.until}
		e.refreshPeerBatch(r, grant)
		run := func(count int, twin bool) {
			t.Helper()
			a := base
			a.At = time.Now()
			for j := 1; j < count; j++ {
				out <- a
			}
			before := wrote
			if err := e.writePeerMedia(r, a, out, &q, write); err != nil {
				t.Fatal(err)
			}
			if wrote != before+1 || len(got) != processed+1+peerBundleInt(twin) {
				t.Fatalf("twin=%v native=%d processed=%d writes=%d", twin, len(got), processed, wrote)
			}
			for len(q.source(out)) > 0 {
				if err := e.writePeerMedia(r, <-q.source(out), out, &q, write); err != nil {
					t.Fatal(err)
				}
			}
			processed += count
			if len(got) != processed || int(e.sent.Load()) != processed {
				t.Fatal("accounting")
			}
		}
		run(2, false) // activation shield
		n.batchStart = time.Time{}
		run(1, false) // no neighbour
		twinAllowed := mode == partyWireDirectUDP
		run(2, twinAllowed)
		run(2, twinAllowed) // same native retry is still delivered
		n.handoff = &pendingUDP{}
		run(2, false)
		n.handoff = nil
		e.refreshPeerBatch(r, pilotReply{Revision: r.revision})
		run(2, false) // missing town permission
		e.refreshPeerBatch(r, grant)
		n.batchUntil = time.Now().Add(-time.Millisecond)
		run(2, false)
		e.refreshPeerBatch(r, grant)
		base.At = time.Now()
		out <- Packet{}
		if err := e.writePeerMedia(r, base, out, &q, write); err != nil {
			t.Fatal(err)
		}
		if len(q.source(out)) != 1 || (<-q.source(out)).Data != nil {
			t.Fatal("finish marker swallowed")
		}
		processed++
		base.Data = bytes.Repeat([]byte("event"), 100)
		run(1, false)
		base.Data = []byte("test0001")
		run(2, false) // quiet interval after larger event
		q.pauseUntil = time.Time{}
		out <- base
		fail := errors.New("write failed")
		tries := 0
		err := e.writePeerMedia(r, base, out, &q, func([]byte, bool) error { tries++; return fail })
		remaining := 1 - peerBundleInt(twinAllowed)
		dropped := uint64(1 + peerBundleInt(twinAllowed))
		if err != fail || tries != 1 || len(out) != remaining || e.nativeDropped.Load() != dropped {
			t.Fatalf("failed write accounting: tries=%d remaining=%d dropped=%d", tries, len(out), e.nativeDropped.Load())
		}
		next := r
		next.revision++
		if !e.installPartyWire(next) {
			t.Fatal("reconnect")
		}
		before := wrote
		if err := e.writePeerMedia(r, base, out, &q, write); err != nil || wrote != before {
			t.Fatal("stale writer")
		}
	}
}
func peerBundleInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
