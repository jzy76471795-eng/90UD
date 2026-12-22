package main

import (
	partypayload "90us.local/direct-party-payload"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"sync"
	"time"
)

// Keep a length-delimited cumulative receipt for each direction. No new
// header on native datagrams. Missing or reordered datagrams veto promotion.
type cutStream struct {
	h     hash.Hash
	count uint64
}

func (s *cutStream) add(p []byte) {
	if s.h == nil {
		s.h = sha256.New()
	}
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], uint32(len(p)))
	s.h.Write(head[:])
	s.h.Write(p)
	s.count++
}
func (s *cutStream) sum() (out [32]byte) {
	if s.h == nil {
		return sha256.Sum256(nil)
	}
	s.h.Sum(out[:0])
	return
}

type cutLane struct {
	mu              sync.Mutex
	sent, delivered cutStream
}

func (c *cutLane) record(p []byte, send bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if send {
		c.sent.add(p)
	} else {
		c.delivered.add(p)
	}
}
func (c *cutLane) report() cutProof {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cutProof{c.sent.count, c.delivered.count, c.sent.sum(), c.delivered.sum()}
}

// Do not hold the roster lock across the round trip. Each peer already has
// its own native reader. Stop that one reader at the packet boundary and
// leave the incoming relay writer running until its receipts match.
func (e *edgeClient) startCut(r *preparedShadowReceiver) *cutLane {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := r.fence.node
	if n.cutGate != nil || n.cutOwner != 0 || n.cut == nil || n.shadowReceiver != r ||
		!r.confirmed.Load() || !r.matchesLocked(e, time.Now()) || time.Until(r.until) < 180*time.Millisecond {
		return nil
	}
	n.cutOwner = r.candidate.Revision
	n.cutGate = make(chan struct{})
	return n.cut
}

func (e *edgeClient) releaseCut(r *preparedShadowReceiver, finished bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := r.fence.node
	if n.cutOwner != r.candidate.Revision {
		return
	}
	if n.cutGate != nil {
		close(n.cutGate)
		n.cutGate = nil
	}
	if finished {
		n.cutOwner = 0
	}
}

func (e *edgeClient) ownsCut(n *edgeRoute, revision uint64) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return n.cutOwner == revision && revision != 0
}

func (e *edgeClient) exchangeCut(ctx context.Context, r *preparedShadowReceiver, action string, report *cutProof) string {
	if !e.shadowReceiverCurrent(r) {
		return ""
	}
	f, p := r.fence, r.candidate
	q := shadowRequest{Peer: p.Peer, Scope: p.Scope, Epoch: p.Epoch, View: f.view, Context: f.context, RelayRevision: r.relay.revision,
		Revision: p.Revision, Attempt: p.Attempt, Action: action, Cut: report}
	var reply shadowReply
	if e.rpc(ctx, "POST", shadowPath, q, &reply) != nil {
		return ""
	}
	a := reply.Active
	if a.Scope != p.Scope || a.Epoch != p.Epoch || a.Peer != p.Peer || a.Revision != r.relay.revision || a.ValidForMS <= 0 || !e.shadowReceiverCurrent(r) {
		return ""
	}
	return reply.Phase
}

// Never infer a commit from a timeout. On an uncertain response, the signed
// route poll is authoritative. Sending an abort before polling serializes
// with an opposite-side commit under the server's pair lock.
func (e *edgeClient) settleCut(parent context.Context, r *preparedShadowReceiver, lane *cutLane, material pilotReply) (pilotReply, bool) {
	ctx, cancel := context.WithDeadline(parent, minTime(r.until, time.Now().Add(85*time.Millisecond)))
	defer cancel()
	for i := 0; i < 6 && ctx.Err() == nil; i++ {
		proof := lane.report()
		phase := e.exchangeCut(ctx, r, "cut", &proof)
		if phase != "draining" {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(7 * time.Millisecond):
		}
	}
	resolve, stop := context.WithDeadline(parent, minTime(r.until, time.Now().Add(220*time.Millisecond)))
	defer stop()
	for resolve.Err() == nil && e.shadowReceiverCurrent(r) {
		active, err := e.pilotCall(resolve, r.fence, pilotRequest{Action: "probe"})
		if err == nil {
			if active.Revision == r.candidate.Revision && active.PairWire == pilotManagedWireProfile {
				if r.udp != nil && active.Mode == "direct" && samePilotSecrets(material, active) {
					return active, true
				}
				if r.wss != nil && active.Mode == "direct_wss" && samePilotWSSAttempt(material, active) {
					return active, true
				}
				return pilotReply{}, false
			}
			if active.Revision != r.relay.revision {
				return pilotReply{}, false
			}
			if e.exchangeCut(resolve, r, "abort", nil) == "relay" {
				return pilotReply{}, false
			}
		}
		select {
		case <-resolve.Done():
		case <-time.After(10 * time.Millisecond):
		}
	}
	return pilotReply{}, false
}

func (e *edgeClient) cutAndServe(ctx context.Context, r *preparedShadowReceiver, material pilotReply, game *partypayload.Pair, consent *partyUDPConsent) {
	lane := e.startCut(r)
	if lane == nil {
		return
	}
	defer e.releaseCut(r, true)
	active, ok := e.settleCut(ctx, r, lane, material)
	if !ok {
		return
	}
	f := r.fence
	q := make(chan Packet, 32)
	mode := partyWireDirectUDP
	if r.wss != nil {
		mode = partyWireDirectWSS
	}
	route := partyWireRoute{node: f.node, revision: active.Revision, mode: mode, until: active.until, out: q, pilot: &f}
	if !e.installPartyWire(route) {
		return
	}
	defer e.expirePilotRoute(&f)
	carrier, cancel := context.WithCancel(ctx)
	defer cancel()
	renewed := make(chan struct{})
	go func() {
		defer close(renewed)
		defer cancel()
		if mode == partyWireDirectUDP {
			_ = e.refreshPilotUDP(carrier, f, route, active, consent)
		} else {
			_ = e.refreshPilotWSS(carrier, f, route, active, r.wss)
		}
	}()
	e.releaseCut(r, false)
	if mode == partyWireDirectUDP {
		_ = e.runPartyUDPControlled(carrier, r.udpSocket, route, q, game, pilotMTU, consent)
	} else {
		_ = e.runPartyWSS(carrier, r.wss, route, q)
	}
	cancel()
	<-renewed
}
