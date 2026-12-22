package main

import "time"

// Only for peers with an explicitly negotiated generation-tagged UDP extension
// AND a producer which can commit a room before constructing native packets.
// Never derive this proof from sendto, arrival time, RIPC v1 or RoomPack.
// Immutable. Every new visit needs a new grant even on a reused carrier.
// No launcher, environment variable or old pilot response can mint a proof.
const peerRoomTwin byte = 9

type nativeRoomProof struct {
	dynamic              bool
	outbound             Header
	node                 *edgeRoute
	revision, generation uint64
	committed, until     time.Time
	bilateral            bool
	local                nativeLoopReceiptSource
}

// Implemented only by the opt-in localhost fixture. Parent IPC uses the
// original datagram without decoration even in that build.
type nativeLoopReceiptSource interface {
	prepareLocalReceipt(port uint16, data []byte) ([]byte, func(nativeACKReceipt))
}

func (s *nativeRoomProof) live(r partyWireRoute, now time.Time) bool {
	return s != nil && s.bilateral && (r.source == s || s.dynamic && r.source == nil) && r.mode == partyWireDirectUDP &&
		r.peerMedia && r.peerCompact && s.node != nil && r.node == s.node && s.revision != 0 &&
		s.revision == r.revision && s.generation != 0 && !s.committed.IsZero() &&
		!now.Before(s.committed) && now.Before(s.until)
}

// Called by the producer before a packet first enters the FIFO. Copy the
// original bytes so a later mutation cannot move data across the boundary.
func (s *nativeRoomProof) created(r partyWireRoute, h Header, data []byte, at time.Time) (Packet, bool) {
	if !s.live(r, at) || len(data) != 8 || h.Kind != 1 || h != s.outbound {
		return Packet{}, false
	}
	return Packet{H: h, At: at, Data: append([]byte(nil), data...), source: s}, true
}

func (r partyWireRoute) twinPermitted(n *edgeRoute, p Packet, now time.Time) bool {
	proof := r.sourceLocked(n)
	if !now.Before(n.batchUntil) || p.source != proof {
		return false
	}
	if proof != nil {
		return proof.live(r, now) && p.H == proof.outbound && !p.At.Before(proof.committed) && n.batchPhase == proof.generation
	}
	return n.batchPhase == 0 || r.mode == partyWireDirectWSS
}

// An explicit in-process producer can enqueue only with its original grant.
// Never bind a queued datagram to a replacement route or renew its timestamp.
func (e *edgeClient) offerCreated(r partyWireRoute, p Packet) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	n := e.nodes[p.H.Target]
	now := time.Now()
	if p.source == nil || p.source != r.sourceLocked(n) || !p.source.live(r, now) ||
		!r.matchesLocked(e, n, now) || n.handoff != nil || n.cutGate != nil || n.batchPhase != p.source.generation || p.H != p.source.outbound ||
		p.H.Source != e.cfg.Grant.Member || !e.permitsLocked(p.H) || p.UDP || len(p.Data) != 8 ||
		p.At.Before(p.source.committed) || p.At.After(now) || now.Sub(p.At) >= 100*time.Millisecond {
		return false
	}
	e.b5Prepare(r, &p)
	select {
	case r.out <- p:
		e.b5Enqueued(r, p)
		if e.localMedia != nil {
			e.localMedia.transport(r, true, peerTraffic{pending: len(r.out), offered: 1, offeredBytes: len(p.Data)})
		}
		return true
	default:
		p.b5Leave()
		if e.localMedia != nil {
			e.localMedia.transport(r, true, peerTraffic{full: true, pending: cap(r.out), offered: 1, offeredBytes: len(p.Data)})
		}
		return false
	}
}
