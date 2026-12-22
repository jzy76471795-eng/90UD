package main

import (
	"net/netip"
	"partyice"
	"testing"
	"time"
)

func TestHairpinRetryOnly(t *testing.T) {
	ip := netip.AddrFrom4([4]byte{9, 9, 9, 9})
	f := newPeerMonitorFixture(t, true, true, "v1", "v1")
	sessions := [2]*relaySession{}
	f.s.registry.mu.Lock()
	for i := range sessions {
		s := f.s.registry.byID[f.actors[i].grant.Member]
		sessions[i] = s
		s.directIngress = ip
		s.autoPeer, s.directWAN, s.verifiedHairpin = true, true, true
	}
	f.s.registry.mu.Unlock()
	call := func(i int, q directSignalRequest) directSignalReply {
		t.Helper()
		q.Peer, q.Scope, q.Epoch, q.View, q.Context = f.actors[1-i].grant.Member, 81, 7, f.view, f.actors[i].ctx
		reply, err := f.s.exchangeDirectSignal(sessions[i], q, time.Now())
		if err != nil {
			t.Fatal(q.Action, err)
		}
		if reply.Mode == "relay" || reply.Mode == "relay_udp" {
			t.Fatal("formal relay exposed")
		}
		return reply
	}
	p := call(0, directSignalRequest{Action: "probe"})
	if p.Mode != "probing" || p.WAN != nil || p.LAN != nil {
		t.Fatal("initial loopback displaced")
	}
	w := call(0, directSignalRequest{Action: "fallback", Revision: p.Revision})
	if w.Mode != "probing_wss" || w.Internet != nil {
		t.Fatal("initial WSS displaced")
	}
	u := call(0, directSignalRequest{Action: "fallback", Revision: w.Revision})
	if u.Mode != "unavailable" {
		t.Fatal("formal relay fallback")
	}
	req := directSignalRequest{Action: "retry", Revision: u.Revision}
	if r := call(0, req); r.Mode != "unavailable" || r.WAN != nil {
		t.Fatal("unilateral retry")
	}
	next := call(1, req)
	if next.WAN == nil || next.Mode != "probing" || next.WAN.Pair != nil {
		t.Fatal("missing verified-mapping stage")
	}
	other := call(0, directSignalRequest{Action: "probe"})
	if other.WAN == nil || other.WAN.Pair != nil {
		t.Fatal("premature disclosure")
	}
	a, b := netip.AddrPortFrom(ip, 42101), netip.AddrPortFrom(ip, 42102)
	mapA := sessions[0].wanMaps.echo(other.WAN.Challenge, a, time.Now())
	mapB := sessions[1].wanMaps.echo(next.WAN.Challenge, b, time.Now())
	if r := call(0, directSignalRequest{Action: "probe", Revision: next.Revision, MapReceipt: mapA}); r.WAN == nil || r.WAN.Pair != nil {
		t.Fatal("one-sided proof")
	}
	if r := call(1, directSignalRequest{Action: "probe", Revision: next.Revision, MapReceipt: mapB}); r.WAN == nil || r.WAN.Pair == nil || r.WAN.Pair.Local != b || r.WAN.Pair.Peer != a {
		t.Fatal("missing pair")
	}
	if r := call(0, directSignalRequest{Action: "probe"}); r.WAN == nil || r.WAN.Pair == nil || r.WAN.Pair.Local != a || r.WAN.Pair.Peer != b {
		t.Fatal("wrong pair")
	}
	if f.s.peerMetrics.snapshot()["verified_hairpin_started"] != 1 {
		t.Fatal("retry counted incorrectly")
	}
}
func TestHairpinExclusions(t *testing.T) {
	ip := netip.AddrFrom4([4]byte{9, 9, 9, 9})
	actor := func(id uint32) *relaySession {
		return &relaySession{owner: binding{Account: id}, grant: sessionGrant{Member: id}, directIngress: ip, directSource: directWSSLoopback, verifiedHairpin: true, peerOnly: true, peerRecovery: true, directWAN: true, autoPeer: true}
	}
	a, b := actor(1), actor(2)
	c := directController{}
	if c.allowHairpinRetry(a, b, 0) || !c.allowHairpinRetry(a, b, 1) || c.allowHairpinRetry(a, b, 2) || !c.allowHairpinRetry(a, b, 3) {
		t.Fatal("retry pattern")
	}
	for _, mutate := range []func(*relaySession){
		func(s *relaySession) { s.autoPeer = false }, func(s *relaySession) { s.peerOnly = false }, func(s *relaySession) { s.directWAN = false }, func(s *relaySession) { s.verifiedHairpin = false },
		func(s *relaySession) { s.directLAN = true }, func(s *relaySession) { s.directIngress = netip.AddrFrom4([4]byte{8, 8, 8, 8}) }, func(s *relaySession) { s.directSource = s.directIngress },
	} {
		x := actor(3)
		mutate(x)
		if c.allowHairpinRetry(x, b, 1) || c.allowHairpinRetry(a, x, 1) {
			t.Fatal("ineligible pair")
		}
	}
	a.autoLocal = netip.AddrFrom4([4]byte{192, 168, 1, 2})
	b.autoLocal = netip.AddrFrom4([4]byte{192, 168, 1, 3})
	c.allowLANWSS = true
	c.lanEndpoints = map[uint32]netip.AddrPort{1: netip.AddrPortFrom(a.autoLocal, 50401), 2: netip.AddrPortFrom(b.autoLocal, 50402)}
	if _, ok := c.autoLANPair(a, b); !ok || c.allowHairpinRetry(a, b, 1) {
		t.Fatal("exact LAN displaced")
	}
}
func TestHairpinProofNoSubstitution(t *testing.T) {
	ip := netip.AddrFrom4([4]byte{9, 9, 9, 9})
	now := time.Now()
	until := now.Add(time.Second)
	for _, test := range []struct{ verified, samePort, ok bool }{{false, false, false}, {true, true, false}, {true, false, true}} {
		p := publicAttempt{hairpin: test.verified}
		a, b := &relaySession{directIngress: ip, directWAN: true}, &relaySession{directIngress: ip, directWAN: true}
		q := directSignalRequest{Action: "probe"}
		x, _ := p.authorize(q, a, 0, now, until)
		y, _ := p.authorize(q, b, 1, now, until)
		local, remote := netip.AddrPortFrom(ip, 42101), netip.AddrPortFrom(ip, 42102)
		if test.samePort {
			remote = local
		}
		q.MapReceipt = a.wanMaps.echo(x.Challenge, local, now)
		if _, ok := p.authorize(q, b, 1, now, until); ok {
			t.Fatal("cross-session proof")
		}
		if offer, ok := p.authorize(q, a, 0, now, until); !ok || offer.Pair != nil {
			t.Fatal("single proof")
		}
		q.MapReceipt = b.wanMaps.echo(y.Challenge, remote, now)
		o, ok := p.authorize(q, b, 1, now, until)
		if !ok || (o.Pair != nil) != test.ok {
			t.Fatal("mapping gate")
		}
		if !test.ok {
			continue
		}
		q.MapReceipt = ""
		q.ICE = &directICESignal{Candidates: []directICECandidate{{Endpoint: local, Reflexive: true}}}
		if _, ok := p.authorize(q, b, 1, now, until); ok {
			t.Fatal("offered peer tuple as local")
		}
		q.ICE.Candidates[0].Endpoint = remote
		if _, ok := p.authorize(q, b, 1, now, until); !ok {
			t.Fatal("verified local tuple")
		}
		if _, ok := p.authorize(q, b, 1, until, until.Add(time.Second)); ok {
			t.Fatal("expired")
		}
		if !(partyice.PublicPair{Local: local, Peer: remote}).ValidHairpin() {
			t.Fatal("endpoint validation")
		}
	}
}
