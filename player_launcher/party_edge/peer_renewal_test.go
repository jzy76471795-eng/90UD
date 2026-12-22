package main

import (
	"context"
	"testing"
	"time"
)

func TestExpeditedLimited(t *testing.T) {
	n := time.Now()
	for _, v := range []struct {
		remaining, ago time.Duration
		want           bool
	}{{0, 2 * time.Second, false}, {time.Second, 2 * time.Second, false}, {time.Millisecond, 0, false}, {800 * time.Millisecond, time.Second, true}} {
		if expediteRenewal(n, n.Add(v.remaining), n.Add(-v.ago)) != v.want {
			t.Fatal(v)
		}
	}
	e := &edgeClient{}
	e.cfg.peerOnly = true
	e.peerNext = n.Add(350 * time.Millisecond)
	old := e.peerNext
	ctx, cancel := context.WithTimeout(context.Background(), 125*time.Millisecond)
	defer cancel()
	if err := e.waitPeerSignal(e.renewContext(ctx, n.Add(800*time.Millisecond))); err != nil || !e.peerNext.Equal(old.Add(90*time.Millisecond)) {
		t.Fatal("reservation not charged")
	}
	if err := e.waitPeerSignal(e.renewContext(ctx, n.Add(800*time.Millisecond))); err != context.DeadlineExceeded {
		t.Fatal("borrowed twice")
	}
}
