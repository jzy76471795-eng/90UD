package main

import (
	"bytes"
	"errors"
	"math/rand"
	"testing"
	"time"
)

func referenceRoute(rev uint64) partyWireRoute {
	return partyWireRoute{mode: partyWireDirectWSS, revision: rev, peerMedia: true, peerCompact: true, peerReference: true}
}

func TestPeerReferenceNegotiation(t *testing.T) {
	var e edgeClient
	e.cfg.peerOnly, e.peerMedia, e.peerCompact = true, true, true
	r := pilotReply{Mode: "direct_wss", PeerMedia: peerMediaProfile, PeerCompact: true, PeerReference: true}
	if e.validPeerMedia(r) {
		t.Fatal("unsolicited reference")
	}
	e.peerReference = true
	if !e.validPeerMedia(r) {
		t.Fatal("valid negotiation rejected")
	}
	for _, mode := range []string{"direct", "probing_wss", "relay_wss", "installing_wss"} {
		r.Mode = mode
		if e.validPeerMedia(r) {
			t.Fatal("uncommitted or wrong carrier")
		}
	}
	r.Mode = "direct_wss"
	r.PeerCompact = false
	if e.validPeerMedia(r) {
		t.Fatal("compact baseline required")
	}
	r.PeerReference = false
	if !e.validPeerMedia(r) {
		t.Fatal("legacy route lost")
	}
	for _, mode := range []partyWireMode{partyWireDirectUDP, partyWireRelayUDP, partyWireWaiting, partyWireRelayWSS} {
		d := referenceRoute(2)
		d.mode = mode
		if newPeerReferences(d) != nil {
			t.Fatal("reference on non-player WSS")
		}
	}
}

func TestPeerReferenceOrderedReplayAndDynamicState(t *testing.T) {
	tx, rx := newPeerReferences(referenceRoute(7)), newPeerReferences(referenceRoute(7))
	var frames, refs, delivered int
	stream := func(original []byte, text, wantRef bool) {
		t.Helper()
		saved := bytes.Clone(original)
		err := tx.send(original, text, func(wire []byte, marker bool) error {
			frames++
			ref := !marker && len(wire) == peerReferenceSize && compactTagged(wire) && wire[len(compactTag)] == peerReferenceToken
			if ref != wantRef {
				t.Fatalf("unexpected form at %d", frames)
			}
			if ref {
				refs++
			}
			var packet []byte
			var control string
			if marker {
				control = string(wire)
			} else {
				packet = wire
			}
			data, tag, err := rx.receive(packet, control)
			if err != nil {
				return err
			}
			if (tag != "") != text {
				t.Fatal("lost message type")
			}
			if text {
				data = []byte(tag)
			}
			if !bytes.Equal(data, saved) {
				t.Fatal("changed event")
			}
			delivered++
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	a := packPeerCompact(partyWireDirectWSS, syntheticEventPacket(42, 60))
	b := packPeerCompact(partyWireDirectWSS, syntheticEventPacket(43, 60))
	stream(a, false, false)
	stream(b, false, false)
	for i := 0; i < peerReferenceUses; i++ {
		stream(a, false, true)
	}
	stream(a, false, false)
	stream(a, false, true)
	stream(b, false, true)
	// An actual native that looks exactly like the reference prefix was escaped
	// before this layer. A repeated literal must decode back to the SAME text.
	collision := make([]byte, compactWSSMax)
	copy(collision, compactTag)
	collision[len(compactTag)] = peerReferenceToken
	escaped := escapeCompact(collision)
	stream(escaped, true, false)
	stream(escaped, true, true)
	for _, marker := range []string{"R00000000000000000000000000000001", "F00000000000000000000000000000001"} {
		if _, got, err := rx.receive(nil, marker); err != nil || got != marker {
			t.Fatal("handoff")
		}
	}
	stream(escaped, true, true)
	// Exact equality is required, including the binary versus text opcode.
	stream(escaped, false, false)
	stream(escaped, false, true)
	for _, n := range []int{8, peerReferenceMin - 1, maxNative} {
		raw := make([]byte, n)
		stream(raw, false, false)
		stream(raw, false, false)
	}
	if delivered != frames || refs != peerReferenceUses+5 || tx.last != rx.last {
		t.Fatal("lost ordered delivery")
	}
	t.Logf("full=%d ref=%d restored=%d", frames-refs, refs, delivered)
}

func TestPeerReferenceFailuresNoAnchor(t *testing.T) {
	tx := newPeerReferences(referenceRoute(5))
	data := bytes.Repeat([]byte{2}, 512)
	failure := errors.New("write failed")
	attempts := 0
	blocked := func(wire []byte, text bool) error { attempts++; return failure }
	if tx.send(data, false, blocked) != failure || tx.last != 0 || attempts != 1 {
		t.Fatal("anchored failed original")
	}
	if err := tx.send(data, false, func(wire []byte, text bool) error {
		if len(wire) != len(data) || tx.last != 0 {
			t.Fatal("anchored before WriteMessage completed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if tx.send(data, false, blocked) != failure || tx.slots[0].uses != 0 || attempts != 2 {
		t.Fatal("attempted duplicate write")
	}
	tx.slots[0].sent = time.Now().Add(-peerReferenceAge)
	if tx.find(data, false, time.Now()) != nil {
		t.Fatal("expired anchor")
	}
	original := bytes.Clone(data)
	data[0] = 3
	if !bytes.Equal(tx.slots[0].wire, original) {
		t.Fatal("stored caller memory")
	}
}

func TestPeerReferenceEvictionAndRevocation(t *testing.T) {
	tx, rx := newPeerReferences(referenceRoute(5)), newPeerReferences(referenceRoute(5))
	rng := rand.New(rand.NewSource(382))
	raw := make([]byte, 2048)
	rng.Read(raw)
	tx.remember(raw, false, time.Now())
	rx.remember(raw, false, time.Time{})
	ref := tx.encode(&tx.slots[0])
	for _, other := range []*peerReferenceCache{newPeerReferences(referenceRoute(5)), newPeerReferences(referenceRoute(6))} {
		if other.revision == 6 {
			other.remember(raw, false, time.Time{})
		}
		if _, _, err := other.receive(ref, ""); err == nil {
			t.Fatal("stale or unknown anchor")
		}
	}
	for _, idx := range []int{12, 20, 24, 26} {
		altered := bytes.Clone(ref)
		altered[idx] ^= 1
		if _, _, err := rx.receive(altered, ""); err == nil {
			t.Fatal("invalid revision/serial/length/checksum")
		}
	}
	for _, bad := range [][]byte{ref[:len(ref)-1], append(bytes.Clone(ref), 0)} {
		if _, _, err := rx.receive(bad, ""); err == nil {
			t.Fatal("bad size")
		}
	}
	for i := 0; i < peerReferenceSlots; i++ {
		data := make([]byte, 100+i)
		rng.Read(data)
		tx.remember(data, false, time.Now())
		rx.remember(data, false, time.Time{})
	}
	if tx.find(raw, false, time.Now()) != nil {
		t.Fatal("evicted send anchor")
	}
	if _, _, err := rx.receive(ref, ""); err == nil {
		t.Fatal("evicted receive anchor")
	}
	for _, s := range tx.slots {
		if cap(s.wire) >= maxNative {
			t.Fatal("unbounded retained memory")
		}
	}
}

func BenchmarkPeerReferenceRepeat(b *testing.B) {
	tx := newPeerReferences(referenceRoute(7))
	payload := packPeerCompact(partyWireDirectWSS, syntheticEventPacket(42, 60))
	bytesSent := 0
	write := func(p []byte, _ bool) error { bytesSent += len(p); return nil }
	for b.Loop() {
		if tx.send(payload, false, write) != nil {
			b.Fatal("write")
		}
	}
	b.ReportMetric(float64(bytesSent)/float64(b.N), "wire-B/op")
}
