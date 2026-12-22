package main

import "time"

const (
	legacyOnlyHeader           = "X-Relay-Fixed-WSS"
	legacyOnlyPolicy           = "legacy-peers-v1"
	warmProbeHeader            = "X-Relay-Warm-Probe"
	warmProbePolicy            = "fast-echo-v1"
	managedStandbyProbeHeader  = "X-Relay-Managed-Standby-Probe"
	managedStandbyProbeProfile = "adaptive-large-v1"
)

func (e *edgeClient) fixedLegacyWSS(view remoteView) bool {
	if !view.legacyOnly || e.pilotWSSDown.Load() || len(view.Peers) == 0 {
		return false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.remote.Version != view.Version || e.remote.Transport != view.Transport || !e.remote.legacyOnly ||
		len(e.nodes) != len(view.Peers) || !time.Now().Before(e.deadline) {
		return false
	}
	for _, peer := range view.Peers {
		n := e.nodes[peer.Member]
		if n == nil || n.partyWire.revision != 0 {
			return false
		}
	}
	return true
}

// The authenticated full-size echo still controls authorization. In a fast,
// otherwise healthy standby period, send later and reuse the skipped slot
// for recovery when the delayed full probe goes missing.
type standbyLargeProof struct {
	warmDeferred, warmRetry bool
	acknowledgedAt          time.Time
	roundTrip               time.Duration
	postponed               bool
	retry                   bool
}

// Only unscoped, already-proved, low-RTT prewarm can postpone a large echo
// by one tick. Never extend a proof lifetime. A missed echo gets one early
// retry. Leaving warm mode immediately releases any deferred challenge.
func (p *standbyLargeProof) warmDue(now, last time.Time, normal, fast bool) bool {
	elapsed := now.Sub(last)
	acked := !last.IsZero() && !p.acknowledgedAt.Before(last)
	if p.warmRetry && !acked && elapsed >= edgePollTick-edgeSchedulingMargin {
		p.warmRetry, p.warmDeferred = false, false
		return true
	}
	if !fast || !acked || p.roundTrip >= edgePollTick/2 {
		due := normal || p.warmDeferred
		p.warmDeferred, p.warmRetry = false, false
		return due
	}
	if elapsed < time.Second-edgeSchedulingMargin {
		p.warmDeferred = p.warmDeferred || normal
		return false
	}
	p.warmDeferred, p.warmRetry = false, true
	return true
}

func (p *standbyLargeProof) observe(sent, received time.Time) {
	if sent.After(p.acknowledgedAt) && !received.Before(sent) {
		p.acknowledgedAt = sent
		p.roundTrip = received.Sub(sent)
	}
}

func (p *standbyLargeProof) due(now, last time.Time, normal, standby bool) bool {
	if last.IsZero() {
		p.postponed, p.retry = false, false
		return normal
	}
	elapsed := now.Sub(last)
	if p.acknowledgedAt.Before(last) {
		if p.retry && elapsed >= edgePollTick-edgeSchedulingMargin {
			p.retry = false
			return true
		}
		return normal
	}
	if !standby || p.roundTrip >= edgePollTick/2 {
		due := normal || p.postponed
		p.postponed, p.retry = false, false
		return due
	}
	if elapsed < 3*edgePollTick-edgeSchedulingMargin {
		p.postponed = p.postponed || normal
		return false
	}
	p.postponed, p.retry = false, true
	return true
}

func (e *edgeClient) hasEstablishedManagedUDPStandby(view remoteView) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	now := time.Now()
	if !e.managedStandbyLarge || !e.managedRelayWire || e.pilotWSSDown.Load() ||
		!view.Active || !view.guardedUDPRenew || view.Transport.Mode != "wss" || view.Transport.Failed ||
		e.remote.Version != view.Version || e.remote.Transport != view.Transport ||
		e.published != view.Version || e.native.Installed != view.Version || !now.Before(e.deadline) ||
		len(e.nodes) == 0 || len(e.nodes) != len(view.Peers) {
		return false
	}
	for _, node := range e.nodes {
		decision := node.partyWire
		switch decision.mode {
		case partyWireDirectUDP, partyWireDirectWSS, partyWireRelayWSS:
			if !decision.matchesLocked(e, node, now) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
