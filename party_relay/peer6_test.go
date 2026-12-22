package main

import (
	"net/http"
	"net/netip"
	"testing"
	"time"
)

func TestScoped6(t *testing.T) {
	n := time.Now()
	a, b := &relaySession{peerOnly: true}, &relaySession{peerOnly: true}
	a.peer6 = netip.MustParseAddr("2606:4700::1")
	b.peer6 = netip.MustParseAddr("2606:4700::2")
	for _, ip := range []string{"::1", "::ffff:192.0.2.12", "fe80::1", "fc00::8", "ff02::1", "2001:db8::12", "2002:ff::1", "2001::1", "::"} {
		if global6(netip.MustParseAddr(ip)) {
			t.Fatal("non-global candidate")
		}
	}
	h := http.Header{}
	h.Set(peer6Header, a.peer6.String())
	if readPlayer6(h, false).IsValid() || !readPlayer6(h, true).IsValid() {
		t.Fatal("opt-in")
	}
	h.Add(peer6Header, b.peer6.String())
	if readPlayer6(h, true).IsValid() {
		t.Fatal("ambiguous")
	}
	var r directSignalingPair
	offer, _ := r.select6(directSignalRequest{}, a, b, 0, n)
	if offer == nil || offer.Local.Port() < 49152 || offer.Peer.Port() < 49152 || r.key != "" {
		t.Fatal("preflight")
	}
	other, ready := r.select6(directSignalRequest{Check6: offer.Receipt}, b, a, 1, n)
	if ready || other == nil || other.Peer != offer.Local || r.key != "" {
		t.Fatal("one-sided")
	}
	_, ready = r.select6(directSignalRequest{Check6: offer.Receipt}, a, b, 0, n)
	if ready {
		t.Fatal("own echo")
	}
	_, ready = r.select6(directSignalRequest{Check6: other.Receipt}, a, b, 0, n)
	if !ready || r.key == "" || r.key == offer.Key {
		t.Fatal("pair confirmation")
	}
	for _, reason := range []string{"expire", "decline"} {
		r = directSignalingPair{}
		r.select6(directSignalRequest{}, a, b, 0, n)
		when := n
		if reason == "expire" {
			when = n.Add(3 * time.Second)
		}
		if offer, yes := r.select6(directSignalRequest{Check6: reason}, b, a, 1, when); yes || offer != nil || !r.ip6.disabled || r.key != "" {
			t.Fatal("IPv4 fallback")
		}
	}
}
