package main

import (
	"encoding/json"
	"net/http"
	"partyrelay/directparty"
	"testing"
	"time"
)

func TestVisitGrantP(t *testing.T) {
	now := time.Unix(10, 0)
	a, b := &relaySession{roomPack: true, roomSource: true, combatPack: true}, &relaySession{roomPack: true, roomSource: true, combatPack: true}
	pair := directparty.Pair{Low: 2, High: 3}
	h := make(http.Header)
	if acceptRoomSource(h, true) {
		t.Fatal("v1")
	}
	h.Set(roomSourceHeader, roomSourceVersion)
	if !acceptRoomSource(h, true) || acceptRoomSource(h, false) {
		t.Fatal("capability")
	}
	h.Add(roomSourceHeader, roomSourceVersion)
	if acceptRoomSource(h, true) {
		t.Fatal("duplicate")
	}
	g := peerMediaGate{explicit: true, sourceOK: true, continuity: 22, until: now.Add(time.Second), rooms: map[uint32]uint64{2: 12, 3: 12}}
	var rec visitGrant
	base := directSignalReply{Revision: 4, Mode: "direct", ValidForMS: 1000, PeerMedia: peerMediaProfile, PeerCompact: true}
	call := func(want uint64) {
		t.Helper()
		r := base
		rec.offer(&r, a, b, pair, g, now)
		if r.RoomPack != want || r.RoomSource != (want != 0) {
			t.Fatalf("got %d, want %d", r.RoomPack, want)
		}
		r.packMediaBits()
		buf, _ := json.Marshal(r)
		var fields map[string]interface{}
		if json.Unmarshal(buf, &fields) != nil || (fields["room_source"] == true) != (want != 0) {
			t.Fatal("wire")
		}
	}
	b.roomSource = false
	call(0)
	b.roomSource = true
	g.sourceOK = false
	call(0)
	g.sourceOK = true
	base.Mode = "direct_wss"
	call(0)
	base.Mode = "direct"
	base.PeerCompact = false
	call(0)
	base.PeerCompact = true
	base.PeerBatch = true
	call(0)
	base.PeerBatch = false
	base.ValidForMS = 499
	call(0)
	base.ValidForMS = 1000
	call(12)
	call(12)
	// Interim revoke even when no player polls, then an old visit replay.
	g.rooms[3] = 13
	rec.observe(g, pair, now)
	g.rooms[3] = 12
	call(0)
	g.rooms[2], g.rooms[3] = 14, 14
	call(14)
	g.continuity++
	call(0)
	g.rooms = nil
	const fight = uint64(1<<63 + 3)
	g.combat = map[uint32]uint64{2: fight, 3: fight}
	b.combatPack = false
	call(0)
	b.combatPack = true
	call(fight)
	g.until = now.Add(499 * time.Millisecond)
	call(0)
	g.until = now
	call(0)
	g.until = now.Add(time.Second)
	call(0)
	base.Revision++
	call(fight)
	base.Revision--
	call(0)
}

func TestVisitSetBoundP(t *testing.T) {
	now := time.Unix(40, 0)
	p := directparty.Pair{Low: 1, High: 2}
	s := &relaySession{roomPack: true, roomSource: true}
	g := peerMediaGate{explicit: true, sourceOK: true, continuity: 2, until: now.Add(time.Second)}
	var rec visitGrant
	for i := uint64(1); i <= 270; i++ {
		r := directSignalReply{Mode: "direct", PeerCompact: true, Revision: 8, PeerMedia: peerMediaProfile, ValidForMS: 2000}
		g.rooms = map[uint32]uint64{1: i, 2: i}
		rec.offer(&r, s, s, p, g, now)
		if r.RoomSource != (i <= 256) || len(rec.seen) > 256 {
			t.Fatal(i)
		}
	}
}
