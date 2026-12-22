package main

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"net/http"
	"testing"
	"time"
)

// Synthetic shapes only. Decoded 0x002d events are an upper-bound test,
// while independent opaque bytes stress the exact no-expansion fallback.
func syntheticEventPacket(seq uint32, count int) []byte {
	var body []byte
	for i := 0; i < count; i++ {
		child := make([]byte, 7+29)
		child[0], child[1] = 1, 0x2d
		binary.LittleEndian.PutUint32(child[3:], seq+uint32(i))
		event := child[7:]
		event[4], event[10] = 0xd, byte(i%4)
		binary.LittleEndian.PutUint32(event[14:], 90000+uint32(i%5))
		binary.LittleEndian.PutUint32(event[23:], uint32(i%4))
		body = append(binary.LittleEndian.AppendUint16(body, uint16(len(child))), child...)
	}
	h := binary.LittleEndian.AppendUint32([]byte{1}, seq)
	h = binary.LittleEndian.AppendUint16(h, uint16(len(body)))
	return append(append(h, 2, 0), body...)
}

func packetTestCodec() *Codec {
	return newCodec(bytes.Repeat([]byte{7}, 32), "packet-test", 1, 1, 1200, &Budget{limit: 1 << 20})
}

func TestPacketDeflateManagedRoundTrip(t *testing.T) {
	tx, rx := packetTestCodec(), packetTestCodec()
	a := &wssOrderedReliable{packetDeflate: true}
	b := &wssOrderedReliable{packetDeflate: true, pendingReceipts: make(chan uint64, 128)}
	route := Header{Source: 1, Target: 2, Scope: 3, Epoch: 4, PairRevision: 5, Kind: 1}
	run := func(label string, p []byte, expect byte, grantReceipt bool) {
		t.Helper()
		frames, err := a.encode(tx, route, p)
		if err != nil {
			t.Fatal(err)
		}
		total := 0
		var h Header
		var wire []byte
		for i, frame := range frames {
			total += len(frame)
			if i == 0 && expect != 0 {
				if _, _, err := rx.decodeTransportProfile(frame, time.Now(), false, true, func(Header) bool { return true }); err == nil {
					t.Fatal("managed UDP accepted the new format")
				}
				if _, _, err := rx.decodeProfile(frame, time.Now(), false, true, true, func(Header) bool { return false }); err == nil {
					t.Fatal("accepted revoked route")
				}
			}
			h, wire, err = rx.decodeProfile(frame, time.Now(), false, true, true, func(h Header) bool {
				return h.Scope == route.Scope && h.Epoch == route.Epoch && h.PairRevision == route.PairRevision && h.Source == route.Source && h.Target == route.Target
			})
			if err != nil || (i < len(frames)-1 && wire != nil) {
				t.Fatal("fragment assembly failed", err)
			}
		}
		if h.Ordered != (expect != 0) || (h.Ordered && wire[0] != expect) {
			t.Fatalf("%s unexpected encoding %v/%d", label, h.Ordered, wire[0])
		}
		previous := managedWSSWireSize(tx.mtu, len(p))
		if total > previous || (expect == 0 && total != previous) {
			t.Fatal("wire grew or raw changed")
		}
		if h.Ordered && wire[0] == packetDeflateToken {
			var legacy wssOrderedReliable
			if data, err := legacy.receive(h, wire); data != nil || err == nil {
				t.Fatal("missing negotiation accepted")
			}
		}
		out, err := b.receive(h, wire)
		if err != nil || !bytes.Equal(p, out) {
			t.Fatal("restored packet changed", err)
		}
		select {
		case receipt := <-b.pendingReceipts:
			if receipt != h.Datagram {
				t.Fatal("receipt not bound to this packet")
			}
			if grantReceipt {
				a.tx.Receipt(receipt, false)
			}
		default:
			if grantReceipt {
				t.Fatal("anchor lacked receipt")
			}
		}
		t.Logf("%s native=%d legacy_rlv2=%d output_rlv2=%d", label, len(p), previous, total)
	}
	ack := []byte{0, 2, 42, 0, 0, 0, 0, 0}
	run("native_ack", ack, 0, false)
	p := syntheticEventPacket(100, 8)
	run("equipment_8", p, 2, false)
	run("unconfirmed_repeat", p, 2, true)
	run("confirmed_repeat", p, 1, false)
	route.PairRevision++
	run("change_room_new_revision", p, 2, true)
	run("changed_body_same_sequence", syntheticEventPacket(100, 32), 2, true)
	run("complete_8192", bytes.Repeat([]byte{0x77}, maxNative), 2, false)
	opaque := make([]byte, maxNative)
	rand.New(rand.NewSource(44)).Read(opaque)
	run("opaque_8192", opaque, 0, false)
	mixed := append(append([]byte(nil), opaque[:2300]...), bytes.Repeat(ack, 130)...)
	run("mixed_fragmented", mixed, 2, false)
	b.receiveDisabled = true
	a.tx.Receipt(1, true)
	run("references_reset", p, 2, false)
	a.packetDeflate = false
	run("legacy_raw", p, 0, false)
	if a.packedSent.Load() != b.packedReceived.Load() || a.referencesSent.Load() != 1 {
		t.Fatal("wrong counter split")
	}
}

func TestPacketDeflateNegotiationAndLimits(t *testing.T) {
	h := http.Header{}
	if packetDeflateNegotiated(true, h) {
		t.Fatal("unrequested profile")
	}
	h.Set(packetDeflateHeader, packetDeflateProfile)
	if !packetDeflateNegotiated(true, h) || packetDeflateNegotiated(false, h) {
		t.Fatal("profile did not require ordered support")
	}
	h.Add(packetDeflateHeader, "other")
	if packetDeflateNegotiated(true, h) {
		t.Fatal("ambiguous profile")
	}
	if packWSSPacket(make([]byte, 191)) != nil || packWSSPacket(make([]byte, maxNative+1)) != nil {
		t.Fatal("size gate skipped")
	}
	good := packWSSPacket(make([]byte, maxNative))
	if good == nil {
		t.Fatal("expected a compressible maximum packet")
	}
	for _, bad := range [][]byte{nil, {2}, {2, 0, 1, 2}, good[:len(good)-1], append(bytes.Clone(good), 0),
		append([]byte{2, 0, 250}, good[3:]...), append([]byte{2, 32, 1}, good[3:]...)} {
		if data, err := unpackWSSPacket(bad); data != nil || err == nil {
			t.Fatal("accepted invalid compressed packet")
		}
	}
}

func TestPacketDeflateIndependentPackets(t *testing.T) {
	rng := rand.New(rand.NewSource(73))
	for i := 0; i < 1000; i++ {
		n := rng.Intn(maxNative) + 1
		p := make([]byte, n)
		rng.Read(p[:rng.Intn(n+1)])
		wire := packWSSPacket(p)
		if wire == nil {
			continue
		}
		out, err := unpackWSSPacket(wire)
		if err != nil || !bytes.Equal(p, out) || len(wire)+16 > len(p) {
			t.Fatal("lossless size invariant violated")
		}
	}
}

func BenchmarkPacketDeflate(b *testing.B) {
	p := syntheticEventPacket(1, 8)
	b.ReportAllocs()
	for b.Loop() {
		wire := packWSSPacket(p)
		if _, err := unpackWSSPacket(wire); err != nil {
			b.Fatal(err)
		}
	}
}
