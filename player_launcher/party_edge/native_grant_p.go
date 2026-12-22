package main

import (
	"encoding/hex"
	"os"
	"strings"
	"time"
)

const roomSourceHeader = "X-Relay-Peer-Room-Source"
const roomSourceVersion = "created-v1"

func nativeEventPipeName() string {
	name := os.Getenv("NINETYUS_NATIVE_EVENTS_PIPE")
	const prefix = `\\.\pipe\90us-relay-`
	suffix, ok := strings.CutPrefix(name, prefix)
	b, err := hex.DecodeString(suffix)
	if !ok || err != nil || len(b) != 16 || hex.EncodeToString(b) != suffix {
		return ""
	}
	return name
}

func (e *edgeClient) validSourceGrant(r pilotReply) bool {
	if r.RoomPack == 0 {
		return !r.RoomSource
	}
	if !e.roomPack || r.PeerBatch || r.PeerMedia != peerMediaProfile ||
		r.RoomPack >= 1<<63 && !e.combatPack || r.RoomPhase != 0 && r.RoomPhase != r.RoomPack {
		return false
	}
	if r.RoomSource {
		return r.Mode == "direct" && e.roomV2 && e.cfg.peerOnly && e.peerCompact && r.PeerCompact && r.RoomPhase == 0 && r.RoomPack != 1<<63
	}
	return r.Mode == "direct_wss"
}

// A live route can outlast multiple visits. Never mutate the old proof or
// attach a fresh one to a previously enqueued packet.
func (r partyWireRoute) sourceLocked(n *edgeRoute) *nativeRoomProof {
	if r.source != nil {
		return r.source
	}
	if n != nil && n == r.node && r.mode == partyWireDirectUDP && n.partyWire.revision == r.revision {
		return n.roomV2
	}
	return nil
}
func (e *edgeClient) refreshSourceLocked(r partyWireRoute, v pilotReply, now time.Time) {
	n := r.node
	if !e.roomV2 || !v.RoomSource || !e.validSourceGrant(v) || r.source != nil ||
		r.mode != partyWireDirectUDP || !r.peerCompact || v.Revision != r.revision ||
		!now.Before(minTime(v.batchUntil, v.until)) {
		n.roomV2 = nil
		return
	}
	if x := n.roomV2; x != nil && x.generation == v.RoomPack && now.Before(n.batchUntil) && x.live(r, now) {
		return
	}
	n.lastRoomPhase = v.RoomPack
	n.roomV2 = &nativeRoomProof{dynamic: true, node: n, outbound: Header{Kind: 1, Source: e.cfg.Grant.Member, Target: n.Route.Member, Scope: n.Route.Scope, Epoch: n.Route.Epoch},
		committed: now, until: now.Add(24 * time.Hour), revision: r.revision, generation: v.RoomPack, bilateral: true}
}
