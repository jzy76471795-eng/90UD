package main

import (
	"net/netip"
	"testing"
	"time"
)

// All public addresses here are inert in-memory fixture records. The test
// never dials a socket and does not contact a real mapping service.
func TestRankMappedPair(t *testing.T) {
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
		if r.rankOffer(directSignalRequest{RankMap: ra}, a, 0, true, now, expires).Peer.IsValid() {
			t.Fatal("one-sided endpoint")
		}
		if r.rankOffer(directSignalRequest{RankMap: ra}, b, 1, true, now, expires) != nil {
			t.Fatal("cross-session offer")
		}
		oa := r.rankOffer(directSignalRequest{RankMap: rb}, b, 1, true, now, expires)
		ob := r.rankOffer(directSignalRequest{RankMap: ra}, a, 0, true, now, expires)
		if !oa.Peer.IsValid() || oa.Peer != ob.Local || oa.Local != ob.Peer || oa.Key != ob.Key || oa.Receipt == ob.Receipt {
			t.Fatal("wrong pair")
		}
		req := directSignalRequest{Check6: r.ip6.receipts[1], Grade: &rankResult{Echo: oa.Receipt, V4: 15, V6: 88}}
		if r.ranking.vote(&r.ip6, req, 0, now) || r.ranking.vote(&r.ip6, req, 1, now) {
			t.Fatal("one-sided vote")
		}
		req.Check6 = r.ip6.receipts[0]
		req.Grade.Echo = ob.Receipt
		if !r.ranking.vote(&r.ip6, req, 1, now) {
			t.Fatal("missing choice")
		}
		r.finishPreparation(v, b, a, 1, select6)
	}
}
