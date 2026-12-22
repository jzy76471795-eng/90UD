package main

import (
	"net/netip"
	"testing"
)

func newApprovedLANFixture() (*directController, *relaySession, *relaySession) {
	c := newDirectController(false)
	c.autoPeer, c.allowLANWSS = true, true
	c.lanEndpoints = map[uint32]netip.AddrPort{1: netip.MustParseAddrPort("10.2.1.1:50001"), 2: netip.MustParseAddrPort("10.2.1.2:50002")}
	makeAuto := func(i uint32) *relaySession {
		x := &relaySession{owner: binding{Account: i}, directWire: true, directWSS: true, peerOnly: true, peerRecovery: true, lan6Retry: true, autoPeer: true, directSource: directWSSLoopback}
		x.directIngress = c.lanEndpoints[i].Addr()
		x.autoLocal = x.directIngress
		x.peer6 = netip.AddrFrom16([16]byte{0x26, 0, 0xab, 0xcd, 15: byte(i)})
		return x
	}
	return c, makeAuto(1), makeAuto(2)
}

func TestApprovedLANDualConsent(t *testing.T) {
	for _, tc := range []string{"both", "missing UDP", "missing WSS", "one-sided", "missing capability", "old client", "different ingress", "no auto", "explicit", "duplicate IPv6", "invalid IPv6", "no policy", "same account", "local mismatch", "feature off"} {
		t.Run(tc, func(t *testing.T) {
			p := &peerRetry{sawLANUDP: true, sawLANWSS: true}
			c, a, b := newApprovedLANFixture()
			switch tc {
			case "missing UDP":
				p.sawLANUDP = false
			case "missing WSS":
				p.sawLANWSS = false
			case "one-sided":
				b.lan6Retry = false
			case "missing capability":
				a.peerRecovery = false
			case "old client":
				b.peerOnly = false
			case "different ingress":
				b.directIngress = a.directIngress
			case "no auto":
				b.autoPeer = false
			case "explicit":
				a.directLAN = true
			case "duplicate IPv6":
				a.peer6 = b.peer6
			case "invalid IPv6":
				b.peer6 = netip.IPv6Loopback()
			case "no policy":
				c.lanEndpoints = nil
			case "same account":
				a.owner.Account = b.owner.Account
			case "local mismatch":
				a.autoLocal = b.autoLocal
			case "feature off":
				c.autoPeer = false
			}
			if c.mayRetryLAN6(a, b, p) != (tc == "both") || c.mayRetryLAN6(b, a, p) != (tc == "both") {
				t.Fatal("unexpected retry consent")
			}
		})
	}
}

func TestApprovedLANMixedPolicy(t *testing.T) {
	for _, tc := range []string{"both", "shared", "reserved", "different public", "one-sided", "missing wire", "old client", "different ingress", "no auto", "ambiguous", "two explicit", "bad source", "no policy", "same account", "local mismatch", "WSS off", "feature off"} {
		t.Run(tc, func(t *testing.T) {
			c, a, b := newApprovedLANFixture()
			a.autoPeer, a.directLAN, a.directSource = false, true, a.directIngress
			switch tc {
			case "shared":
				a.directIngress = netip.AddrFrom4([4]byte{9, 9, 9, 9})
				b.directIngress = a.directIngress
			case "reserved":
				a.directIngress = netip.MustParseAddr("192.0.2.1")
				b.directIngress = a.directIngress
			case "different public":
				a.directIngress = netip.AddrFrom4([4]byte{9, 9, 9, 9})
				b.directIngress = netip.AddrFrom4([4]byte{9, 9, 9, 10})
			case "one-sided":
				b.directWSS = false
			case "missing wire":
				a.directWire = false
			case "old client":
				b.peerOnly = false
			case "different ingress":
				b.directIngress = a.directIngress
			case "no auto":
				b.autoPeer = false
			case "ambiguous":
				a.autoPeer = true
			case "two explicit":
				b.directLAN = true
			case "bad source":
				a.directSource = b.autoLocal
			case "no policy":
				delete(c.lanEndpoints, 1)
			case "same account":
				a.owner.Account = b.owner.Account
			case "local mismatch":
				b.autoLocal = a.autoLocal
			case "WSS off":
				c.allowLANWSS = false
			case "feature off":
				c.autoPeer = false
			}
			f, ok := c.mixedLANPair(a, b)
			r, both := c.mixedLANPair(b, a)
			if ok != (tc == "both" || tc == "shared") || ok != both || ok && (f.Local != c.lanEndpoints[1] || f.Peer != c.lanEndpoints[2] || r.Local != f.Peer || r.Peer != f.Local) {
				t.Fatal("unexpected pair eligibility")
			}
		})
	}
}

func TestQualityLANRankConsent(t *testing.T) {
	for i := 0; i < 11; i++ {
		c, a, b := newApprovedLANFixture()
		a.rankDual, b.rankDual, a.rankLAN, b.rankLAN = true, true, true, true
		switch i {
		case 1:
			b.rankLAN = false
		case 2:
			a.rankDual = false
		case 3:
			b.autoPeer = false
		case 4:
			b.directLAN = true
		case 5:
			a.peer6 = b.peer6
		case 6:
			delete(c.lanEndpoints, 1)
		case 7:
			b.peerRecovery = false
		case 8:
			a.lan6Retry = false
		case 9:
			c.allowLANWSS = false
		case 10:
			b.directIngress = a.directIngress
		}
		if c.canRankLAN(a, b) != (i == 0) || c.canRankLAN(b, a) != (i == 0) {
			t.Fatalf("consent %d", i)
		}
	}
	p := pairRanking{approvedLAN: true}
	a := rankResult{V4: 75, V6: 50}
	b := rankResult{V4: 74, V6: 50}
	if !p.prefer4(a, b) {
		t.Fatal("local tie lost")
	}
	b.V4 = 76
	if p.prefer4(a, b) {
		t.Fatal("weak return route selected")
	}
	p.approvedLAN = false
	b.V4 = 50
	if p.prefer4(a, b) {
		t.Fatal("changed public rule")
	}
}
