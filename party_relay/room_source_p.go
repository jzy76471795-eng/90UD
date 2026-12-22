package main

import (
	"net/http"
	"partyrelay/directparty"
	"time"
)

const fightPairHeader = "X-Relay-Peer-Fight-Pair"
const fightPairVersion = "reliable-v2"
const ackBatchHeader = "X-Relay-Peer-Ack-Batch"
const ackBatchVersion = "cumulative-v1"
const roomSourceHeader = "X-Relay-Peer-Room-Source"
const roomSourceVersion = "created-v1"

func acceptRoomSource(h http.Header, prerequisites bool) bool {
	return prerequisites && len(h.Values(roomSourceHeader)) == 1 && h.Get(roomSourceHeader) == roomSourceVersion
}

// One record per pair, protected by directController.mu. A revoked visit
// cannot become fresh on a later poll. Once the bounded set fills, keep
// forwarding as individual peer datagrams for the rest of this pairing.
type visitGrant struct {
	revision, phase, continuity uint64
	seen                        map[uint64]bool
}

func (g peerMediaGate) sourcePhase(pair directparty.Pair, now time.Time) uint64 {
	if !g.explicit || !g.sourceOK || g.continuity == 0 || !now.Before(g.until) ||
		pair.Low == 0 || pair.High <= pair.Low || g.batch[pair.Low] || g.batch[pair.High] {
		return 0
	}
	x, y := g.rooms[pair.Low], g.rooms[pair.High]
	c, d := g.combat[pair.Low], g.combat[pair.High]
	if x != 0 && x == y && x < 1<<63 && c == 0 && d == 0 {
		return x
	}
	if x == 0 && y == 0 && c == d && c > 1<<63 {
		return c
	}
	return 0
}
func (v *visitGrant) observe(g peerMediaGate, p directparty.Pair, now time.Time) {
	if v.continuity != g.continuity || v.phase != g.sourcePhase(p, now) {
		v.phase = 0
	}
}
func (v *visitGrant) offer(r *directSignalReply, s, peer *relaySession, p directparty.Pair, g peerMediaGate, now time.Time) {
	v.observe(g, p, now)
	if r.Mode != "direct" || r.Revision == 0 || r.Revision < v.revision || r.ValidForMS < 500 ||
		r.PeerBatch || r.RoomPack != 0 || r.PeerMedia != peerMediaProfile || !r.PeerCompact ||
		!(s.roomSource && peer.roomSource || s.ackBatch && peer.ackBatch) || !s.roomPack || !peer.roomPack || g.until.Sub(now) < peerBatchWindow {
		return
	}
	phase := g.sourcePhase(p, now)
	if phase == 0 || phase > 1<<63 && (!s.combatPack || !peer.combatPack) {
		return
	}
	if v.revision != r.Revision {
		*v = visitGrant{revision: r.Revision, seen: make(map[uint64]bool)}
	}
	if v.phase == 0 {
		if v.seen[phase] || len(v.seen) >= 256 {
			return
		}
		v.phase, v.continuity = phase, g.continuity
		v.seen[phase] = true
	}
	// Legacy game ACKs cannot be marked as originating in a room. Grant
	// separately scoped transport batching only; never mint a producer ticket.
	if s.roomSource && peer.roomSource {
		r.RoomSource = true
		r.RoomPack = v.phase
	}
	if s.ackBatch && peer.ackBatch {
		r.ACKWindow = v.phase
		r.FightPair = v.phase > 1<<63 && s.fightPair && peer.fightPair
	}
}
