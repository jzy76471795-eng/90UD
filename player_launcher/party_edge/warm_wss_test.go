package main

import (
	"testing"
	"time"
)

func TestWarmWSSNoEarlyDuplicate(t *testing.T) {
	sent := time.Now()
	now := sent.Add(300 * time.Millisecond)
	v := remoteView{warmProbe: true, extendedUDP: true, Version: 3}
	e := edgeClient{remote: v, deadline: sent.Add(4 * time.Second), wssVerified: map[int]time.Time{}}
	if e.freshWarmWSS(v, true, sent, sent, now) {
		t.Fatal("missing echoes")
	}
	for _, size := range []int{64, 512, 8192} {
		e.wssVerified[size] = sent.Add(30 * time.Millisecond)
	}
	if !e.freshWarmWSS(v, true, sent, sent, now) {
		t.Fatal("redundant preflight not suppressed")
	}
	if e.freshWarmWSS(v, true, sent, sent, sent.Add(time.Second)) || e.freshWarmWSS(v, false, sent, sent, now) {
		t.Fatal("moved normal deadline")
	}
	for _, size := range []int{64, 512, 8192} {
		e.wssVerified[size] = sent.Add(-time.Millisecond)
		if e.freshWarmWSS(v, true, sent, sent, now) {
			t.Fatal("accepted stale WSS proof")
		}
		e.wssVerified[size] = sent.Add(30 * time.Millisecond)
	}
	for _, change := range []func(*remoteView){func(r *remoteView) { r.Active = true }, func(r *remoteView) { r.warmProbe = false }, func(r *remoteView) { r.Transport.Scope = 1 }, func(r *remoteView) { r.Version++ }, func(r *remoteView) { r.Transport.Failed = true }} {
		other := v
		change(&other)
		if e.freshWarmWSS(other, true, sent, sent, now) {
			t.Fatal("suppressed new proof")
		}
	}
}
