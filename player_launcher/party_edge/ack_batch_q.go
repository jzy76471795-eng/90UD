package main

import (
	"encoding/binary"
	"sync"
	"time"
)

const ackBatchHeader = "X-Relay-Peer-Ack-Batch"
const ackBatchVersion = "cumulative-v1"
const peerAckTwin byte = 10

// This is a transport permission, never a statement about when the game
// created a datagram or whether a client consumed an ACK. Only pair two
// adjacent, byte-preserved cumulative ACKs for reliable data delivered by
// this route during the same permission. Ordinary gameplay stays untouched.
type ackBatchWindow struct {
	node            *edgeRoute
	phase, revision uint64
	start, until    time.Time
	mu              sync.Mutex
	fight           bool
	rows            [64]ackBatchData
}
type ackBatchData struct {
	sequence  uint32
	slot      byte
	delivered time.Time
	ambiguous bool
}

func (e *edgeClient) validACKWindow(v pilotReply) bool {
	if v.FightPair && (!e.fightPair || v.ACKWindow <= 1<<63) {
		return false
	}
	return v.ACKWindow == 0 || e.ackBatch && e.cfg.ParentIPC && e.cfg.peerOnly && e.roomPack && e.peerCompact &&
		v.PeerMedia == peerMediaProfile && v.PeerCompact && v.Mode == "direct" && !v.PeerBatch &&
		((!v.RoomSource && v.RoomPack == 0) || (v.RoomSource && e.roomV2 && v.RoomPack == v.ACKWindow)) && v.RoomPhase == 0 && (v.ACKWindow < 1<<63 || v.ACKWindow > 1<<63 && e.combatPack)
}

func (e *edgeClient) refreshACKWindowLocked(r partyWireRoute, v pilotReply, now time.Time) {
	n := r.node
	until := minTime(v.batchUntil, v.until)
	if !e.validACKWindow(v) || v.ACKWindow == 0 || r.mode != partyWireDirectUDP || !r.peerCompact || r.revision != v.Revision ||
		(v.RoomSource && (n.roomV2 == nil || n.roomV2.generation != v.ACKWindow)) || r.source != nil || !now.Before(until) {
		n.ackWindow = nil
		return
	}
	w := n.ackWindow
	if w == nil || w.phase != v.ACKWindow || w.fight != v.FightPair || !w.live(r, now) {
		w = &ackBatchWindow{fight: v.FightPair, node: n, phase: v.ACKWindow, revision: r.revision, start: now}
		n.ackWindow = w
	}
	w.until = until
}
func (w *ackBatchWindow) live(r partyWireRoute, now time.Time) bool {
	return w != nil && w.node != nil && w.node == r.node && r.mode == partyWireDirectUDP && r.peerCompact && r.peerMedia &&
		w.phase != 0 && w.revision != 0 && w.revision == r.revision && !now.Before(w.start) && now.Before(w.until)
}

func (w *ackBatchWindow) delivered(b []byte, now time.Time) {
	if len(b) < 10 || b[0] != 1 || b[7] > 9 || int(binary.LittleEndian.Uint16(b[5:])) != len(b)-9 {
		return
	}
	seq := binary.LittleEndian.Uint32(b[1:])
	w.mu.Lock()
	defer w.mu.Unlock()
	rec := &w.rows[seq%64]
	if !rec.delivered.IsZero() && rec.sequence == seq {
		rec.ambiguous = true
		return
	}
	*rec = ackBatchData{sequence: seq, slot: b[7], delivered: now}
}

func plainAck(b []byte) bool {
	return len(b) == 8 && b[0] == 0 && b[1] <= 9 && b[6] == 0 && b[7] == 0 && binary.LittleEndian.Uint32(b[2:]) != 0
}
func ackNeighbours(a, b []byte) bool {
	return plainAck(a) && plainAck(b) && a[1] == b[1] && binary.LittleEndian.Uint32(b[2:]) == binary.LittleEndian.Uint32(a[2:])+1
}
func (w *ackBatchWindow) eligible(p Packet) bool {
	if !plainAck(p.Data) || p.At.Before(w.start) || !p.At.Before(w.until) {
		return false
	}
	seq := binary.LittleEndian.Uint32(p.Data[2:]) - 1
	w.mu.Lock()
	v := w.rows[seq%64]
	w.mu.Unlock()
	return v.sequence == seq && !v.delivered.IsZero() && !v.ambiguous && !p.At.Before(v.delivered) && p.At.Sub(v.delivered) < 100*time.Millisecond
}
func (w *ackBatchWindow) sameSlot(p, q Packet) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	first := binary.LittleEndian.Uint32(p.Data[2:]) - 1
	second := binary.LittleEndian.Uint32(q.Data[2:]) - 1
	a, b := w.rows[first%64], w.rows[second%64]
	return a.slot == b.slot && a.sequence == first && b.sequence == second && !a.ambiguous && !b.ambiguous
}
func (e *edgeClient) receiveAckTwin(r partyWireRoute, h Header, data []byte) error {
	if len(data) != 25 || !ackNeighbours(data[9:17], data[17:]) {
		return errWire
	}
	e.mu.RLock()
	n := e.nodes[h.Source]
	var w *ackBatchWindow
	if n != nil {
		w = n.ackWindow
	}
	ok := e.ackBatch && w.live(r, time.Now()) && binary.BigEndian.Uint64(data[1:]) == w.phase
	e.mu.RUnlock()
	if !ok {
		e.rejected.Add(2)
		return nil
	}
	if err := e.receiveScopedWire(r, h, data[9:17:17], nil, w); err != nil {
		return err
	}
	return e.receiveScopedWire(r, h, data[17:], nil, w)
}
