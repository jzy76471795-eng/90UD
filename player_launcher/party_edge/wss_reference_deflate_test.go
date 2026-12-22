package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/rand"
	"net/http"
	"testing"
	"time"

	ordered "90us.local/ordered-reliable"
)

func TestWSSReferenceDeflateNegotiation(t *testing.T) {
	h := http.Header{}
	h.Set(ordered.Header, ordered.Profile)
	h.Set(packetDeflateHeader, packetDeflateProfile)
	if referenceDeflateNegotiated(true, h) {
		t.Fatal("legacy")
	}
	h.Set(referenceDeflateHeader, referenceDeflateProfile)
	if referenceDeflateNegotiated(false, h) || !referenceDeflateNegotiated(true, h) {
		t.Fatal("wrong negotiation")
	}
	h.Add(referenceDeflateHeader, referenceDeflateProfile)
	if referenceDeflateNegotiated(true, h) {
		t.Fatal("duplicate")
	}
	h.Set(referenceDeflateHeader, "other")
	if referenceDeflateNegotiated(true, h) {
		t.Fatal("other version")
	}
	h.Set(referenceDeflateHeader, referenceDeflateProfile)
	h.Add(ordered.Header, ordered.Profile)
	if referenceDeflateNegotiated(true, h) {
		t.Fatal("ambiguous baseline")
	}
}

func TestWSSReferenceDeflateRoundTrip(t *testing.T) {
	tx, rx := packetTestCodec(), packetTestCodec()
	a := &wssOrderedReliable{packetDeflate: true, referenceDeflate: true}
	b := &wssOrderedReliable{packetDeflate: true, referenceDeflate: true, pendingReceipts: make(chan uint64, 8)}
	route := Header{Source: 1, Target: 2, Scope: 3, Epoch: 4, PairRevision: 5, Kind: 1}
	base := syntheticEventPacket(12, 8)
	ack := []byte{0, 2, 42, 0, 0, 0, 0, 0}
	sibling := syntheticEventPacket(13, 80)
	mixed := bytes.Join([][]byte{base, ack, sibling}, nil)
	check := func(label string, native []byte, token byte, wantReceipt bool) uint64 {
		t.Helper()
		stream, mode := a.tx.Encode(orderedRoute(route), native)
		frames, err := a.encode(tx, route, native)
		if err != nil {
			t.Fatal(err)
		}
		var h Header
		var wire []byte
		total := 0
		for _, frame := range frames {
			total += len(frame)
			h, wire, err = rx.decodeProfile(frame, time.Now(), false, true, true, func(h Header) bool {
				return orderedRoute(h) == orderedRoute(route)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if len(wire) == 0 || h.Ordered != (token != 0) || token != 0 && wire[0] != token {
			t.Fatalf("%s unexpected representation (ordered=%t, length=%d)", label, h.Ordered, len(wire))
		}
		if token == referenceDeflateToken {
			if mode != ordered.Reference || total >= managedWSSWireSize(tx.mtu, len(stream)) {
				t.Fatal("wire did not shrink")
			}
			for _, invalid := range []Header{
				{Ordered: true, Kind: 2, PairRevision: 5}, {Ordered: true, Kind: 1, PairRevision: 0},
			} {
				if out, err := b.receive(invalid, wire); err == nil || out != nil {
					t.Fatal("non-game carrier")
				}
			}
			legacy := &wssOrderedReliable{packetDeflate: true}
			if out, err := legacy.receive(h, wire); err == nil || out != nil {
				t.Fatal("unnegotiated")
			}
			cold := &wssOrderedReliable{packetDeflate: true, referenceDeflate: true, resetWake: make(chan struct{}, 1)}
			if out, err := cold.receive(h, wire); !errors.Is(err, ordered.ErrReference) || out != nil || !cold.receiveDisabled || cold.resetID.Load() != h.Datagram {
				t.Fatal("unavailable anchor must reset")
			}
			if out, err := cold.receive(Header{}, ack); err != nil || !bytes.Equal(out, ack) {
				t.Fatal("raw ACK after missing anchor")
			}
			t.Logf("%s native=%d prior_rlv2=%d now_rlv2=%d", label, len(native), managedWSSWireSize(tx.mtu, len(stream)), total)
		}
		out, err := b.receive(h, wire)
		if err != nil || !bytes.Equal(out, native) {
			t.Fatalf("%s changed bytes: %v", label, err)
		}
		select {
		case id := <-b.pendingReceipts:
			if !wantReceipt || id != h.Datagram {
				t.Fatal("extra dictionary receipt")
			}
			return id
		default:
			if wantReceipt {
				t.Fatal("missing dictionary receipt")
			}
			return 0
		}
	}
	check("ack", ack, 0, false)
	id := check("anchor", base, packetDeflateToken, true)
	check("pending-retry", base, packetDeflateToken, true)
	a.tx.Receipt(id, false)
	check("pure-retry", base, 1, false)
	a.referenceDeflate = false
	check("v1 mixed", mixed, 1, false)
	a.referenceDeflate = true
	check("retry+ack+new", mixed, referenceDeflateToken, false)
	check("retry+ack+new again", mixed, referenceDeflateToken, false)
	// An inline new sibling inside a reference must not enter either cache.
	check("new sibling alone", sibling, packetDeflateToken, true)
	check("changed same sequence", syntheticEventPacket(12, 12), packetDeflateToken, true)
	route.PairRevision++
	check("new revision", mixed, packetDeflateToken, true)
	a.tx.Receipt(id, true)
	check("reset", mixed, packetDeflateToken, true)
	if a.packedRefSent.Load() != 2 || b.packedRefReceived.Load() != 2 || a.packedRefSaved.Load() == 0 || a.referencesSent.Load() != 4 || b.referencesReceived.Load() != 4 {
		t.Fatal("incorrect counters")
	}
}

func TestWSSReferenceDeflateLimits(t *testing.T) {
	stream := bytes.Repeat([]byte{1, 0, 1, 0}, 1024)
	packed := packWSSReference(stream)
	if packed == nil {
		t.Fatal("fixture")
	}
	tooLarge := bytes.Clone(packed)
	binary.BigEndian.PutUint16(tooLarge[1:3], maxNative+1)
	noise := make([]byte, maxNative)
	rand.New(rand.NewSource(3)).Read(noise)
	noise[0] = 1
	if packWSSReference(noise) != nil || packWSSReference(stream[:100]) != nil {
		t.Fatal("expansion")
	}
	for _, bad := range [][]byte{packed[:len(packed)-1], append(bytes.Clone(packed), 1), tooLarge, packWSSPacket(stream),
		packWSSToken(bytes.Repeat([]byte{packetDeflateToken}, 1024), referenceDeflateToken),
		packWSSToken(bytes.Repeat([]byte{referenceDeflateToken}, 1024), referenceDeflateToken),
	} {
		if out, err := unpackWSSReference(bad); err == nil || out != nil {
			t.Fatal("invalid reference encoding")
		}
	}
}
