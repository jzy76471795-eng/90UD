package main

import (
	"encoding/binary"
	"testing"
	"time"
)

func TestAckBatchRestrictionsQ(t *testing.T) {
	var e edgeClient
	e.cfg.ParentIPC = true
	e.cfg.peerOnly = true
	e.ackBatch = true
	e.peerCompact = true
	e.roomPack = true
	e.combatPack = true
	n := &edgeRoute{}
	r := partyWireRoute{node: n, mode: partyWireDirectUDP, revision: 4, peerMedia: true, peerCompact: true}
	now := time.Unix(4000, 0)
	v := pilotReply{Mode: "direct", ACKWindow: 71, PeerMedia: peerMediaProfile, PeerCompact: true, Revision: 4, until: now.Add(time.Second), batchUntil: now.Add(500 * time.Millisecond)}
	e.refreshACKWindowLocked(r, v, now)
	w := n.ackWindow
	if !w.live(r, now) || w.live(r, v.batchUntil) {
		t.Fatal("lease")
	}
	for _, kind := range []string{"source", "town", "phase", "wrong", "absent", "unknown", "mode", "combat", "controller"} {
		k := v
		switch kind {
		case "source":
			k.RoomSource = true
		case "town":
			k.PeerBatch = true
		case "phase":
			k.RoomPack = 71
		case "wrong":
			k.Revision = 2
		case "absent":
			k.ACKWindow = 0
		case "unknown":
			k.ACKWindow = 1 << 63
		case "mode":
			k.Mode = "direct_wss"
		case "combat":
			k.ACKWindow = 1<<63 + 1
			e.combatPack = false
		case "controller":
			e.ackBatch = false
		}
		e.refreshACKWindowLocked(r, k, now)
		if n.ackWindow != nil {
			t.Fatal("invalid grant", kind)
		}
		e.combatPack = true
		e.ackBatch = true
	}
	p := Packet{Data: []byte{0, 3, 11, 0, 0, 0, 0, 0}, At: now.Add(time.Millisecond)}
	q := Packet{Data: []byte{0, 3, 12, 0, 0, 0, 0, 0}, At: now.Add(2 * time.Millisecond)}
	if w.eligible(p) || !ackNeighbours(p.Data, q.Data) {
		t.Fatal("unobserved ACK")
	}
	data := func(seq uint32, slot byte) []byte {
		b := []byte{1, 0, 0, 0, 0, 1, 0, slot, 0, 10}
		binary.LittleEndian.PutUint32(b[1:], seq)
		return b
	}
	w.delivered(data(10, 1), now)
	w.delivered(data(11, 2), now)
	if !w.eligible(p) || !w.eligible(q) || w.sameSlot(p, q) {
		t.Fatal("wrong slot pair")
	}
	w.delivered(data(10, 1), now)
	if w.eligible(p) {
		t.Fatal("ambiguous retransmission")
	}
	for _, index := range []int{0, 1, 2, 6, 7} {
		b := append([]byte(nil), q.Data...)
		b[index]++
		if ackNeighbours(p.Data, b) {
			t.Fatal("nonpair", index)
		}
	}
	w.delivered(data(12, 1), now)
	if w.eligible(Packet{Data: []byte{0, 3, 13, 0, 0, 0, 0, 0}, At: now.Add(101 * time.Millisecond)}) {
		t.Fatal("late")
	}
}
