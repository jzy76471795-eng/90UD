package main

import (
	partywss "90us.local/direct-party-wss"
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// Keep one worker per authorized binding. A failed pair never restarts its siblings.
func (e *edgeClient) runDirectPilot(ctx context.Context, f pilotFence) {
	if !e.peerRecovery || !e.directPilot {
		e.runDirectOnce(ctx, f)
		return
	}
	e.runDirectOnce(ctx, f)
	f.recovering = true
	recoverPair(ctx, e.cfg.peerOnly,
		func(q pilotRequest) (pilotReply, error) { return e.pilotCall(ctx, f, q) },
		func(attempt context.Context, state pilotReply) {
			if e.currentRecoveryOffer(attempt, f, state, time.Now()) {
				e.runDirectOffer(attempt, f, state)
			} else if attempt.Err() == nil {
				e.runDirectOnce(attempt, f)
			}
		}, func(exhausted bool) {
			if exhausted {
				e.peerNotice(ctx, f, "retry_exhausted")
			} else {
				e.peerNotice(ctx, f, "unavailable_final")
			}
		})
}

// A budget belongs to one worker and one outage. Only installation of a
// committed route refreshes it. Receiving another probe offer is not recovery.
const recoveryPollLimit = 64

type recoveryInstallKey struct{}

func recoveryInstalled(ctx context.Context) {
	if flag, ok := ctx.Value(recoveryInstallKey{}).(*atomic.Bool); ok {
		flag.Store(true)
	}
}

func recoverPair(ctx context.Context, bounded bool,
	call func(pilotRequest) (pilotReply, error),
	run func(context.Context, pilotReply), unavailable func(bool)) {
	for polls, cadence := 0, 0; ctx.Err() == nil; {
		if bounded && polls >= recoveryPollLimit {
			unavailable(true)
			return
		}
		wait := time.Duration(min(cadence+1, 5)) * 250 * time.Millisecond
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if ctx.Err() != nil {
			return
		}
		polls++
		cadence++
		state, err := call(pilotRequest{Action: "probe"})
		if ctx.Err() != nil || errors.Is(err, errPilotPrior) || state.Mode == "incompatible" {
			return
		}
		if state.Mode == "unavailable" && state.RetryAllowed && (err == nil || errors.Is(err, errPeerTerminal)) {
			state, err = call(pilotRequest{Action: "retry", Revision: state.Revision})
			if ctx.Err() != nil || errors.Is(err, errPilotPrior) || state.Mode == "incompatible" {
				return
			}
		}
		if err == nil && (state.Mode == "probing" || state.Mode == "probing_wss") {
			// Use the fresh offer once. The ordinary authorization, proof and
			// install checks remain mandatory on both peers.
			var installed atomic.Bool
			attempt := context.WithValue(ctx, recoveryInstallKey{}, &installed)
			started := time.Now()
			run(attempt, state)
			// A long unsuccessful trial already consumed a full poll interval.
			// Resume at the first interval, without restoring the outage budget.
			if time.Since(started) >= 1250*time.Millisecond {
				cadence = 0
			}
			if !bounded || installed.Load() {
				polls, cadence = 0, 0
				continue
			}
		}
		if polls == 11 && ctx.Err() == nil {
			unavailable(false)
		}
	}
}

func (e *edgeClient) currentRecoveryOffer(ctx context.Context, f pilotFence, r pilotReply, now time.Time) bool {
	if !e.cfg.peerOnly || !e.peerRecovery || !e.directPilot || !f.recovering || f.node == nil ||
		ctx.Err() != nil || r.Revision == 0 || r.Attempt == "" || r.MaterialsUnchanged ||
		r.until.Sub(now) < 400*time.Millisecond || r.Peer != f.node.Route.Member || r.Scope != f.node.Route.Scope ||
		r.Epoch != f.node.Route.Epoch || (r.Mode != "probing" && (r.Mode != "probing_wss" || !e.directWSSLab || r.Revision != r.WSSBindingRevision)) {
		return false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return f.currentLocked(e, now)
}

type upgradeKey struct{}
type udpTrialKey struct{}
type upgradeJob struct {
	marker    chan string
	sent      chan struct{}
	carrier   *partywss.Conn
	attempt   string
	revision  uint64
	stop      context.CancelFunc
	ready     chan uint64
	committed chan struct{}
	phase     uint64
	measure   bool
	result    chan pilotReply
}

func newUpgrade(rev uint64, stop context.CancelFunc, carrier *partywss.Conn) *upgradeJob {
	return &upgradeJob{revision: rev, stop: stop, ready: make(chan uint64, 1), committed: make(chan struct{}), result: make(chan pilotReply, 1), marker: make(chan string, 2), sent: make(chan struct{}), carrier: carrier}
}

type pendingUDP struct {
	revision uint64
	pilot    *pilotFence
	out      chan<- Packet
}

// Both players must already have received the new committed revision. Keep WSS
// carrying game traffic during skew between the two control responses. Then put
// the final marker after all queued WSS writes and hold new packets for UDP.
// The standard 100ms packet lifetime and binding check still apply to every send.
func (j *upgradeJob) drain(ctx context.Context, e *edgeClient, f pilotFence, next partyWireRoute, attempt string) {
	if !j.current(e, f) || j.carrier.SendHandoff("R"+attempt) != nil {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-j.carrier.Done():
		return
	case <-time.After(min(time.Until(next.until), 900*time.Millisecond)):
		return
	case marker := <-j.marker:
		if marker != "R"+attempt {
			return
		}
	}
	e.mu.Lock()
	prior := f.node.partyWire
	if prior.mode != partyWireDirectWSS || prior.revision != j.revision || !prior.matchesLocked(e, f.node, time.Now()) || f.node.handoff != nil {
		e.mu.Unlock()
		return
	}
	j.attempt = attempt
	select {
	case prior.out <- Packet{}:
		f.node.handoff = &pendingUDP{prior.revision, prior.pilot, next.out}
	default:
		e.mu.Unlock()
		return
	}
	e.mu.Unlock()
	timer := time.NewTimer(80 * time.Millisecond)
	defer timer.Stop()
	sent, received := j.sent, j.marker
	for sent != nil || received != nil {
		select {
		case <-ctx.Done():
			return
		case <-j.carrier.Done():
			return
		case <-timer.C:
			return
		case <-sent:
			sent = nil
		case marker := <-received:
			if marker != "F"+attempt {
				return
			}
			received = nil
		}
	}
}
func (j *upgradeJob) current(e *edgeClient, f pilotFence) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	prior := f.node.partyWire
	return f.currentLocked(e, time.Now()) && prior.mode == partyWireDirectWSS && prior.revision == j.revision && time.Now().Before(prior.until)
}

// The original binding owns the trial, so closing WSS cannot cancel a new UDP route.
// No data enters a trial socket before both peers have proved and installed the route.
func (j *upgradeJob) run(e *edgeClient, parent, connected context.Context, f pilotFence) {
	var result pilotReply
	defer func() { j.result <- result }()
	for connected.Err() == nil {
		select {
		case <-connected.Done():
			return
		case j.phase = <-j.ready:
		}
		if !j.current(e, f) {
			return
		}
		start, err := e.pilotCall(j.trialContext(connected), f, pilotRequest{Action: "probe"})
		if err == nil && start.Mode == "probing" {
			last := e.runPilotUDPTrial(parent, f, start, j)
			select {
			case <-j.committed:
				result = last
				return
			default:
			}
		}
		select {
		case <-connected.Done():
			return
		case <-time.After(time.Second):
		}
		select {
		case <-j.ready:
		default:
		}
	}
}
