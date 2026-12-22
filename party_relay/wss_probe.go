package main

import "time"

const (
	wssProbeHeader = "X-Relay-WSS-Probe"
	wssProbePolicy = "wss-v1"
	wssLargePeriod = 4 * time.Second
)

// The caller holds registry and authority read locks. A pending reservation,
// stale authority, or a peer change returns the route to full-rate proof.
func (reg *registry) budgetWSSLocked(s *relaySession, mine Member, path pathView, report nativeReport, now time.Time) bool {
	a := reg.authority
	if !a.establishedUDPBudget || !s.wssProbeCapable.Load() ||
		!mine.Active || mine.Scope == 0 || mine.Epoch == 0 ||
		path.Mode != "wss" || path.Failed || path.Scope != mine.Scope || path.Epoch != mine.Epoch ||
		a.pending[mine.ID].ID != 0 || !now.Before(a.expires) || now.Sub(a.heartbeat) >= 3*time.Second ||
		reg.view == 0 || report.Installed != reg.view || report.Actor != s.owner.Actor {
		return false
	}
	peers := 0
	for id, member := range a.members {
		if id == mine.ID || !member.Active || member.Scope != mine.Scope || member.Epoch != mine.Epoch {
			continue
		}
		peer := reg.byID[id]
		if peer == nil || !peer.connected.Load() || peer.closed.Load() {
			return false
		}
		confirmed := false
		for _, item := range report.Peers {
			if item.Key == peer.owner.Key && item.State == 0 && item.Confirmed {
				confirmed = true
				break
			}
		}
		if !confirmed {
			return false
		}
		peers++
	}
	return peers > 0
}
