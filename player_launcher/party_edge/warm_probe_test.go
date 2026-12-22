package main

import (
	"net/http"
	"testing"
	"time"
)

func TestWarmProofLimits(t *testing.T) {
	var p standbyLargeProof
	now := time.Now()
	if !p.warmDue(now, time.Time{}, true, true) {
		t.Fatal("first")
	}
	p.observe(now, now.Add(time.Millisecond*20))
	if p.warmDue(now.Add(750*time.Millisecond), now, true, true) {
		t.Fatal("no postponement")
	}
	if !p.warmDue(now.Add(time.Second), now, false, true) {
		t.Fatal("missing full proof")
	}
	if !p.warmDue(now.Add(1250*time.Millisecond), now.Add(time.Second), false, true) {
		t.Fatal("lost proof retry")
	}
	if p.warmDue(now.Add(1500*time.Millisecond), now.Add(1250*time.Millisecond), false, true) {
		t.Fatal("retry storm")
	}
	p = standbyLargeProof{}
	p.observe(now, now.Add(130*time.Millisecond))
	if !p.warmDue(now.Add(750*time.Millisecond), now, true, true) {
		t.Fatal("slow path")
	}
	p = standbyLargeProof{}
	p.observe(now, now.Add(10*time.Millisecond))
	p.warmDue(now.Add(750*time.Millisecond), now, true, true)
	if !p.warmDue(now.Add(850*time.Millisecond), now, false, false) {
		t.Fatal("pending didn't resume")
	}
	e := edgeClient{udpStandby: true}
	headers := http.Header{}
	e.setStateCapabilities(headers)
	headers.Del(idleProbeHeader)
	v := remoteView{}
	e.applyStateCapabilities(&v, headers)
	if !v.warmProbe {
		t.Fatal("new negotiation")
	}
	headers.Del(warmProbeHeader)
	e.applyStateCapabilities(&v, headers)
	if v.warmProbe {
		t.Fatal("old negotiation")
	}
}
