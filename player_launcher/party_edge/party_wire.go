package main

import (
	"errors"
	"time"
)

type partyWireMode uint8

const (
	partyWireWaiting partyWireMode = iota + 1
	partyWireDirectUDP
	partyWireDirectWSS
	partyWireRelayWSS
	partyWireRelayUDP
)

// The controller supplies these decisions only after receiving an authenticated
// signaling response for this exact team and binding. The endpoint accepts
// messages without blocking the native or relay read locks.
type partyWireRoute struct {
	source           *nativeRoomProof
	peerUDPReference bool
	peerReference    bool
	peerCompact      bool
	peerMedia        bool
	node             *edgeRoute
	revision         uint64
	mode             partyWireMode
	until            time.Time
	out              chan<- Packet
	pilot            *pilotFence
	orderedReliable  bool
}

func (e *edgeClient) installPartyWire(decision partyWireRoute) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := decision.node
	now := time.Now()
	if e.cfg.peerOnly && decision.mode != partyWireWaiting && decision.mode != partyWireDirectUDP && decision.mode != partyWireDirectWSS {
		return false
	}
	if n == nil || e.nodes[n.Route.Member] != n || decision.revision == 0 ||
		decision.mode < partyWireWaiting || decision.mode > partyWireRelayUDP ||
		(decision.mode != partyWireWaiting && decision.out == nil && !e.canQueueManagedRelay(decision)) ||
		!decision.until.After(now) || (decision.pilot != nil && !decision.pilot.currentLocked(e, now)) {
		return false
	}
	if decision.peerUDPReference && (!decision.peerCompact || !e.peerUDPReference || decision.mode != partyWireDirectUDP) {
		return false
	}
	if decision.peerReference && (!decision.peerCompact || !e.peerReference || decision.mode != partyWireDirectWSS) {
		return false
	}
	if decision.peerCompact && (!decision.peerMedia || !e.peerCompact) {
		return false
	}
	if decision.peerMedia && (!e.peerMedia || !e.cfg.peerOnly || (decision.mode != partyWireDirectUDP && decision.mode != partyWireDirectWSS)) {
		return false
	}
	if s := decision.source; s != nil && (!e.roomPack || !s.live(decision, now) ||
		s.outbound != (Header{Kind: 1, Source: e.cfg.Grant.Member, Target: n.Route.Member, Scope: n.Route.Scope, Epoch: n.Route.Epoch})) {
		return false
	}
	prior := n.partyWire
	if decision.revision < prior.revision ||
		(decision.revision == prior.revision && (decision.mode != prior.mode || decision.source != prior.source ||
			decision.peerUDPReference != prior.peerUDPReference || decision.peerReference != prior.peerReference || decision.peerCompact != prior.peerCompact || decision.peerMedia != prior.peerMedia || decision.out != prior.out || decision.pilot != prior.pilot || decision.orderedReliable != prior.orderedReliable || !prior.until.After(now) || decision.until.Before(prior.until))) {
		return false
	}
	if prior.revision != decision.revision {
		n.ackWindow = nil
		n.roomV2 = nil
		n.batchUntil = time.Time{}
		n.batchPhase = 0
		n.batchStart = now.Add(time.Second)
		n.cut = nil
		if cutProfile(e.shadowProfile) && e.canQueueManagedRelay(decision) {
			n.cut = &cutLane{}
		}
	}
	if e.localMedia != nil && n.mediaLink == nil && (decision.mode == partyWireDirectUDP || decision.mode == partyWireDirectWSS) {
		n.mediaLink = &peerMediaLink{}
	}
	e.qaInstall(n, decision)
	n.partyWire = decision
	return true
}

func (e *edgeClient) legacyPartyWireLocked(h Header) bool {
	peer := h.Source
	if peer == e.cfg.Grant.Member {
		peer = h.Target
	}
	n := e.nodes[peer]
	return !e.cfg.peerOnly && n != nil && n.partyWire.revision == 0 && !e.pilotWSSDown.Load()
}

func (e *edgeClient) offerPartyWireLocked(n *edgeRoute, h Header, data []byte) {
	decision := n.partyWire
	now := time.Now()
	if decision.matchesLocked(e, n, now) && decision.mode != partyWireWaiting {
		if e.canQueueManagedRelay(decision) {
			h.PairRevision = decision.revision
			if n.cut != nil {
				n.cut.record(data, true)
			}
			if !e.data.offer(Packet{H: h, Data: append([]byte(nil), data...), At: now}, true) {
				e.nativeDropped.Add(1)
			}
			return
		}
		if h := n.handoff; h != nil && decision.mode == partyWireDirectWSS && decision.revision == h.revision && decision.pilot == h.pilot {
			decision.out = h.out
		}
		queued := Packet{H: h, Data: append([]byte(nil), data...), At: now}
		e.b5Prepare(decision, &queued)
		select {
		case decision.out <- queued:
			e.b5Enqueued(decision, queued)
			if e.localMedia != nil {
				e.localMedia.transport(decision, true, peerTraffic{pending: len(decision.out), offered: 1, offeredBytes: len(data)})
			}
			return
		default:
			queued.b5Leave()
			if e.localMedia != nil {
				e.localMedia.transport(decision, true, peerTraffic{full: true, pending: cap(decision.out), offered: 1, offeredBytes: len(data)})
			}
		}
	} else if e.localMedia != nil {
		e.localMedia.transport(decision, true, peerTraffic{notReady: true, offered: 1, offeredBytes: len(data)})
	}
	// A pending or failed peer never stops a healthy teammate's writer.
	e.nativeDropped.Add(1)
}

func (p partyWireRoute) matchesLocked(e *edgeClient, n *edgeRoute, now time.Time) bool {
	return n != nil && p.node == n && p.source == n.partyWire.source && p.revision != 0 && now.Before(n.partyWire.until) &&
		p.revision == n.partyWire.revision && p.mode == n.partyWire.mode && p.out == n.partyWire.out &&
		p.peerUDPReference == n.partyWire.peerUDPReference && p.peerReference == n.partyWire.peerReference && p.peerCompact == n.partyWire.peerCompact && p.peerMedia == n.partyWire.peerMedia && p.pilot == n.partyWire.pilot && p.orderedReliable == n.partyWire.orderedReliable && (p.pilot == nil || p.pilot.currentLocked(e, now))
}

// The writer checks the route generation again at the network write fence.
// Old queues may still contain data after a switch, so a successful enqueue
// alone never authorizes transmission. write must set a short write deadline.
func (e *edgeClient) sendPartyWire(decision partyWireRoute, p Packet, write func([]byte) error) error {
	p.b5Leave()
	e.mu.RLock()
	defer e.mu.RUnlock()
	n := e.nodes[p.H.Target]
	now := time.Now()
	if p.source != nil && p.source.dynamic {
		now = nativeClock()
	}
	if p.H.Source != e.cfg.Grant.Member || now.Sub(p.At) >= 100*time.Millisecond ||
		(p.source != nil && (p.source != decision.sourceLocked(n) || !p.source.live(decision, now) || n == nil || p.source.outbound != p.H || n.batchPhase != p.source.generation || (p.source.dynamic && !now.Before(n.batchUntil)))) ||
		!e.permitsLocked(p.H) || !decision.matchesLocked(e, n, now) || decision.mode == partyWireWaiting {
		if e.localMedia != nil {
			age := now.Sub(p.At)
			expired := age >= 100*time.Millisecond
			e.localMedia.transport(decision, true, peerTraffic{headAge: age, expired: expired, refused: !expired})
		}
		e.nativeDropped.Add(1)
		return nil
	}
	if err := write(p.Data); err != nil {
		if e.localMedia != nil {
			e.localMedia.transport(decision, true, peerTraffic{headAge: now.Sub(p.At), failedNative: 1})
		}
		e.nativeDropped.Add(1)
		return err
	}
	if e.cfg.ParentIPC {
		n.Progress.observe(p.Data, true, now)
	}
	e.sent.Add(1)
	if e.localMedia != nil {
		e.localMedia.qaNative(n.mediaLink, decision.mode, true, p.Data, peerPermission(n, now), now.Sub(p.At), e.qaRead(n, now))
	}
	return nil
}

// A managed receive has already passed the pair-specific frame authenticator.
// It rechecks the live carrier immediately before writing to the game socket.
func (e *edgeClient) receivePartyWire(decision partyWireRoute, h Header, data []byte) error {
	return e.receiveRoomWire(decision, h, data, nil)
}

func (e *edgeClient) receiveRoomWire(decision partyWireRoute, h Header, data []byte, source *nativeRoomProof) error {
	return e.receiveScopedWire(decision, h, data, source, nil)
}
func (e *edgeClient) receiveScopedWire(decision partyWireRoute, h Header, data []byte, source *nativeRoomProof, window *ackBatchWindow) error {
	return e.receiveBoundWire(decision, h, data, source, window, 0)
}

// Check each half under the same lock as its actual native socket write.
func (e *edgeClient) receiveBoundWire(decision partyWireRoute, h Header, data []byte, source *nativeRoomProof, window *ackBatchWindow, wssPhase uint64) error {
	e.mu.RLock()
	n := e.nodes[h.Source]
	if (wssPhase != 0 && (decision.mode != partyWireDirectWSS || !decision.peerMedia || !e.wssPhaseLive(n, wssPhase, time.Now()))) ||
		(window != nil && (n == nil || n.ackWindow != window || !window.live(decision, time.Now()))) || h.Target != e.cfg.Grant.Member || len(data) < 1 || len(data) > maxNative || (source != nil && (source != decision.sourceLocked(n) || !source.live(decision, nativeClock()) || n == nil || n.batchPhase != source.generation || !time.Now().Before(n.batchUntil))) ||
		!e.permitsLocked(h) || !decision.matchesLocked(e, n, time.Now()) || decision.mode == partyWireWaiting {
		if e.localMedia != nil {
			e.localMedia.transport(decision, false, peerTraffic{receiptDenied: true})
		}
		e.mu.RUnlock()
		e.rejected.Add(1)
		return nil
	}
	audit := e.ackDiagnostic.Load()
	link := n.mediaLink
	var phase uint8
	var qa qaState
	if e.localMedia != nil {
		now := time.Now()
		phase = peerPermission(n, now)
		qa = e.qaRead(n, now)
	}
	local := data
	var receipt func(nativeACKReceipt)
	if s := decision.source; !e.cfg.ParentIPC && s != nil && s.local != nil && s.live(decision, time.Now()) && audit != nil && audit.matchesLocked(e, n) {
		local, receipt = s.local.prepareLocalReceipt(e.native.Port, data)
	}
	observedAt, err := e.deliverNativeLocked(n, local, e.cfg.ParentIPC, audit)
	if e.localMedia != nil {
		v := peerTraffic{deliveryAttempt: true, receiptFailed: err != nil}
		if err == nil {
			v.delivered = len(local)
		}
		e.localMedia.transport(decision, false, v)
	}
	if err == nil && n.ackWindow != nil && n.ackWindow.live(decision, time.Now()) {
		n.ackWindow.delivered(data, time.Now())
	}
	e.mu.RUnlock()
	if err != nil {
		return errors.New("native delivery failed")
	}
	if !observedAt.IsZero() {
		token := audit.observe(observedAt, false, data)
		if token.audit != nil {
			e.eventsV2.post(decision, token, data, observedAt)
		}
		if receipt != nil && token.audit != nil {
			receipt(token)
		}
	}
	e.received.Add(1)
	if e.localMedia != nil {
		e.localMedia.qaNative(link, decision.mode, false, data, phase, 0, qa)
	}
	return nil
}
