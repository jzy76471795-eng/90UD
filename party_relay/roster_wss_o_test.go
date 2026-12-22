package main

import (
	"net/netip"
	"testing"
	"time"
)

func TestOWSSReoffer(t *testing.T) {
	_, a, b := newApprovedLANFixture()
	a.grant.Member, b.grant.Member = 1, 2
	a.directWAN, b.directWAN, a.reofferWSS, b.reofferWSS = true, true, true, true
	a.directIngress = netip.MustParseAddr("8.8.8.8")
	a.autoLocal = a.directIngress
	b.directIngress = netip.MustParseAddr("1.1.1.1")
	now := time.Now()
	q := directSignalRequest{Scope: 1, Epoch: 7}
	r := &directSignalingPair{actors: [2]directActor{{session: 1}, {session: 2}}, wss: &directWSSAttempt{}}
	if !r.bindWSS(a, b, 0, q, now, nil) || !r.hintWSS(a, b, 0, q, now, true) {
		t.Fatal("save")
	}
	previous := *r.wss.internet
	q.Epoch++
	r.wss = &directWSSAttempt{}
	if !r.bindWSS(b, a, 1, q, now, nil) || *r.wss.internet != previous {
		t.Fatal("authorized reoffer")
	}
	if !r.hintWSS(a, b, 0, q, now, true) {
		t.Fatal("resave")
	}
	q.Epoch++
	r.wss.internet.ClientIP = netip.MustParseAddr("9.9.9.9")
	if r.hintWSS(a, b, 0, q, now, false) {
		t.Fatal("changed source")
	}
	r.wss.internet = &previous
	if r.hintWSS(a, b, 0, q, now.Add(9*time.Second), false) {
		t.Fatal("expired")
	}
}
