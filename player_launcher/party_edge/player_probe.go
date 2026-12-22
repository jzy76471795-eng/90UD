package main

import (
	"flag"
	"time"
)

var steadyProofOpt = flag.Bool("steady-large-proof", false, "adapt stable peer WSS proof after two timely replies")

// Poll owns this state. Only the all-direct case may postpone the 8KiB
// server verification. A grant, a candidate and a live path are distinct.
type playerProbeClock struct {
	seenProof    time.Time
	fastCount    int
	lastPoll     time.Time
	lead         time.Duration
	phased       bool
	version      uint64
	scope, epoch uint64
	last         time.Time
	retry        bool
}

func (e *edgeClient) settledProof(view remoteView, now time.Time) (warmEcho, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.cfg.peerOnly || !e.peerRecovery || !view.Active || !view.wssBudget || view.Version == 0 || view.Version != e.remote.Version ||
		e.remote.Transport != view.Transport || e.pathFailed || e.pilotWSSDown.Load() || !now.Before(e.deadline) ||
		len(view.Peers) == 0 || len(e.nodes) != len(view.Peers) || view.Transport.Scope == 0 || view.Transport.Epoch == 0 || view.Transport.Failed || view.Transport.Mode != "wss" {
		return warmEcho{}, false
	}
	for _, n := range e.nodes {
		if n == nil {
			return warmEcho{}, false
		}
		r := n.partyWire
		if r.pilot == nil || n.handoff != nil || n.cutGate != nil || (r.mode != partyWireDirectUDP && r.mode != partyWireDirectWSS) || !r.matchesLocked(e, n, now) {
			return warmEcho{}, false
		}
	}
	for _, echo := range e.warmEchoes[:2] {
		if echo.sent.IsZero() || echo.received.Before(echo.sent) || echo.received.After(now) || echo.received.Sub(echo.sent) >= edgePollTick/2 || now.Sub(echo.received) >= activeProbeAge-edgePollTick {
			return warmEcho{}, false
		}
	}
	return e.warmEchoes[2], true
}
func (c *playerProbeClock) plan(v remoteView, last, now time.Time, echo warmEcho, eligible bool) (bool, bool) {
	if !eligible {
		force := c.retry && !last.IsZero() && echo.sent.Before(last)
		*c = playerProbeClock{lead: c.lead}
		return false, force
	}
	if c.version != v.Version || c.scope != v.Transport.Scope || c.epoch != v.Transport.Epoch {
		*c = playerProbeClock{version: v.Version, scope: v.Transport.Scope, epoch: v.Transport.Epoch, lead: c.lead}
		return false, true
	}
	elapsed := now.Sub(last)
	if !c.lastPoll.IsZero() && (now.Before(c.lastPoll) || now.Sub(c.lastPoll) > edgePollTick+edgeSchedulingMargin) {
		c.fastCount = 0
	}
	c.lastPoll = now
	ack := !last.IsZero() && !echo.sent.Before(last) && !echo.received.Before(echo.sent) && !echo.received.After(now)
	if ack {
		c.retry = false
		if !last.Equal(c.seenProof) {
			c.seenProof = last
			if echo.received.Sub(echo.sent) <= 50*time.Millisecond && echo.sent.Sub(last) <= 50*time.Millisecond {
				c.fastCount = min(2, c.fastCount+1)
			} else {
				c.fastCount = 0
			}
		}
	}
	if c.retry && c.last == last && !ack && elapsed >= edgePollTick-edgeSchedulingMargin {
		c.fastCount = 0
		c.retry = false
		return false, true
	}
	if !ack && elapsed >= time.Second && !last.IsZero() {
		c.fastCount = 0
		return false, true
	}
	if !ack || elapsed < 0 || echo.received.Sub(echo.sent) >= edgePollTick/2 {
		return false, false
	}
	// With a 6s authority limit, reserve five poll ticks for jitter and retry.
	due := udpBudgetLargeAge - 5*edgePollTick - edgeSchedulingMargin
	if !c.phased {
		due -= c.lead
	} else if *steadyProofOpt && c.fastCount >= 2 {
		// Preserve four polling ticks for a retry and renewed reporting.
		due += edgePollTick
	}
	if elapsed >= due {
		c.phased = true
		c.retry = true
		c.last = now
		return true, true
	}
	return true, false
}

func proofLead(view remoteView) time.Duration {
	if len(view.Peers) < 1 || len(view.Peers) > 3 || view.Member == 0 {
		return 0
	}
	var rank int
	for _, p := range view.Peers {
		if p.Member < view.Member {
			rank++
		}
	}
	return time.Duration(rank*3/len(view.Peers)) * edgePollTick
}
