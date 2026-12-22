package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"time"
)

// bundle-v1 never caches state from a previous datagram. Kind 1 in this
// envelope is exactly two 8-byte natives, kind 2 is the bounded single-v1
// DEFLATE format. Incompressible or max-size natives keep their old framing.
const (
	peerMediaHeader       = "X-Relay-Peer-Media"
	peerMediaProfile      = "bundle-v1"
	peerTwin         byte = 1
)

func (e *edgeClient) validPeerMedia(r pilotReply) bool {
	if r.PeerUDPReference && (!e.peerUDPReference || !r.PeerCompact || r.Mode != "direct") {
		return false
	}
	if r.PeerReference && (!e.peerReference || !r.PeerCompact || r.Mode != "direct_wss") {
		return false
	}
	if r.PeerCompact && (!e.peerCompact || r.PeerMedia != peerMediaProfile) {
		return false
	}
	if r.PeerMedia == "" {
		return !r.PeerBatch
	}
	return e.cfg.peerOnly && e.peerMedia && r.PeerMedia == peerMediaProfile &&
		(r.Mode == "direct" || r.Mode == "direct_wss")
}

// WSS pairs require matching nonzero live generations at both ends.
// A missing grant never renews the receive or transmit window.
func (e *edgeClient) refreshPeerBatch(route partyWireRoute, response pilotReply) {
	if !route.peerMedia {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	n := route.node
	if n == nil || !route.matchesLocked(e, n, time.Now()) || e.nodes[n.Route.Member] != n {
		return
	}
	now := time.Now()
	if response.RoomSource {
		now = nativeClock()
	}
	// UDP needs both a new bilateral producer grant AND an exact fresh
	// phase hint. A legacy RoomPack hint alone can never enable UDP.
	phase := response.RoomPack
	e.refreshSourceLocked(route, response, now)
	e.refreshACKWindowLocked(route, response, now)
	room := phase != 0 && !response.PeerBatch && e.roomPack && route.mode == partyWireDirectWSS && response.Mode == "direct_wss"
	if route.source != nil {
		room = !response.PeerBatch && e.roomPack && response.Mode == "direct" && route.source.generation == phase && route.source.live(route, now)
	} else if n.roomV2 != nil {
		room = true
	}
	if (n.batchPhase != phase || !now.Before(n.batchUntil)) && n.batchStart.Before(now) {
		n.batchStart = now
	}
	n.batchUntil = time.Time{}
	if e.localMedia != nil && n.batchPhase != phase {
		n.qaRoom++
	}
	n.batchPhase = phase
	if (room || phase == 0 && response.PeerBatch && route.mode != partyWireDirectWSS) && response.PeerMedia == peerMediaProfile && response.Revision == route.revision {
		n.batchUntil = minTime(response.batchUntil, response.until)
	}
}

// WSS binary messages remain opaque even when they start with a token.
// Media is a distinct ordered text message. Count text overhead before
// deciding whether to compress a single datagram.
func peerMediaFrame(mode partyWireMode, body []byte) []byte {
	if mode == partyWireDirectUDP {
		return body
	}
	return base64.RawStdEncoding.AppendEncode([]byte{'M'}, body)
}

func packPeerSingle(mode partyWireMode, data []byte) []byte {
	if len(data) >= maxNative || len(data) < packetDeflateMinimum {
		return nil
	}
	body := packWSSPacket(data)
	if body == nil {
		return nil
	}
	// Only the negotiated direct bundle sees this extra pass. Limit the
	// work to moderately sized packets already compressed at least 2:1.
	if len(data) > packetRefineMax && len(data) <= 3072 && len(body) >= 128 && 2*len(body) <= len(data) {
		body = refinePackedBody(data, body)
	}
	if mode == partyWireDirectWSS && 1+base64.RawStdEncoding.EncodedLen(len(body))+packetDeflateSaving > len(data) {
		return nil
	}
	return peerMediaFrame(mode, body)
}

func unpackPeerMedia(mode partyWireMode, body []byte) (a, b []byte, err error) {
	if len(body) < 2 || len(body) > maxNative {
		return nil, nil, errWire
	}
	if mode == partyWireDirectWSS {
		if body[0] != 'M' {
			return nil, nil, errWire
		}
		decoded, err := base64.RawStdEncoding.Strict().AppendDecode(nil, body[1:])
		if err != nil || len(decoded) < 2 || 1+base64.RawStdEncoding.EncodedLen(len(decoded)) != len(body) {
			return nil, nil, errWire
		}
		body = decoded
	} else if mode != partyWireDirectUDP {
		return nil, nil, errWire
	}
	switch body[0] {
	case peerTwin:
		if len(body) != 17 {
			return nil, nil, errWire
		}
		return body[1:9:9], body[9:], nil
	case packetDeflateToken:
		a, err = unpackWSSPacket(body)
		if err != nil || len(a) >= maxNative {
			return nil, nil, errWire
		}
		return a, nil, nil
	default:
		return nil, nil, errWire
	}
}

func (e *edgeClient) receivePeerMedia(route partyWireRoute, h Header, data []byte) error {
	if !route.peerMedia {
		return errWire
	}
	var a, b []byte
	var err error
	var source *nativeRoomProof
	if route.mode == partyWireDirectWSS && len(data) == 35 && data[0] == 'M' {
		if a, b, phase, recognized := decodeWSSTwin(data); recognized {
			if phase == 0 {
				return errWire
			}
			if err := e.receiveBoundWire(route, h, a, nil, nil, phase); err != nil {
				return err
			}
			return e.receiveBoundWire(route, h, b, nil, nil, phase)
		}
	}
	if route.mode == partyWireDirectUDP && len(data) > 0 && data[0] == peerFightTwin {
		return e.receiveFightTwin(route, h, data)
	}
	if route.mode == partyWireDirectUDP && len(data) > 0 && data[0] == peerAckTwin {
		return e.receiveAckTwin(route, h, data)
	}
	if route.mode == partyWireDirectUDP && len(data) > 0 && data[0] == peerRoomTwin {
		e.mu.RLock()
		source = route.sourceLocked(route.node)
		e.mu.RUnlock()
		if source == nil || !source.live(route, nativeClock()) || len(data) != 25 || binary.BigEndian.Uint64(data[1:]) != source.generation {
			return errWire
		}
		a, b = data[9:17:17], data[17:]
	} else if route.peerCompact {
		a, b, err = unpackPeerCompact(route.mode, data)
	} else {
		a, b, err = unpackPeerMedia(route.mode, data)
	}
	if b != nil && source == nil && route.mode == partyWireDirectUDP {
		e.mu.RLock()
		requires := route.sourceLocked(route.node) != nil || route.node != nil && route.node.ackWindow != nil
		e.mu.RUnlock()
		if requires {
			return errWire
		}
	}
	if err != nil {
		return errWire
	}
	// An unscoped twin cannot be attributed to this room. A mixed peer
	// receives no WSS batch grants; drop an unexpected old pair atomically.
	if b != nil && route.mode == partyWireDirectWSS {
		e.rejected.Add(2)
		return nil
	}
	// Validate the entire envelope before either game write. Recheck the
	// route before each delivery, including after a concurrent revocation.
	if err = e.receiveRoomWire(route, h, a, source); err != nil || b == nil {
		return err
	}
	return e.receiveRoomWire(route, h, b, source)
}

type peerMediaWrite func(body []byte, framed bool) error

// Held contains at most one look-ahead from the same FIFO. No timer, sleep
// or wait for a neighbour. A finish marker cannot cross a data write.
type peerLookahead struct {
	held       chan Packet
	pauseUntil time.Time
	memo       peerPackingMemo
}

// Writer-local deterministic encoding only. This never caches proof,
// reference descriptors or transport frames. Every retry is still sent.
type peerPackingMemo struct {
	peerPackingSample
	other peerPackingSample
}

// Keep one additional small literal per writer for interleaved retries.
// Both slots belong to a single route revision. No sent frame, receipt or
// delivery decision is cached here. Each hit still takes the regular writer.
type peerPackingSample struct {
	raw, encoded []byte
	mode         partyWireMode
	revision     uint64
	at           time.Time
}

func (m *peerPackingMemo) pack(r partyWireRoute, p Packet) ([]byte, bool) {
	if !r.peerCompact || !r.peerMedia || r.revision == 0 {
		m.other = peerPackingSample{}
	}
	if !r.peerCompact {
		if r.peerMedia {
			return packPeerSingle(r.mode, p.Data), false
		}
		return nil, false
	}
	if !r.peerMedia || r.revision == 0 || len(p.Data) < 256 || len(p.Data) >= maxNative {
		return packPeerCompact(r.mode, p.Data), false
	}
	same := m.revision == r.revision && m.mode == r.mode && !p.At.Before(m.at)
	if same && p.At.Sub(m.at) < 400*time.Millisecond && bytes.Equal(m.raw, p.Data) {
		return m.encoded, true
	}
	if same && len(p.Data) <= 2048 && cap(m.raw) <= 2048 && cap(m.encoded) <= 2048 && p.At.Sub(m.at) < 400*time.Millisecond {
		o := &m.other
		if o.revision == r.revision && o.mode == r.mode && !p.At.Before(o.at) && p.At.Sub(o.at) < 400*time.Millisecond && bytes.Equal(o.raw, p.Data) {
			return o.encoded, true
		}
		m.peerPackingSample, m.other = m.other, m.peerPackingSample
	} else {
		m.other = peerPackingSample{}
	}
	m.mode, m.revision, m.at = r.mode, r.revision, p.At
	m.raw = append(m.raw[:0], p.Data...)
	m.encoded = packPeerCompact(r.mode, p.Data)
	return m.encoded, false
}

func (q *peerLookahead) source(out <-chan Packet) <-chan Packet {
	if len(q.held) > 0 {
		return q.held
	}
	return out
}

func (e *edgeClient) writePeerMedia(r partyWireRoute, p Packet, out <-chan Packet, q *peerLookahead, write peerMediaWrite) error {
	p.b5Leave()
	p.waiting = nil
	if r.mode == partyWireDirectUDP {
		switch {
		case !e.fightPair:
			e.localMedia.countGateV(gateOff)
			if len(p.Data) != 8 {
				e.localMedia.b5(b5Fight, b5Disabled)
			}
		case p.source != nil:
			e.localMedia.countGateV(gateSource)
			if len(p.Data) != 8 {
				e.localMedia.b5(b5Fight, b5Source)
			}
		case len(out) == 0:
			e.localMedia.countGateV(gateAlone)
			if len(p.Data) != 8 {
				e.localMedia.b5(b5Fight, b5Alone)
			}
		case !fightSmall(p.Data):
			e.localMedia.countGateV(gateShape)
			if len(p.Data) != 8 {
				e.localMedia.b5(b5Fight, b5Shape)
			}
		default:
			if done, err := e.tryFightTwin(r, p, out, q, write); done {
				return err
			}
		}
	}
	// A larger local datagram can be a transition. Require an additional
	// second of quiet small traffic before resuming, even with town hints.
	if r.peerMedia && len(p.Data) != 8 {
		q.guardSmallAfter(p.At)
	}
	if len(p.Data) == 8 {
		kind := b5Eight(r, p)
		switch {
		case !r.peerMedia:
			e.localMedia.b5(kind, b5Disabled)
		case p.At.Before(q.pauseUntil):
			e.localMedia.b5(kind, b5Quiet)
		case len(out) == 0:
			e.localMedia.b5(kind, b5Alone)
		default:
			if done, err := e.tryPeerTwin(r, p, out, q, write); done {
				return err
			}
		}
	}
	packed, hit := q.memo.pack(r, p)
	return e.sendPartyWire(r, p, func(raw []byte) error {
		var err error
		if packed != nil {
			err = write(packed, true)
		} else {
			err = write(raw, false)
		}
		if err == nil && hit && e.localMedia != nil {
			e.localMedia.transport(r, true, peerTraffic{memo: true})
		}
		return err
	})
}

func (e *edgeClient) tryPeerTwin(r partyWireRoute, p Packet, out <-chan Packet, q *peerLookahead, write peerMediaWrite) (bool, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	n := e.nodes[p.H.Target]
	now := time.Now()
	if p.source != nil && p.source.dynamic {
		now = nativeClock()
	}
	ackOnly := p.source == nil && n != nil && n.ackWindow != nil
	kind := b5Eight(r, p)
	reason := -1
	switch {
	case !r.peerMedia:
		reason = b5Disabled
	case !r.matchesLocked(e, n, now):
		reason = b5Route
	case n.handoff != nil || n.cutGate != nil:
		reason = b5Switch
	case r.mode == partyWireDirectWSS && (!e.wssPhaseLive(n, n.batchPhase, now) || p.source != nil || ackOnly):
		reason = b5Permission
	case !ackOnly && !r.twinPermitted(n, p, now):
		reason = b5Permission
	case ackOnly && (p.source != nil || !n.ackWindow.live(r, now)):
		reason = b5Permission
	case p.At.Before(n.batchStart) || ackOnly && p.At.Before(n.ackWindow.start):
		reason = b5Epoch
	case p.At.After(now) || now.Sub(p.At) >= 100*time.Millisecond:
		reason = b5Age
	case p.H.Source != e.cfg.Grant.Member || !e.permitsLocked(p.H) || p.UDP:
		reason = b5Binding
	case len(p.Data) != 8:
		reason = b5Shape
	case ackOnly && !n.ackWindow.eligible(p):
		reason = b5MissingProof
	case len(q.held) != 0:
		reason = b5Held
	}
	if reason >= 0 {
		e.localMedia.b5(kind, reason)
		return false, nil
	}
	var next Packet
	select {
	case x, ok := <-out:
		if !ok {
			e.localMedia.b5(kind, b5Alone)
			return false, nil
		}
		next = x
	default:
		e.localMedia.b5(kind, b5Alone)
		return false, nil
	}
	// Combat WSS carries two scoped eight-byte messages. Do not infer
	// cumulative semantics from its length or coalesce a cross-slot pair.
	requireACK := ackOnly || r.mode == partyWireDirectWSS && n.batchPhase>>63 == 1
	switch {
	case next.source != p.source || next.UDP || next.H != p.H:
		reason = b5Binding
	case next.At.Before(p.At) || next.At.After(now) || next.At.Sub(p.At) > 2*time.Millisecond:
		reason = b5Gap
	case len(next.Data) != 8:
		reason = b5Shape
	case requireACK && (!plainAck(p.Data) || !plainAck(next.Data)):
		reason = b5Shape
	case requireACK && p.Data[1] != next.Data[1]:
		reason = b5Slot
	case requireACK && !ackNeighbours(p.Data, next.Data):
		reason = b5Sequence
	case ackOnly && !n.ackWindow.eligible(next):
		reason = b5MissingProof
	case ackOnly && !n.ackWindow.sameSlot(p, next):
		reason = b5Slot
	}
	if reason >= 0 {
		e.localMedia.b5(kind, reason)
		if q.held == nil {
			q.held = make(chan Packet, 1)
		}
		next.b5Hold()
		q.held <- next
		return false, nil
	}
	next.b5Leave()
	var body [25]byte
	frame := body[8:]
	frame[0] = peerTwin
	if r.mode == partyWireDirectWSS {
		frame = body[:]
		frame[0] = wssScopedTwin
		binary.BigEndian.PutUint64(frame[1:], n.batchPhase)
	} else if ackOnly {
		frame = body[:]
		frame[0] = peerAckTwin
		binary.BigEndian.PutUint64(frame[1:], n.ackWindow.phase)
	} else if p.source != nil {
		frame = body[:]
		frame[0] = peerRoomTwin
		binary.BigEndian.PutUint64(frame[1:], p.source.generation)
	}
	copy(body[9:17], p.Data)
	copy(body[17:], next.Data)
	if err := write(peerMediaFrame(r.mode, frame), true); err != nil {
		e.localMedia.b5(kind, b5WriteError)
		if e.localMedia != nil {
			e.localMedia.transport(r, true, peerTraffic{failedNative: 2, headAge: now.Sub(p.At)})
		}
		e.nativeDropped.Add(2)
		return true, err
	}
	if e.localMedia != nil {
		e.localMedia.transport(r, true, peerTraffic{twin: true, ackTwin: ackOnly})
		e.localMedia.b5(kind, b5Paired)
	}
	for _, packet := range []Packet{p, next} {
		part := packet.Data
		if e.cfg.ParentIPC {
			n.Progress.observe(part, true, now)
		}
		if e.localMedia != nil {
			e.localMedia.qaNative(n.mediaLink, r.mode, true, part, peerPermission(n, now), now.Sub(packet.At), e.qaRead(n, now))
		}
	}
	e.sent.Add(2)
	return true, nil
}

// Packet timestamps can be out of order. A late datagram cannot shorten
// the quiet interval already opened by a more recent local event.
func (q *peerLookahead) guardSmallAfter(at time.Time) {
	if deadline := at.Add(time.Second); deadline.After(q.pauseUntil) {
		q.pauseUntil = deadline
	}
}
