package main

import (
	"net/netip"
	"time"
)

type rankOffer struct {
	Key, Receipt string
	Local, Peer  netip.AddrPort
}
type rankResult struct {
	Echo   string
	V4, V6 uint16
}
type pairRanking struct {
	approvedLAN bool
	key         string
	receipts    [2]string
	offered     [2]bool
	grades      [2]rankResult
}

// Either end may withhold a vote. Never abandon a verified IPv6
// candidate on an unconfirmed or one-sided IPv4 measurement.
func (r *pairRanking) vote(p *v6Check, q directSignalRequest, side int, now time.Time) bool {
	if q.Grade == nil || p.disabled || p.selected || !now.Before(p.end) || !r.offered[side] || !directReceiptMatches(p.receipts[1-side], q.Check6) || !directReceiptMatches(r.receipts[1-side], q.Grade.Echo) {
		return false
	}
	if r.grades[side].Echo == "" {
		r.grades[side] = *q.Grade
	}
	a, b := r.grades[0], r.grades[1]
	if a.Echo == "" || b.Echo == "" {
		return false
	}
	// Prefer the better worst direction, with 25ms hysteresis.
	if !r.prefer4(a, b) {
		return false
	}
	*p = v6Check{disabled: true}
	return true
}
func (r *pairRanking) prefer4(a, b rankResult) bool {
	v4, v6 := int(max(a.V4, b.V4)), int(max(a.V6, b.V6))
	// Preserve the local path on near ties, but never prefer a much
	// slower LAN. Ordinary public dual-stack ties continue to favor v6.
	if r.approvedLAN {
		return v4 <= v6+25
	}
	return v4+25 < v6
}
func (r *directSignalingPair) rankOffer(q directSignalRequest, s *relaySession, side int, mapped bool, now, expires time.Time) *rankOffer {
	k := &r.ranking
	if k.key == "" {
		k.key = randomHex(32)
		k.receipts = [2]string{randomHex(16), randomHex(16)}
	}
	o := &rankOffer{Key: k.key, Receipt: k.receipts[side]}
	if mapped {
		if q.RankMap == "" {
			return o
		}
		offer, ok := r.wan.authorize(directSignalRequest{Action: "probe", MapReceipt: q.RankMap}, s, side, now, expires)
		if !ok {
			return nil
		}
		if offer.Pair == nil {
			return o
		}
		o.Local, o.Peer = offer.Pair.Local, offer.Pair.Peer
	} else {
		if !s.directSource.IsLoopback() || q.RankMap != "" {
			return nil
		}
		local := netip.AddrFrom4([4]byte{127, 0, 0, 1})
		o.Local = netip.AddrPortFrom(local, r.ip6.endpoints[side].Port())
		o.Peer = netip.AddrPortFrom(local, r.ip6.endpoints[1-side].Port())
		if o.Local == o.Peer {
			return nil
		}
	}
	k.offered[side] = true
	return o
}
