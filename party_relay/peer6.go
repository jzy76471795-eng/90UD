package main

import (
	"crypto/rand"
	"encoding/binary"
	"net/http"
	"net/netip"
	"time"
)

const peer6Header = "X-Relay-Player-IPv6"

type peer6Offer struct {
	Local, Peer  netip.AddrPort
	Key, Receipt string
}

func global6(ip netip.Addr) bool {
	return ip.Is6() && !ip.Is4In6() && ip.Zone() == "" && netip.MustParsePrefix("2000::/3").Contains(ip) &&
		!netip.MustParsePrefix("2001:db8::/32").Contains(ip) && !netip.MustParsePrefix("2001::/23").Contains(ip) &&
		!netip.MustParsePrefix("2002::/16").Contains(ip) && !netip.MustParsePrefix("3fff::/20").Contains(ip)
}
func readPlayer6(h http.Header, enable bool) netip.Addr {
	if enable && len(h.Values(peer6Header)) == 1 {
		ip, err := netip.ParseAddr(h.Get(peer6Header))
		if err == nil && global6(ip) && ip.String() == h.Get(peer6Header) {
			return ip
		}
	}
	return netip.Addr{}
}

type v6Check struct {
	endpoints          [2]netip.AddrPort
	key                string
	receipts           [2]string
	confirmations      [2]bool
	end                time.Time
	disabled, selected bool
}

func (p *v6Check) init(a, b *relaySession, side int, now time.Time) {
	var ports [4]byte
	if _, err := rand.Read(ports[:]); err != nil {
		p.disabled = true
		return
	}
	p.endpoints[side] = netip.AddrPortFrom(a.peer6, 49152+binary.BigEndian.Uint16(ports[:2])%16384)
	p.endpoints[1-side] = netip.AddrPortFrom(b.peer6, 49152+binary.BigEndian.Uint16(ports[2:])%16384)
	p.receipts = [2]string{randomHex(16), randomHex(16)}
	p.key = randomHex(32)
	p.end = now.Add(2200 * time.Millisecond)
}

// Before nomination no game key is issued. The address shared over the
// authorized control plane is a candidate only. Neither endpoint chooses
// the target port. Either side may decline before commit.
func (r *directSignalingPair) select6(q directSignalRequest, a, b *relaySession, side int, now time.Time) (*peer6Offer, bool) {
	p := &r.ip6
	if p.disabled || !a.peerOnly || !b.peerOnly || !global6(a.peer6) || !global6(b.peer6) || a.peer6 == b.peer6 {
		return nil, false
	}
	if p.selected {
		return nil, true
	}
	if p.end.IsZero() {
		p.init(a, b, side, now)
	}
	if p.disabled || !now.Before(p.end) || q.Check6 == "decline" || p.endpoints[side].Addr() != a.peer6 || p.endpoints[1-side].Addr() != b.peer6 {
		*p = v6Check{disabled: true}
		return nil, false
	}
	if directReceiptMatches(p.receipts[1-side], q.Check6) {
		p.confirmations[side] = true
	}
	if p.confirmations[0] && p.confirmations[1] {
		*p = v6Check{selected: true, endpoints: p.endpoints}
		r.key = randomHex(32)
		r.probe = [2]string{randomHex(16), randomHex(16)}
		return nil, true
	}
	return &peer6Offer{Local: p.endpoints[side], Peer: p.endpoints[1-side], Key: p.key, Receipt: p.receipts[side]}, false
}
