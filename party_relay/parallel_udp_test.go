package main

import (
	"net/netip"
	"testing"
	"time"
)

// All public addresses here are inert in-memory fixture records. The test
// never dials a socket and does not contact a real mapping service.
func TestParallelMapping(t *testing.T) {
	now := time.Now()
	expires := now.Add(6 * time.Second)
	v := &service{peerOnly: true}
	a := &relaySession{peerOnly: true, autoPeer: true, directWAN: true, parallelUDP: true, peer6: netip.MustParseAddr("2606:4700::1"), directIngress: netip.MustParseAddr("9.9.9.9")}
	b := &relaySession{peerOnly: true, autoPeer: true, directWAN: true, parallelUDP: true, peer6: netip.MustParseAddr("2606:4700::2"), directIngress: netip.MustParseAddr("8.8.8.8")}
	for _, select6 := range []bool{true, false} {
		var r directSignalingPair
		r.ip6.init(a, b, 0, now)
		b.parallelUDP = false
		if r.prepare4(v, a, b, 0, true, now, expires) != "" {
			t.Fatal("legacy peer received parallel feature")
		}
		b.parallelUDP = true
		b.directWAN = false
		if r.prepare4(v, a, b, 0, true, now, expires) != "" {
			t.Fatal("unilateral public opt-in")
		}
		b.directWAN = true
		if r.prepare4(v, a, b, 0, false, now, expires) != "" || r.prepare4(v, a, b, 0, true, r.ip6.end, expires) != "" {
			t.Fatal("wrong path or expired preflight")
		}
		ca := r.prepare4(v, a, b, 0, true, now, expires)
		cb := r.prepare4(v, b, a, 1, true, now, expires)
		if ca == "" || cb == "" || ca == cb || r.key != "" || ca != r.prepare4(v, a, b, 0, true, now, expires) {
			t.Fatal("parallel mapping receipt or key leak")
		}
		ra := a.wanMaps.echo(ca, netip.AddrPortFrom(a.directIngress, 43001), now)
		rb := b.wanMaps.echo(cb, netip.AddrPortFrom(b.directIngress, 43002), now)
		if ra == "" || rb == "" || a.wanMaps.echo(cb, netip.AddrPortFrom(a.directIngress, 43001), now) != "" {
			t.Fatal("wrong mapping scope")
		}
		sibling := a.wanMaps.issue(now, expires)
		if sibling == nil {
			t.Fatal("missing sibling slot")
		}
		r.finishPreparation(v, b, a, 1, select6)
		if a.wanMaps.echo(sibling.challenge, netip.AddrPortFrom(a.directIngress, 44001), now) == "" {
			t.Fatal("retired sibling mapping")
		}
		if select6 {
			if a.wanMaps.echo(ca, netip.AddrPortFrom(a.directIngress, 43001), now) != "" || b.wanMaps.echo(cb, netip.AddrPortFrom(b.directIngress, 43002), now) != "" {
				t.Fatal("losing slot not released")
			}
			continue
		}
		if _, ok := r.wan.authorize(directSignalRequest{MapReceipt: ra}, b, 1, now, expires); ok {
			t.Fatal("cross-session proof")
		}
		first, ok := r.wan.authorize(directSignalRequest{MapReceipt: ra}, a, 0, now, expires)
		if !ok || first.Pair != nil || first.Challenge != ca {
			t.Fatal("premature pairing")
		}
		second, ok := r.wan.authorize(directSignalRequest{MapReceipt: rb}, b, 1, now, expires)
		if !ok || second.Pair == nil || second.Challenge != cb || r.key != "" {
			t.Fatal("failed to reuse same mapped endpoints")
		}
	}
	m := v.peerMetrics.snapshot()
	if m["parallel_mapping_offered"] != 4 || m["parallel_returned_to_ipv4"] != 1 || m["parallel_ipv6_selected"] != 1 {
		t.Fatal("unexpected counters")
	}
}
