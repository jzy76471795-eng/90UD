package main

import (
	"testing"
	"time"
)

func TestQualityRejectsOnlyVoluntarySwitch(t *testing.T) {
	var book peerQualityBook
	n := time.Now()
	for i := 0; i < 5; i++ {
		book.echo(1, n, 550*time.Millisecond, false)
	}
	if book.trialAllowed(1, n) || !book.trialAllowed(2, n) || !book.trialAllowed(1, n.Add(36*time.Second)) {
		t.Fatal("trial cooldown")
	}
	for i := 0; i < 14; i++ {
		book.echo(1, n, 15*time.Millisecond, false)
	}
	if !book.trialAllowed(1, n) {
		t.Fatal("healthy proof not restored")
	}
	for i := 0; i < 5; i++ {
		book.echo(1, n, 0, true)
	}
	if book.trialAllowed(1, n) {
		t.Fatal("missed intervals ignored")
	}
	book.established(2, partyWireDirectUDP, n)
	book.established(1, partyWireDirectWSS, n)
	order := book.order(map[uint32]pilotFence{1: {}, 2: {}, 3: {}}, func(i uint32) bool { return i == 3 }, n)
	if len(order) != 2 || order[0] != 2 {
		t.Fatal("unverified preference")
	}
	if !book.read(2, n.Add(6*time.Minute)).last.IsZero() {
		t.Fatal("hint lifetime")
	}
	for i := uint32(1); i < 100; i++ {
		book.established(i, partyWireDirectUDP, n)
	}
	if len(book.entries) != 32 {
		t.Fatal("unbounded history")
	}
}

func TestQualityReboundStartsNewSamples(t *testing.T) {
	var b peerQualityBook
	now := time.Now()
	for i := 0; i < 7; i++ {
		b.echo(1, now, 700*time.Millisecond, false)
	}
	b.established(1, partyWireDirectWSS, now)
	if b.trialAllowed(1, now) {
		t.Fatal("hold lost on fallback")
	}
	b.established(1, partyWireDirectUDP, now.Add(time.Second))
	b.echo(1, now.Add(2*time.Second), 8*time.Millisecond, false)
	h := b.read(1, now.Add(2*time.Second))
	if h.samples != 1 || h.rtt != 8*time.Millisecond || h.jitter != 0 || h.misses != 0 || b.trialAllowed(1, now.Add(2*time.Second)) {
		t.Fatal("stale route charged to new one")
	}
}
