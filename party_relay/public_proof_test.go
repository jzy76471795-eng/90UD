package main

import (
	"net"
	"net/netip"
	"partyice"
	"testing"
	"time"
)

// Addresses below are inert test data. Nothing is sent on a socket.
func TestProofOutsideLoopbackFixture(t *testing.T) {
	a, b := netip.MustParseAddrPort("9.9.9.9:40120"), netip.MustParseAddrPort("8.8.8.8:40123")
	for _, ip := range []string{"0.0.0.0", "10.0.0.1", "127.0.0.1", "100.64.0.1", "192.168.0.1", "169.254.0.1", "192.0.2.1", "198.51.100.1", "203.0.113.1", "::1", "224.0.0.1", "::ffff:9.9.9.9"} {
		if publicIngress(netip.MustParseAddr(ip)) {
			t.Fatal("accepted nonpublic ingress")
		}
	}
	if partyice.ValidPublicEndpoint(netip.AddrPortFrom(a.Addr(), 1023)) {
		t.Fatal("low port")
	}
	now := time.Now()
	until := now.Add(time.Second)
	x := &relaySession{directIngress: a.Addr(), grant: sessionGrant{Member: 1, Session: 21}, secret: make([]byte, 32)}
	y := &relaySession{directWAN: true, directIngress: b.Addr()}
	if wantPublic(x, y) {
		t.Fatal("unilateral discovery")
	}
	x.directWAN = true
	x.connected.Store(true)
	if !wantPublic(x, y) {
		t.Fatal("pair")
	}
	v := service{registry: &registry{byID: map[uint32]*relaySession{1: x}}}
	var p publicAttempt
	q := directSignalRequest{Action: "probe"}
	start, ok := p.authorize(q, x, 0, now, until)
	if !ok || start.Pair != nil {
		t.Fatal("premature address")
	}
	challenge := challengeFrame(x, 3, start.Challenge, "")
	if v.publicEcho(challenge, net.UDPAddrFromAddrPort(b), now) != nil {
		t.Fatal("source")
	}
	challenge[8] ^= 1
	if v.publicEcho(challenge, net.UDPAddrFromAddrPort(a), now) != nil {
		t.Fatal("member")
	}
	challenge[8] ^= 1
	if v.publicEcho(challengeFrame(x, 3, randomHex(16), ""), net.UDPAddrFromAddrPort(a), now) != nil {
		t.Fatal("nonce")
	}
	for i := 0; i < 3; i++ {
		if !validChallenge(x, v.publicEcho(challenge, net.UDPAddrFromAddrPort(a), now), 4) {
			t.Fatal("missing echo")
		}
		if x.wanMaps.echo(start.Challenge, netip.AddrPortFrom(a.Addr(), 40222), now) != "" {
			t.Fatal("changed port")
		}
	}
	if v.publicEcho(challenge, net.UDPAddrFromAddrPort(a), now) != nil {
		t.Fatal("echo budget")
	}
	q.MapReceipt = randomHex(16)
	if _, ok = p.authorize(q, x, 0, now, until); ok {
		t.Fatal("unverified")
	}
	q.MapReceipt = p.records[0].receipt
	if y.wanMaps.confirm(p.records[0], q.MapReceipt, now).IsValid() {
		t.Fatal("cross-session")
	}
	if offer, ok := p.authorize(q, x, 0, now, until); !ok || offer.Pair != nil {
		t.Fatal("one-sided offer")
	}
	q.MapReceipt = ""
	other, ok := p.authorize(q, y, 1, now, until)
	if !ok || other.Pair != nil {
		t.Fatal("premature remote disclosure")
	}
	q.MapReceipt = y.wanMaps.echo(other.Challenge, b, now)
	if offer, ok := p.authorize(q, y, 1, now, until); !ok || offer.Pair == nil || offer.Pair.Peer != a || offer.Pair.Local != b {
		t.Fatal("pair proof")
	}
	q.MapReceipt = ""
	q.ICE = &directICESignal{Candidates: []directICECandidate{{Reflexive: true, Endpoint: a}}}
	if _, ok = p.authorize(q, y, 1, now, until); ok {
		t.Fatal("unproven endpoint")
	}
	q.ICE.Candidates[0].Endpoint = b
	if _, ok = p.authorize(q, y, 1, now, until); !ok {
		t.Fatal("approved endpoint")
	}
	if _, ok = p.authorize(q, y, 1, until, until.Add(time.Second)); ok {
		t.Fatal("old proof")
	}
	for i := 0; i < 2; i++ {
		if x.wanMaps.issue(now, until) == nil {
			t.Fatal("capacity")
		}
	}
	if x.wanMaps.issue(now, until) != nil || x.wanMaps.issue(until, until.Add(time.Second)) == nil {
		t.Fatal("slot reuse")
	}
}
