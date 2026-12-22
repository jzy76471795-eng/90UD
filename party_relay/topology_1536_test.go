package main

import (
	"net/netip"
	"testing"
	"time"
)

func TestMixedPublicOnlyEligiblePairsProbe(t *testing.T) {
	h, _ := directTLSFixturePolicy(t, true, map[uint32]bool{1: true, 2: true, 3: true})
	actors, view := directFixtureParty(t, h)
	reg := h.s.registry
	reg.mu.Lock()
	var s [3]*relaySession
	for i := range s {
		s[i] = reg.byID[actors[i].grant.Member]
		s[i].directIngress = netip.MustParseAddr("9.9.9.9")
		s[i].directWAN = i != 1
	}
	s[1].directIngress = netip.MustParseAddr("8.8.8.8")
	reg.mu.Unlock()
	request := func(i, j int) directSignalReply {
		q := directSignalRequest{Action: "probe", Scope: 81, Epoch: 7, View: view, Context: actors[i].ctx, Peer: actors[j].grant.Member}
		reply, err := h.s.exchangeDirectSignal(s[i], q, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	for _, p := range [][2]int{{0, 1}, {1, 0}, {1, 2}} {
		r := request(p[0], p[1])
		if r.Mode != "relay" || r.WAN != nil || r.Attempt != "" || r.WSS != nil || r.ICE != nil {
			t.Fatal("unshared path must stay relayed")
		}
	}
	if r := request(0, 2); r.Mode != "probing" || r.WAN != nil || r.Attempt == "" {
		t.Fatal("other peer pair disturbed")
	}
	if peerTopology(s[0], s[2], "peer_udp") != "same_host" {
		t.Fatal("same host")
	}
	reg.mu.Lock()
	s[2].directIngress = netip.MustParseAddr("8.8.4.4")
	reg.mu.Unlock()
	if peerTopology(s[0], s[2], "peer_udp") != "public_udp" || incompatibleLoopback(s[0], s[2]) {
		t.Fatal("consenting public peers")
	}
}
