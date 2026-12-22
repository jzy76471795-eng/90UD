package main

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

func TestRouteHistoryOrdersOnlyFreshHealthyPairs(t *testing.T) {
	var b peerQualityBook
	now := time.Now()
	for _, six := range []bool{false, true} {
		b.establishedOn(4, partyWireDirectUDP, now, dualHistory{71, six})
		if b.dualOrderFor(4, 71, now) != (dualOrder{}) {
			t.Fatal("commit alone created a preference")
		}
		for i := 0; i < 5; i++ {
			b.echo(4, now, 10*time.Millisecond, false)
		}
		want := dualOrder{wait6: sampleGap}
		if six {
			want = dualOrder{wait4: sampleGap}
		}
		if b.dualOrderFor(4, 71, now) != want || b.dualOrderFor(5, 71, now) != (dualOrder{}) {
			t.Fatal("cross-peer or missing priority")
		}
		if b.dualOrderFor(4, 71, now.Add(16*time.Second)) != (dualOrder{}) {
			t.Fatal("old measurement")
		}
		if b.dualOrderFor(4, 72, now) != (dualOrder{}) || b.dualOrderFor(4, 71, now) != (dualOrder{}) {
			t.Fatal("changed network retained old order")
		}
		b.establishedOn(4, partyWireDirectUDP, now, dualHistory{71, six})
		for i := 0; i < 5; i++ {
			b.echo(4, now, 10*time.Millisecond, false)
		}
		b.echo(4, now, 0, true)
		if b.dualOrderFor(4, 71, now) != (dualOrder{}) {
			t.Fatal("missed echo ignored")
		}
		b.established(4, partyWireDirectWSS, now)
		if b.read(4, now).dual.network != 0 {
			t.Fatal("old network retained on fallback")
		}
	}
}

func TestRouteNetworkInvalidatesHints(t *testing.T) {
	addr := netip.MustParseAddrPort
	r := pilotReply{Prepare4: lanPreparation, Rank: &rankOffer{Local: addr("192.168.0.11:49153"), Peer: addr("192.168.0.12:49154")}, Check6: &peer6Offer{Local: addr("[2001:db8::1]:50000"), Peer: addr("[2001:db8::2]:50001")}}
	list := []net.Addr{&net.IPAddr{IP: net.IPv4(192, 168, 0, 11)}, &net.IPAddr{IP: net.IPv4(127, 0, 0, 1)}}
	interfaces := func() ([]net.Addr, error) { return list, nil }
	initial := dualNetwork(r, interfaces)
	list[0], list[1] = list[1], list[0]
	r.Check6.Local = addr("[2001:db8::1]:51000")
	if initial == 0 || dualNetwork(r, interfaces) != initial {
		t.Fatal("ephemeral ports or enumeration order affected hints")
	}
	r.Rank.Peer = addr("192.168.0.13:49154")
	if dualNetwork(r, interfaces) == initial {
		t.Fatal("LAN change ignored")
	}
	r.Rank.Peer = addr("192.168.0.12:49154")
	list = list[:1]
	if dualNetwork(r, interfaces) == initial {
		t.Fatal("local change ignored")
	}
	list = nil
	if dualNetwork(r, interfaces) != 0 {
		t.Fatal("unknown interface accepted")
	}
}

func TestRouteStaggerBoundedAndCancelable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		if !waitDualLaunch(t.Context(), 0) || time.Since(now) != 0 {
			t.Fatal("preferred path delayed")
		}
		if !waitDualLaunch(t.Context(), sampleGap) || time.Since(now) != 25*time.Millisecond {
			t.Fatal("unbounded second path")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if waitDualLaunch(ctx, sampleGap) || time.Since(now) != sampleGap {
			t.Fatal("stale probe")
		}
	})
}

func TestRouteMeasuredCostAndNoSyntheticGrades(t *testing.T) {
	ms := time.Millisecond
	short := trialSamples{used: 4, answers: 1, rtt: [4]time.Duration{ms}}
	even := trialSamples{used: 4, answers: 2, rtt: [4]time.Duration{ms, 0, ms, 0}}
	run := trialSamples{used: 4, answers: 2, rtt: [4]time.Duration{ms, ms, 0, 0}}
	if short.rank() != 0 || run.rank() != even.rank()+20 {
		t.Fatal("unstable samples classified incorrectly")
	}
	stable := trialSamples{used: 4, answers: 4, rtt: [4]time.Duration{ms, ms, ms, ms}}
	if stable.rank() != 2 || stable.rank() >= even.rank() {
		t.Fatal("missing penalty")
	}
	x := rankIPv4{ready: make(chan rankResult, 1)}
	x.ready <- rankResult{Echo: "ok", V4: 34}
	if x.grade(t.Context(), &short) != nil {
		t.Fatal("missing IPv6 samples given a synthetic grade")
	}
	if got := x.grade(t.Context(), &stable); got == nil || got.V4 != 34 || got.V6 != 2 {
		t.Fatal("complete comparison dropped")
	}
}

func TestRouteRecoveryRequiresCurrentOffer(t *testing.T) {
	e := rosterFixture()
	e.directPilot, e.peerRecovery, e.directWSSLab = true, true, true
	e.published, e.native.Installed = 1, 1
	f := e.pilotSnapshots()[2]
	f.recovering = true
	now := time.Now()
	r := pilotReply{Mode: "probing", Attempt: "own", Revision: 7, Peer: 2, until: now.Add(time.Second)}
	if !e.currentRecoveryOffer(t.Context(), f, r, now) {
		t.Fatal("current UDP offer rejected")
	}
	r.Mode = "probing_wss"
	if e.currentRecoveryOffer(t.Context(), f, r, now) {
		t.Fatal("wrong WSS generation accepted")
	}
	r.WSSBindingRevision = 7
	if !e.currentRecoveryOffer(t.Context(), f, r, now) {
		t.Fatal("current WSS offer rejected")
	}
	if e.currentRecoveryOffer(t.Context(), f, r, now.Add(700*time.Millisecond)) {
		t.Fatal("short lease")
	}
	r.Peer = 3
	if e.currentRecoveryOffer(t.Context(), f, r, now) {
		t.Fatal("cross-peer")
	}
	r.Peer = 2
	e.remote.Version++
	if e.currentRecoveryOffer(t.Context(), f, r, now) {
		t.Fatal("stale view")
	}
}
