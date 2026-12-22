package main

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"testing"
	"time"
)

func TestPeerCompactNegotiation(t *testing.T) {
	var e edgeClient
	e.cfg.peerOnly, e.peerMedia = true, true
	r := pilotReply{Mode: "direct", PeerMedia: peerMediaProfile, PeerCompact: true}
	if e.validPeerMedia(r) {
		t.Fatal("unnegotiated")
	}
	e.peerCompact = true
	for _, mode := range []string{"direct", "direct_wss"} {
		r.Mode = mode
		if !e.validPeerMedia(r) {
			t.Fatal("negotiated active carrier")
		}
	}
	r.PeerMedia = ""
	if e.validPeerMedia(r) {
		t.Fatal("missing baseline profile")
	}
}

func TestPeerCompactRoomPause(t *testing.T) {
	e, ctx, failures := nativeEdgeFixture(t)
	e.peerMedia, e.cfg.peerOnly, e.peerCompact = true, true, true
	if err := e.installRemote(ctx, peerView(1), failures); err != nil {
		t.Fatal(err)
	}
	native := e.native
	native.Installed = 1
	e.nativeExchange(native)
	out := make(chan Packet, 8)
	n := e.nodes[2]
	r := partyWireRoute{node: n, mode: partyWireDirectUDP, revision: 1, out: out, until: time.Now().Add(time.Second), peerMedia: true, peerCompact: true}
	if !e.installPartyWire(r) {
		t.Fatal("route")
	}
	old := r
	old.peerCompact = false
	if e.installPartyWire(old) {
		t.Fatal("profile changed on existing route")
	}
	n.batchStart = time.Time{}
	first := Packet{H: Header{Kind: 1, Source: e.cfg.Grant.Member, Target: 2, Scope: n.Route.Scope, Epoch: n.Route.Epoch}, At: time.Now().Add(-time.Millisecond), Data: []byte("00000000")}
	grant := pilotReply{Mode: "direct", Revision: r.revision, PeerMedia: peerMediaProfile, PeerCompact: true, PeerBatch: true, batchUntil: time.Now().Add(500 * time.Millisecond), until: r.until}
	e.refreshPeerBatch(r, grant)
	out <- first
	var q peerLookahead
	writes := 0
	write := func(data []byte, encoded bool) error {
		writes++
		if encoded || len(data) != 8 {
			t.Fatal("batch crossed permission boundary")
		}
		return nil
	}
	if err := e.writePeerMedia(r, first, out, &q, write); err != nil || len(out) != 1 {
		t.Fatal("old packet consumed a neighbour")
	}
	e.refreshPeerBatch(r, pilotReply{})
	first.At = time.Now()
	out <- first
	for len(out) > 0 {
		if err := e.writePeerMedia(r, <-out, out, &q, write); err != nil {
			t.Fatal(err)
		}
	}
	if writes != 3 {
		t.Fatal("missing native write")
	}
}

func TestPeerCompactLossless(t *testing.T) {
	rng := rand.New(rand.NewSource(239))
	for _, mode := range []partyWireMode{partyWireDirectUDP, partyWireDirectWSS} {
		for _, count := range []int{6, 12, 24, 46, 60, 80, 150, 215} {
			orig := syntheticEventPacket(123456, count)
			h := packPeerSingle(mode, orig)
			i := packPeerCompact(mode, orig)
			if i == nil || len(h) > 0 && len(i) > len(h) {
				t.Fatal("non-improving extension")
			}
			if _, _, err := unpackPeerMedia(mode, i); err == nil {
				t.Fatal("legacy accepted unsupported encoding")
			}
			t.Logf("mode=%d rows=%d native=%d H=%d I=%d", mode, count, len(orig), len(h), len(i))
			for j := 0; j < 25; j++ {
				// Resends are independent. Change arbitrary event content including
				// uint8 wraparound, sequence fields and individual equipment bytes.
				if j%2 == 1 {
					orig[11+rng.Intn(36)+38*rng.Intn(count)] = byte(rng.Intn(256))
				}
				raw := bytes.Clone(orig)
				wire := packPeerCompact(mode, orig)
				data, b, err := unpackPeerCompact(mode, wire)
				if err != nil || b != nil || !bytes.Equal(raw, data) || !bytes.Equal(raw, orig) {
					t.Fatal("changed record")
				}
			}
		}
		for size := 1; size <= maxNative; size += 17 {
			src := make([]byte, size)
			rng.Read(src)
			if size > 50 {
				width := 1 + rng.Intn(20)
				for i := 16 + width; i < size-5; i++ {
					src[i] = src[i-width]
				}
			}
			body := packPeerCompact(mode, src)
			if body == nil {
				continue
			}
			got, other, err := unpackPeerCompact(mode, body)
			if err != nil || other != nil || !bytes.Equal(got, src) || len(body)+packetDeflateSaving > len(src) {
				t.Fatal("periodic data")
			}
		}
		opaque := make([]byte, 2048)
		rng.Read(opaque)
		for _, raw := range [][]byte{opaque, make([]byte, maxNative), make([]byte, maxNative+1), make([]byte, 8)} {
			if packPeerCompact(mode, raw) != nil {
				t.Fatal("expected original")
			}
		}
	}
}

func TestPeerCompactEscapeAndMalformed(t *testing.T) {
	for _, size := range []int{4, 8, 123, 4096} {
		raw := make([]byte, size)
		copy(raw, compactTag)
		wire := escapeCompact(raw)
		if !compactTagged(raw) || len(wire) > maxNative {
			t.Fatal("escaped range")
		}
		got, b, err := unpackPeerCompact(partyWireDirectWSS, wire)
		if err != nil || b != nil || !bytes.Equal(got, raw) {
			t.Fatal("collision")
		}
	}
	maxRaw := make([]byte, maxNative)
	copy(maxRaw, compactTag)
	if compactTagged(maxRaw) {
		t.Fatal("max native must be unmodified")
	}
	malformed := [][]byte{{3, 0, 25, 0, 0}, {3, 0, 50, 64, 64, 1}, {3, 0xff, 0xfe, 0, 0, 3}, {4, 0, 1}, {5, 1, 0, 1}, make([]byte, maxNative+1)}
	run := compactRuns(make([]byte, 80))
	malformed = append(malformed, run[:len(run)-1], append(bytes.Clone(run), 1))
	event := syntheticEventPacket(555, 60)
	d := compactDeltas(event)
	malformed = append(malformed, d[:len(d)-1], append(bytes.Clone(d), 1))
	binary.LittleEndian.PutUint16(event[9:], 65535)
	malformed = append(malformed, packWSSToken(event, compactDeltaToken))
	for _, bad := range malformed {
		if a, b, err := unpackPeerCompact(partyWireDirectUDP, bad); err == nil || a != nil || b != nil {
			t.Fatal("invalid compact frame")
		}
		for _, wire := range [][]byte{append([]byte(compactTag), bad...), peerMediaFrame(partyWireDirectWSS, bad)} {
			if a, b, err := unpackPeerCompact(partyWireDirectWSS, wire); err == nil || a != nil || b != nil {
				t.Fatal("invalid WSS frame")
			}
		}
	}
}

func BenchmarkPeerCompact(b *testing.B) {
	event := syntheticEventPacket(123456, 60)
	for _, item := range []struct {
		name string
		f    func(partyWireMode, []byte) []byte
	}{{"H", packPeerSingle}, {"I", packPeerCompact}} {
		b.Run(item.name, func(b *testing.B) {
			for b.Loop() {
				_ = item.f(partyWireDirectUDP, event)
			}
		})
	}
}
