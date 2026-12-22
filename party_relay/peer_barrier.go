package main

import (
	"context"
	"time"
)

// One notification per pair and phase. Access is under directController.mu.
// No HTTP request retains that lock, a registry lock or a grant while waiting.
type peerBarrier struct {
	revision uint64
	ready    chan struct{}
}

func (b *peerBarrier) observe(q directSignalRequest, r *directSignalReply) {
	if q.TrialOf != 0 || (q.Action != "verified" && q.Action != "installed") {
		return
	}
	if b.ready != nil && r.Revision > b.revision {
		close(b.ready)
		b.ready = nil
	}
	if r.Revision != q.Revision {
		return
	}
	if q.Action == "verified" && (r.Mode == "probing" || r.Mode == "probing_wss") ||
		q.Action == "installed" && (r.Mode == "installing" || r.Mode == "installing_wss") {
		if b.ready == nil {
			b.revision = r.Revision
			b.ready = make(chan struct{})
		}
		if b.revision == r.Revision {
			r.awaitPeer = b.ready
		}
	}
}

// A long poll is only a hint to re-read the same authorized binding. Never
// repeat a mutation or allow the signal itself to authorize a transmission.
func (v *service) afterPeerCommit(ctx context.Context, s *relaySession, q directSignalRequest, r directSignalReply) (directSignalReply, error) {
	if r.awaitPeer == nil || r.ValidForMS < 300 || len(v.inflight) > cap(v.inflight)/3 {
		return r, nil
	}
	wait := 240 * time.Millisecond
	if q.Action == "installed" {
		wait = 680 * time.Millisecond
	}
	if time.Duration(r.ValidForMS)*time.Millisecond <= wait {
		return r, nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return directSignalReply{}, ctx.Err()
	case <-timer.C:
		return r, nil
	case <-r.awaitPeer:
	}
	if err := ctx.Err(); err != nil {
		return directSignalReply{}, err
	}
	next := directSignalRequest{skipChallenge: true, Peer: q.Peer, Scope: q.Scope, Epoch: q.Epoch, View: q.View, Context: q.Context, Action: "probe"}
	return v.exchangeDirectSignal(s, next, time.Now())
}
