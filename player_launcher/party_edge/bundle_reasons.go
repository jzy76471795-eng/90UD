package main

import "sync/atomic"

// Only enabled by the existing local media audit. One result per candidate
// datagram at the head of an attempt. Records neither values nor identifiers.
const (
	b5Fight = iota
	b5Ack
	b5UDP8
	b5WSS8
	b5Families
)
const (
	b5Disabled = iota
	b5Source
	b5Alone
	b5Shape
	b5Route
	b5Switch
	b5Permission
	b5Epoch
	b5Age
	b5Binding
	b5Held
	b5Quiet
	b5MissingProof
	b5Gap
	b5Slot
	b5Sequence
	b5Neighbours
	b5WriteError
	b5Paired
	b5Reasons
)

var b5Channel = [b5Families]string{"udp_reliable", "udp_cumulative", "udp_eight_other", "wss_eight"}
var b5Reason = [b5Reasons]string{"disabled", "other_producer", "no_neighbour", "shape", "route_changed", "handoff", "no_permission", "before_window", "age", "binding", "held", "quiet", "no_delivery_proof", "timing", "slot", "sequence", "neighbour", "write_failed", "paired"}

type b5Audit [b5Families][b5Reasons]atomic.Uint64

func (a *peerMediaAudit) b5(kind, reason int) {
	if a != nil {
		a.bundleB5[kind][reason].Add(1)
	}
}
func (a *peerMediaAudit) takeB5() map[string]map[string]uint64 {
	out := make(map[string]map[string]uint64)
	for i, name := range b5Channel {
		for j, k := range b5Reason {
			if n := a.bundleB5[i][j].Swap(0); n > 0 {
				if out[name] == nil {
					out[name] = make(map[string]uint64)
				}
				out[name][k] = n
			}
		}
	}
	return out
}
func b5Eight(r partyWireRoute, p Packet) int {
	if r.mode == partyWireDirectWSS {
		return b5WSS8
	}
	if p.source == nil && plainAck(p.Data) {
		return b5Ack
	}
	return b5UDP8
}
func b5FightRelation(x, y []byte) int {
	a, ok := decodeFightS(x)
	if !ok {
		return b5Shape
	}
	b, ok := decodeFightS(y)
	if !ok {
		return b5Shape
	}
	if a.first[7] != b.first[7] || a.first[8] != b.first[8] {
		return b5Slot
	}
	if uint64(seqS(a.first))+1 != uint64(seqS(b.first)) {
		return b5Sequence
	}
	if !nativeGameDatagram(x) || !nativeGameDatagram(y) {
		return b5Shape
	}
	return b5Neighbours
}
