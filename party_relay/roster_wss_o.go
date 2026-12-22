package main

import (
	"partyice"
	"time"
)

const reofferWSSHeader = "X-Relay-Reoffer-Wss"

type recentWSS struct {
	actors       [2]directActor
	approved     partyice.PeerTCP
	scope, epoch uint64
	until        time.Time
}

// Called only after normal public reachability and listener selection.
// Reoffer the port, never the old key or a different IP, role or source.
func (r *directSignalingPair) hintWSS(a, b *relaySession, side int, q directSignalRequest, now time.Time, save bool) bool {
	if !a.reofferWSS || !b.reofferWSS || q.TrialOf != 0 || q.Scope == 0 || q.Epoch == 0 || r.wss == nil || r.wss.internet == nil {
		return false
	}
	if side == 1 {
		a, b = b, a
	}
	slot := &a.recentWSS[0]
	for i := range a.recentWSS {
		p := &a.recentWSS[i]
		if p.actors == r.actors {
			slot = p
			break
		}
		if p.until.Before(slot.until) {
			slot = p
		}
	}
	current := r.wss.internet
	if !current.Valid(a.grant.Member, b.grant.Member) {
		return false
	}
	if save {
		*slot = recentWSS{r.actors, *current, q.Scope, q.Epoch, now.Add(8 * time.Second)}
		return true
	}
	if slot.actors != r.actors || slot.scope != q.Scope || slot.epoch == q.Epoch || !now.Before(slot.until) ||
		slot.approved.Listener != current.Listener || slot.approved.Endpoint.Addr() != current.Endpoint.Addr() || slot.approved.ClientIP != current.ClientIP || !slot.approved.Valid(a.grant.Member, b.grant.Member) {
		return false
	}
	v := slot.approved
	r.wss.internet = &v
	*slot = recentWSS{}
	return true
}
func (r *directSignalingPair) bindWSS(a, b *relaySession, side int, q directSignalRequest, now time.Time, recovery *peerRetry) bool {
	first := r.wss.internet == nil
	if !r.wss.bindPublicRetry(a, b, recovery) {
		return false
	}
	if first {
		r.hintWSS(a, b, side, q, now, false)
	}
	return true
}
