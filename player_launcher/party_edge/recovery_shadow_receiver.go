package main

import (
	partypayload "90us.local/direct-party-payload"
	partywss "90us.local/direct-party-wss"
	"bytes"
	"context"
	"encoding/hex"
	"net"
	"sync/atomic"
	"time"
)

// Isolated probes use a one-time peer key and the normal negotiated carrier.
// No native writer is attached to the candidate during readiness proof.
type preparedShadowReceiver struct {
	fence     pilotFence
	relay     partyWireRoute
	candidate pilotReply
	until     time.Time
	udp       *partypayload.Pair
	udpSocket net.Conn
	wss       *partywss.Conn
	confirmed atomic.Bool
}

func (r *preparedShadowReceiver) matchesLocked(e *edgeClient, now time.Time) bool {
	node := r.fence.node
	if !r.fence.currentLocked(e, now) || !r.until.After(now) ||
		node.partyWire.revision != r.relay.revision || node.partyWire.mode != r.relay.mode ||
		!node.partyWire.matchesLocked(e, node, now) {
		return false
	}
	if r.candidate.Scope != node.Route.Scope || r.candidate.Epoch != node.Route.Epoch || r.candidate.Peer != node.Route.Member || r.candidate.Revision <= r.relay.revision {
		return false
	}
	switch r.candidate.Mode {
	case "probing":
		return r.udpSocket != nil && r.udp != nil
	case "probing_wss":
		return r.wss != nil && r.wss.Err() == nil
	default:
		return false
	}
}

func (e *edgeClient) installShadowReceiver(r *preparedShadowReceiver) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	node := r.fence.node
	if !r.matchesLocked(e, now) || (node.shadowReceiver != nil && node.shadowReceiver.matchesLocked(e, now)) {
		return false
	}
	node.shadowReceiver = r
	return true
}

func (e *edgeClient) clearShadowReceiver(r *preparedShadowReceiver) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r.fence.node.shadowReceiver == r {
		r.fence.node.shadowReceiver = nil
	}
}

func (e *edgeClient) shadowReceiverCurrent(r *preparedShadowReceiver) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return r.fence.node.shadowReceiver == r && r.matchesLocked(e, time.Now())
}

func (e *edgeClient) reportShadowReceiveReady(ctx context.Context, r *preparedShadowReceiver, receipt []byte) {
	if !e.shadowReceiverCurrent(r) {
		return
	}
	proof := hex.EncodeToString(receipt)
	if _, err := e.shadowReport(ctx, r.fence, r.relay, r.candidate, "receive_ready", proof); err != nil {
		return
	}
	r.confirmed.Store(true)
	if cutProfile(e.shadowProfile) {
		return
	}
	// After authorization both receivers remain installed within the exact,
	// short ready window. There is intentionally no native injection here.
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !e.shadowReceiverCurrent(r) {
				return
			}
		}
	}
}

func (e *edgeClient) runShadowUDPReceiveReady(ctx context.Context, r *preparedShadowReceiver, own string) {
	var token [16]byte
	if !pilotMaterial(own, token[:]) {
		return
	}
	observed := make(chan [16]byte, 1)
	done := make(chan struct{})
	reader, cancel := context.WithCancel(ctx)
	defer func() { cancel(); <-done }()
	go func() {
		defer close(done)
		conn := r.udpSocket
		defer conn.SetReadDeadline(time.Time{})
		defer conn.SetWriteDeadline(time.Time{})
		var wire [pilotMTU + 1]byte
		sentProof := false
		ticker := time.NewTicker(75 * time.Millisecond)
		defer ticker.Stop()
		for reader.Err() == nil && e.shadowReceiverCurrent(r) {
			select {
			case <-reader.Done():
				return
			case <-ticker.C:
			}
			// Retransmit only this bounded readiness exchange, not a game
			// datagram. Each envelope uses a fresh AEAD frame sequence.
			limit := minTime(time.Now().Add(75*time.Millisecond), r.until)
			if sentProof && cutProfile(e.shadowProfile) {
				limit = minTime(limit, time.Now().Add(5*time.Millisecond))
			}
			if !r.confirmed.Load() {
				frames, err := r.udp.Encode(token[:])
				if err != nil || len(frames) != 1 || conn.SetWriteDeadline(limit) != nil {
					return
				}
				if n, err := conn.Write(frames[0]); err != nil || n != len(frames[0]) {
					return
				}
			}
			if conn.SetReadDeadline(limit) != nil {
				return
			}
			n, err := conn.Read(wire[:])
			if err != nil {
				if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
					continue
				}
				return
			}
			p, err := r.udp.Decode(wire[:n], time.Now())
			if err != nil || p == nil || len(p) != 16 ||
				bytes.Equal(p, token[:]) || sentProof || !e.shadowReceiverCurrent(r) {
				continue
			}
			observed <- [16]byte(p)
			sentProof = true
		}
	}()
	select {
	case <-ctx.Done():
	case <-done:
	case peer := <-observed:
		e.reportShadowReceiveReady(shadowCarrierContext(ctx, done), r, peer[:])
	}
}

func (e *edgeClient) runShadowWSSReceiveReady(ctx context.Context, r *preparedShadowReceiver, own string) {
	var token [16]byte
	if !pilotMaterial(own, token[:]) || !e.shadowReceiverCurrent(r) {
		return
	}
	if err := r.wss.Send(token[:]); err != nil {
		return
	}
	p, err := r.wss.Receive(ctx)
	if err != nil || len(p) != 16 ||
		bytes.Equal(p, token[:]) || !e.shadowReceiverCurrent(r) {
		return
	}
	e.reportShadowReceiveReady(shadowCarrierContext(ctx, r.wss.Done()), r, p)
}

func shadowCarrierContext(ctx context.Context, done <-chan struct{}) context.Context {
	scoped, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		select {
		case <-ctx.Done():
		case <-done:
		}
	}()
	return scoped
}
