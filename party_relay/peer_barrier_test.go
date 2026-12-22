package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestPeerBarrier(t *testing.T) {
	for _, phase := range [][3]string{{"verified", "probing", "installing"}, {"verified", "probing_wss", "installing_wss"}, {"installed", "installing", "direct"}, {"installed", "installing_wss", "direct_wss"}} {
		var a, b peerBarrier
		q := directSignalRequest{Action: phase[0], Revision: 3}
		r := directSignalReply{Mode: phase[1], Revision: 3}
		a.observe(q, &r)
		if r.awaitPeer == nil {
			t.Fatal("missing barrier")
		}
		raw, err := json.Marshal(r)
		if err != nil || !json.Valid(raw) {
			t.Fatal("barrier leaked into response")
		}
		stale := directSignalReply{Mode: phase[2], Revision: 4}
		b.observe(q, &stale)
		trial := q
		trial.TrialOf = 1
		a.observe(trial, &stale)
		a.observe(q, &r)
		select {
		case <-r.awaitPeer:
			t.Fatal("cross-pair, shadow or duplicate wake")
		default:
		}
		a.observe(q, &stale)
		select {
		case <-r.awaitPeer:
		default:
			t.Fatal("no wake")
		}
		if stale.awaitPeer != nil {
			t.Fatal("last confirmer blocked")
		}
	}
}
func TestPeerBarrierCancelAndLimit(t *testing.T) {
	v := &service{inflight: make(chan struct{}, 3)}
	q := directSignalRequest{Action: "installed"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := directSignalReply{Mode: "installing", ValidForMS: 3000, awaitPeer: make(chan struct{})}
	if _, err := v.afterPeerCommit(ctx, nil, q, r); err != context.Canceled {
		t.Fatal("does not honor cancellation")
	}
	for i := 0; i < 2; i++ {
		v.inflight <- struct{}{}
	}
	start := time.Now()
	for i := 0; i < 2; i++ {
		out, err := v.afterPeerCommit(context.Background(), nil, q, r)
		if err != nil || out.Mode != "installing" || out.ValidForMS != r.ValidForMS || time.Since(start) > 100*time.Millisecond {
			t.Fatal("pressure must not delay, promote or extend")
		}
		<-v.inflight
		r.ValidForMS = 410
	}
}
