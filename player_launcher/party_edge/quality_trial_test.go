package main

import (
	partywss "90us.local/direct-party-wss"
	"context"
	"net"
	"testing"
	"time"
)

func TestQualityTrialScore(t *testing.T) {
	ms := time.Millisecond
	now := time.Now()
	w := partywss.Heartbeat{RTT: 20 * ms, Jitter: 3 * ms, Last: now, Samples: 7}
	for _, row := range []struct {
		rtt    [4]int
		accept bool
	}{
		{[4]int{21, 22, 23, 24}, true},
		{[4]int{49, 49, 49, 49}, true},
		{[4]int{5, 5, 5, 0}, true},
		{[4]int{11, 95, 3, 80}, false},
		{[4]int{7, 0, 6, 0}, false},
		{[4]int{0, 0, 0, 0}, false},
		{[4]int{102, 108, 103, 104}, false},
	} {
		q := trialSamples{used: 4}
		for i, v := range row.rtt {
			if v > 0 {
				q.rtt[i] = time.Duration(v) * ms
				q.answers++
			}
		}
		var book peerQualityBook
		if book.compareTrial(1, &q, w, now) != row.accept || book.trialAllowed(1, now) != row.accept || !book.trialAllowed(2, now) || !book.trialAllowed(1, now.Add(36*time.Second)) {
			t.Fatalf("decision %v", row.rtt)
		}
		if !q.preferUDP(w, now.Add(time.Second*2)) {
			t.Fatal("stale WSS veto")
		}
		weak := w
		weak.Late = 1
		if !q.preferUDP(weak, now) {
			t.Fatal("weak WSS veto")
		}
	}
}

type sampleDropper struct {
	net.Conn
	count int
}

func (c *sampleDropper) Write(b []byte) (int, error) {
	if len(b) == probeFrameSize && b[1] == sampleEcho && c.count < 2 {
		c.count++
		return len(b), nil
	}
	return c.Conn.Write(b)
}
func TestQualityTrialLoopback(t *testing.T) {
	left, right := connectedProofUDP(t)
	a := partyUDPChallenge{attempt: [16]byte{1}, key: [32]byte{2}, revision: 7, local: 1, peer: 2, ownReceipt: [16]byte{7}}
	b := a
	b.local, b.peer, b.ownReceipt = 2, 1, [16]byte{9}
	qa, _ := newTrialSamples()
	qb, _ := newTrialSamples()
	fake := a.frame(sampleAsk, qa.tags[0])
	if k, _ := b.check(fake[:]); k != 0 {
		t.Fatal("sample treated as proof")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	first, second := make(chan [16]byte, 1), make(chan [16]byte, 1)
	done := make(chan error, 2)
	go func() { done <- a.proveWith(ctx, left, first, qa) }()
	go func() { done <- b.proveWith(ctx, &sampleDropper{Conn: right}, second, qb) }()
	for i, ch := range []chan [16]byte{first, second} {
		select {
		case r := <-ch:
			if r != [][16]byte{b.ownReceipt, a.ownReceipt}[i] {
				t.Fatal("wrong challenge")
			}
		case <-ctx.Done():
			t.Fatal("trial timeout")
		}
	}
	cancel()
	<-done
	<-done
	if qa.answers != 2 || qb.answers != 4 || qa.replies != 4 || qb.replies != 4 {
		t.Fatal("incorrect sample totals")
	}
}
