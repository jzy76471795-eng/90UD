package main

import (
	"partyrelay/directparty"
	"time"
)

const peerRecoveryHeader = "X-Relay-Player-Recovery"

type peerRetry struct {
	sawLANUDP, sawLANWSS          bool
	lan6Revision                  uint64
	shadowGate                    uint64
	shadowPhase, promotedPhase    uint64
	hairpinRevision               uint64
	awaitingCommit                bool
	revision                      uint64
	ready                         [2]time.Time
	actors                        [2]directActor
	activeSince, next, trialUntil time.Time
	failures, restoredAttempts    int
	shadow                        *directTeam
	promoted, promotedRevision    uint64
}

func (t *directTeam) retryFor(v directparty.View, now time.Time) *peerRetry {
	if t.recovery == nil {
		t.recovery = make(map[directparty.Pair]*peerRetry)
	}
	p := t.recovery[v.Pair]
	if p == nil {
		p = &peerRetry{}
		t.recovery[v.Pair] = p
	}
	if p.revision != v.Revision {
		if !p.activeSince.IsZero() && now.Sub(p.activeSince) >= 15*time.Second {
			p.failures = 0
			p.restoredAttempts = 0
		}
		p.revision = v.Revision
		p.ready = [2]time.Time{}
		p.shadow = nil
		p.activeSince = time.Time{}
		if v.Mode == directparty.DirectWSS || v.Mode == directparty.Direct {
			p.activeSince = now
		}
		p.next = now
		if v.Mode == directparty.Relay && p.restoredAttempts > 0 {
			p.next = now.Add(2 * time.Second << min(4, p.restoredAttempts-1))
		}
		if v.Mode == directparty.DirectWSS {
			p.next = now.Add(15 * time.Second)
		}
	}
	return p
}

func (p *peerRetry) readyToRetry(v directparty.View, s, peer *relaySession, now time.Time) bool {
	if now.Before(p.next) {
		return false
	}
	side := 0
	if s.grant.Member == v.Pair.High {
		side = 1
	}
	p.actors[side] = directCapture(s)
	p.ready[side] = now
	if p.actors[1-side] != directCapture(peer) || now.Sub(p.ready[1-side]) > 2500*time.Millisecond {
		return false
	}
	p.ready = [2]time.Time{}
	return true
}
func (p *peerRetry) staging(t *directTeam, current directparty.View, now time.Time) (*directTeam, bool) {
	if p.shadow != nil && now.Before(p.trialUntil) {
		return p.shadow, true
	}
	if now.Before(p.next) {
		return nil, false
	}
	trial, ok := t.coordinator.StageUDP(current, now)
	if !ok {
		return nil, false
	}
	p.shadow = &directTeam{coordinator: trial, pairs: make(map[directparty.Pair]*directSignalingPair)}
	p.trialUntil = now.Add(directProbeDeadline)
	p.next = now.Add(15 * time.Second << min(2, p.failures))
	p.failures++
	return p.shadow, true
}

// Keep loopback first for a shared ingress. Only after the normal paths
// failed and both endpoints explicitly requested a fresh incarnation, try
// validated external port mappings on alternate retries. No address hints.
func (c *directController) allowHairpinRetry(a, b *relaySession, retry int) bool {
	if retry < 1 || retry%2 == 0 || a == nil || b == nil || a == b || a.grant.Member == b.grant.Member || a.directIngress != b.directIngress || !publicIngress(a.directIngress) {
		return false
	}
	for _, s := range []*relaySession{a, b} {
		if !s.verifiedHairpin || !s.peerOnly || !s.peerRecovery || !s.directWAN || !s.autoPeer || s.directLAN || !s.directSource.IsLoopback() {
			return false
		}
	}
	_, lan := c.autoLANPair(a, b)
	return !lan
}
