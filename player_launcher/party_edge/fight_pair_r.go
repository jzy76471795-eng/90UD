package main

import (
	"encoding/binary"
	"time"
)

const fightPairHeader = "X-Relay-Peer-Fight-Pair"
const fightPairVersion = "reliable-v2"
const peerFightTwin byte = 11
const fightMax = 128

func (w *ackBatchWindow) allowsFight(r partyWireRoute, now time.Time) bool {
	return w.live(r, now) && w.fight && w.phase > 1<<63 && r.source == nil
}
func (e *edgeClient) tryFightTwin(r partyWireRoute, p Packet, out <-chan Packet, q *peerLookahead, write peerMediaWrite) (bool, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	now := time.Now()
	n := e.nodes[p.H.Target]
	reason := -1
	switch {
	case !e.fightPair:
		reason = b5Disabled
	case !r.matchesLocked(e, n, now):
		reason = b5Route
	case n.handoff != nil || n.cutGate != nil:
		reason = b5Switch
	case !n.ackWindow.allowsFight(r, now):
		reason = b5Permission
	case p.At.Before(n.ackWindow.start) || p.At.Before(n.batchStart):
		reason = b5Epoch
	case now.Sub(p.At) >= 100*time.Millisecond || p.At.After(now):
		reason = b5Age
	case p.UDP || p.source != nil || p.H.Source != e.cfg.Grant.Member || !e.permitsLocked(p.H):
		reason = b5Binding
	case len(q.held) != 0:
		reason = b5Held
	}
	if reason >= 0 {
		e.localMedia.countGateV(gateLease)
		e.localMedia.b5(b5Fight, reason)
		return false, nil
	}
	var b Packet
	select {
	case next, ok := <-out:
		if !ok {
			e.localMedia.countGateV(gateEmpty)
			e.localMedia.b5(b5Fight, b5Alone)
			return false, nil
		}
		b = next
	default:
		e.localMedia.countGateV(gateEmpty)
		e.localMedia.b5(b5Fight, b5Alone)
		return false, nil
	}
	badTiming := b.UDP || b.source != nil || b.H != p.H || b.At.Before(p.At) || b.At.After(now) || b.At.Sub(p.At) > 2*time.Millisecond
	if badTiming || !fightNeighbours(p.Data, b.Data) || !nativeGameDatagram(p.Data) || !nativeGameDatagram(b.Data) {
		if badTiming {
			e.localMedia.countGateV(gateTimingOrRoute)
			if b.UDP || b.source != nil || b.H != p.H {
				e.localMedia.b5(b5Fight, b5Binding)
			} else {
				e.localMedia.b5(b5Fight, b5Gap)
			}
		} else {
			e.localMedia.countGateV(gateNotNeighbours)
			if e.localMedia != nil {
				e.localMedia.b5(b5Fight, b5FightRelation(p.Data, b.Data))
			}
		}
		if q.held == nil {
			q.held = make(chan Packet, 1)
		}
		b.b5Hold()
		q.held <- b
		return false, nil
	}
	b.b5Leave()
	// Returning a paired write skips the single-message guard. The
	// validated second message is the later one, including on error.
	if r.peerMedia {
		q.guardSmallAfter(b.At)
	}
	frame := make([]byte, 10, 10+len(p.Data)+len(b.Data))
	frame[0] = peerFightTwin
	binary.BigEndian.PutUint64(frame[1:], n.ackWindow.phase)
	frame[9] = byte(len(p.Data))
	frame = append(append(frame, p.Data...), b.Data...)
	if err := write(frame, true); err != nil {
		e.localMedia.countGateV(gateWriteFailed)
		e.localMedia.b5(b5Fight, b5WriteError)
		if e.localMedia != nil {
			e.localMedia.transport(r, true, peerTraffic{failedNative: 2, headAge: now.Sub(p.At)})
		}
		e.nativeDropped.Add(2)
		return true, err
	}
	if e.localMedia != nil {
		e.localMedia.countGateV(gatePaired)
		e.localMedia.b5(b5Fight, b5Paired)
		e.localMedia.transport(r, true, peerTraffic{twin: true, fightTwin: true})
	}
	for _, pkt := range []Packet{p, b} {
		if e.cfg.ParentIPC {
			n.Progress.observe(pkt.Data, true, now)
		}
		if e.localMedia != nil {
			e.localMedia.qaNative(n.mediaLink, r.mode, true, pkt.Data, 3, now.Sub(pkt.At), e.qaRead(n, now))
		}
	}
	e.sent.Add(2)
	return true, nil
}

func splitFight(data []byte) (a, b []byte, phase uint64, ok bool) {
	if len(data) < 30 || len(data) > 10+2*fightMax || data[0] != peerFightTwin {
		return
	}
	split := 10 + int(data[9])
	if split > len(data)-10 {
		return
	}
	phase = binary.BigEndian.Uint64(data[1:])
	a, b = data[10:split:split], data[split:]
	ok = phase > 1<<63 && fightNeighbours(a, b)
	return
}

func (e *edgeClient) receiveFightTwin(r partyWireRoute, h Header, data []byte) error {
	a, b, phase, ok := splitFight(data)
	if !ok {
		return errWire
	}
	e.mu.RLock()
	n := e.nodes[h.Source]
	var w *ackBatchWindow
	if n != nil {
		w = n.ackWindow
	}
	ok = e.fightPair && w.allowsFight(r, time.Now()) && w.phase == phase
	e.mu.RUnlock()
	if !ok {
		e.rejected.Add(2)
		return nil
	}
	if err := e.receiveScopedWire(r, h, a, nil, w); err != nil {
		return err
	}
	return e.receiveScopedWire(r, h, b, nil, w)
}
