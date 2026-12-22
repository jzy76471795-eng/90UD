package main

import (
	"context"
	"errors"
	"time"
)

const (
	pilotManagedWireHeader  = "X-Relay-Pair-Wire"
	pilotManagedWireProfile = "rlv2-pair-v1"
	pilotIndependentHeader  = "X-Relay-Control-Lifetime"
	pilotIndependentProfile = "lease-v1"
	pilotIndependentPath    = "/v1/edge/control/keep"
	pilotIndependentWindow  = 2 * time.Second
	pilotFallbackTick       = 200 * time.Millisecond
	reportKeepHeader        = "X-Relay-Report-Keep"
	reportKeepProfile       = "lease-2s-v1"
)

type pilotKeepReply struct {
	ValidForMS int64 `json:"valid_for_ms"`
}

func (e *edgeClient) pilotLeaseAlive(now time.Time) bool {
	e.pilotLeaseMu.Lock()
	defer e.pilotLeaseMu.Unlock()
	return now.Before(e.pilotLeaseUntil)
}

func (e *edgeClient) noteWSSClose() bool {
	if !e.pilotIndependent || !e.managedRelayWire || !e.pilotLeaseAlive(time.Now()) {
		return false
	}
	// A TCP/WebSocket close happens before asking the authority for UDP.
	// A state timeout or guessed path change never sets this flag.
	_ = e.conn.Close()
	e.pilotWSSDown.Store(true)
	return true
}

func (e *edgeClient) runPilotControlLease(ctx context.Context) error {
	if !e.pilotIndependent || !e.managedRelayWire {
		return nil
	}
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		start := time.Now()
		if e.pilotWSSDown.Load() && !e.pilotLeaseAlive(start) {
			return errors.New("independent pilot authorization elapsed")
		}
		var fence pilotFence
		for _, available := range e.pilotSnapshots() {
			fence = available
			break
		}
		if fence.node != nil && !e.reportCoversKeep(start) {
			call, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
			var reply pilotKeepReply
			err := e.rpc(call, "POST", pilotIndependentPath, nil, &reply)
			cancel()
			now := time.Now()
			e.mu.RLock()
			current := fence.currentLocked(e, now)
			e.mu.RUnlock()
			if err == nil && current && reply.ValidForMS > 0 &&
				reply.ValidForMS <= pilotIndependentWindow.Milliseconds() {
				until := start.Add(time.Duration(reply.ValidForMS) * time.Millisecond)
				e.pilotLeaseMu.Lock()
				// A delayed HTTP success cannot resurrect a lease after WSS closure.
				if until.After(now) && (!e.pilotWSSDown.Load() || now.Before(e.pilotLeaseUntil)) {
					e.pilotLeaseUntil = until
				}
				e.pilotLeaseMu.Unlock()
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return ctx.Err()
}

func (e *edgeClient) runPilotRelayFallback(ctx context.Context, f *pilotFence, last pilotReply) {
	if !e.managedRelayWire || last.Revision == 0 {
		return
	}
	e.expirePilotRoute(f)
	defer e.expirePilotRoute(f)
	var shadowStarted bool

	ticker := time.NewTicker(f.cadence(pilotFallbackTick))
	defer ticker.Stop()
	for ctx.Err() == nil {
		current, err := e.pilotCall(ctx, *f, pilotRequest{Action: "probe"})
		if errors.Is(err, errPilotPrior) {
			return
		}
		if err == nil {
			if current.Revision < last.Revision {
				return
			}
			last = current
			if !shadowStarted && e.shadowProfile != "" && current.RetryAllowed && current.PairWire == pilotManagedWireProfile && (current.Mode == "relay" || current.Mode == "relay_udp") {
				shadowStarted = true
				shadow, stop := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() { defer close(done); e.runRelayRecoveryShadow(shadow, *f) }()
				defer func() { stop(); <-done }()
			}
			switch current.Mode {
			case "legacy":
				return // This experiment never opens an unversioned downgrade.
			case "probing", "installing", "direct", "probing_wss", "installing_wss", "direct_wss":
				if !e.ownsCut(f.node, current.Revision) {
					_, _ = e.pilotCall(ctx, *f, pilotRequest{Action: "fallback", Revision: current.Revision})
				}
			case "relay":
				if e.pilotWSSDown.Load() {
					if e.pilotLeaseAlive(time.Now()) {
						_, _ = e.pilotCall(ctx, *f, pilotRequest{Action: "wss_unavailable", Revision: current.Revision})
					}
				} else if current.PairWire == pilotManagedWireProfile {
					e.installPartyWire(partyWireRoute{node: f.node, pilot: f, revision: current.Revision,
						mode: partyWireRelayWSS, until: current.until,
						orderedReliable: e.wssRepetition != nil && current.OrderedReliable})
				}
			case "relay_udp":
				e.mu.RLock()
				scoped := e.managedUDPDestinationLocked(f.node.Route.Member, current.Revision, time.Now())
				e.mu.RUnlock()
				if current.PairWire == pilotManagedWireProfile && e.pilotLeaseAlive(time.Now()) &&
					(scoped != nil || e.udpDestination(false) != nil) {
					e.installPartyWire(partyWireRoute{node: f.node, pilot: f, revision: current.Revision,
						mode: partyWireRelayUDP, until: current.until})
				}
			default:
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
