package main

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func TestRFightBoundaries(t *testing.T) {
	mk := func(n int, seq uint32) []byte {
		b := make([]byte, n)
		b[0] = 1
		b[7] = 4
		binary.LittleEndian.PutUint32(b[1:], seq)
		binary.LittleEndian.PutUint16(b[5:], uint16(n-9))
		return b
	}
	a, b := mk(128, 17), mk(10, 18)
	wrap := func(a, b []byte) []byte {
		h := make([]byte, 10)
		h[0] = peerFightTwin
		h[1] = 128
		h[8] = 1
		h[9] = byte(len(a))
		return append(append(h, a...), b...)
	}
	data := wrap(a, b)
	x, y, p, ok := splitFight(data)
	if !ok || p != 1<<63+1 || !bytes.Equal(x, a) || !bytes.Equal(y, b) {
		t.Fatal("boundary pair")
	}
	for i := range data {
		if _, _, _, ok := splitFight(data[:i]); ok {
			t.Fatal("truncated")
		}
	}
	for _, i := range []int{0, 1, 8, 9, 10, 11, 15, 17, 18, 138, 139, 143, 145, 146} {
		d := bytes.Clone(data)
		d[i] ^= 1
		if i == 1 {
			d[i] = 0
		}
		if _, _, _, ok := splitFight(d); ok {
			t.Fatal("altered", i)
		}
	}
	for _, d := range [][]byte{wrap(mk(10, 0xffffffff), mk(10, 0)), wrap(a, mk(129, 18)), wrap(a, mk(10, 17)), wrap(mk(9, 17), b), append(data, 0)} {
		if _, _, _, ok := splitFight(d); ok {
			t.Fatal("shape")
		}
	}
}
func TestRFightBilateral(t *testing.T) {
	var e edgeClient
	e.cfg.ParentIPC = true
	e.cfg.peerOnly = true
	e.ackBatch = true
	e.peerCompact = true
	e.roomPack = true
	e.combatPack = true
	e.fightPair = true
	n := &edgeRoute{}
	r := partyWireRoute{node: n, mode: partyWireDirectUDP, revision: 4, peerMedia: true, peerCompact: true}
	now := time.Unix(4000, 0)
	v := pilotReply{Mode: "direct", ACKWindow: 1<<63 + 1, FightPair: true, PeerMedia: peerMediaProfile, PeerCompact: true, Revision: 4, until: now.Add(time.Second), batchUntil: now.Add(500 * time.Millisecond)}
	e.refreshACKWindowLocked(r, v, now)
	w := n.ackWindow
	if !w.allowsFight(r, now) || w.allowsFight(r, v.batchUntil) {
		t.Fatal("lease")
	}
	v.FightPair = false
	e.refreshACKWindowLocked(r, v, now)
	if n.ackWindow == nil || n.ackWindow == w || n.ackWindow.allowsFight(r, now) {
		t.Fatal("fight-only revocation")
	}
	v.FightPair = true
	for _, phase := range []uint64{0, 1, 1 << 63} {
		v.ACKWindow = phase
		if e.validACKWindow(v) {
			t.Fatal("no combat")
		}
	}
	v.ACKWindow = 1<<63 + 2
	e.fightPair = false
	if e.validACKWindow(v) {
		t.Fatal("local opt-out")
	}
}
