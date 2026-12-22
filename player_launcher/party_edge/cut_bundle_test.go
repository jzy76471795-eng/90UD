package main

import (
	"bytes"
	"testing"
	"time"
)

// Exercise all three codecs together at the same handoff boundary. Computing
// the receipt from compressed wire data or folded events must fail this test.
func TestCutWithReadyCompressionAndResends(t *testing.T) {
	tx, rx := packetTestCodec(), packetTestCodec()
	sender := &wssOrderedReliable{packetDeflate: true, referenceDeflate: true}
	receiver := &wssOrderedReliable{packetDeflate: true, referenceDeflate: true, pendingReceipts: make(chan uint64, 8)}
	h := Header{Source: 1, Target: 2, Scope: 3, Epoch: 4, PairRevision: 5, Kind: 1}
	var a, b cutLane
	ack := []byte{0, 2, 42, 0, 0, 0, 0, 0}
	event := syntheticEventPacket(12, 8)
	sibling := syntheticEventPacket(13, 5)
	mixed := bytes.Join([][]byte{event, ack, sibling}, nil)
	for round, packet := range [][]byte{event, event, mixed, event} {
		if round == 3 {
			h.PairRevision++
		}
		expect := [][]byte{ack, packet}
		var frames [][]byte
		for _, p := range expect {
			a.record(p, true)
			f, err := sender.encode(tx, h, p)
			if err != nil || len(f) != 1 {
				t.Fatalf("round %d encode: %v", round, err)
			}
			frames = append(frames, f[0])
		}
		wire := readyJoin(frames[0], frames[1], tx.mtu)
		if wire == nil {
			t.Fatalf("round %d not eligible: %d", round, len(frames[1]))
		}
		n := 0
		err := readyRead(wire, true, rx.mtu, func(x []byte, _ int) error {
			meta, p, err := rx.decodeProfile(x, time.Now(), false, true, true, func(m Header) bool { return orderedRoute(m) == orderedRoute(h) })
			if err != nil {
				return err
			}
			if n == 1 && round == 1 && (!meta.Ordered || p[0] != 1) {
				t.Fatal("missing prior reference")
			}
			if n == 1 && round == 3 && meta.Ordered && p[0] == 1 {
				t.Fatal("crossed revision")
			}
			out, err := receiver.receive(meta, p)
			if err != nil {
				return err
			}
			if n >= 2 || !bytes.Equal(out, expect[n]) {
				t.Fatal("native mismatch")
			}
			b.record(out, false)
			n++
			if n == 1 && a.report().matches(b.report()) {
				t.Fatal("half-delivery marked complete")
			}
			return nil
		})
		if err != nil || n != 2 || !a.report().matches(b.report()) {
			t.Fatalf("round %d receive: %v", round, err)
		}
		select {
		case id := <-receiver.pendingReceipts:
			if round != 0 && round != 3 {
				t.Fatal("extra receipt")
			}
			sender.tx.Receipt(id, false)
		default:
			if round == 0 || round == 3 {
				t.Fatal("missing receipt")
			}
		}
	}
}
