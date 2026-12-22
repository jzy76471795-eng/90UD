package main

import (
	"crypto/rand"
	"encoding/binary"
	"flag"
	"net/http"
	"net/netip"
	"partyice"
	"time"
)

var discoverLAN = flag.Bool("direct-local-discovery", false, "allow mutually opted-in clients on server-observed same private /24 when no LAN list is configured")

const observedLANHeader = "X-Relay-Local-Discovery"
const reoffer6Header = "X-Relay-Reoffer6"

func observedPrivate(h http.Header, ip netip.Addr) bool {
	return ip.Is4() && ip.IsPrivate() && len(h.Values(observedLANHeader)) == 1 && h.Get(observedLANHeader) == "v1" && len(h.Values(peerAutoHeader)) == 1 && h.Get(peerAutoHeader) == ip.String()
}
func newLANPort() uint16 {
	var v [2]byte
	if _, err := rand.Read(v[:]); err != nil {
		return 0
	}
	return 49152 + binary.BigEndian.Uint16(v[:])%16384
}
func (c *directController) observedPair(a, b *relaySession) (partyice.LANPair, bool) {
	valid := func(s *relaySession) bool {
		return s != nil && s.localSlot >= 49152 && s.peerOnly && s.autoPeer && s.directWSS && !s.directLAN && !s.directWAN && s.owner.Account != 0 && s.directIngress.Is4() && s.directIngress.IsPrivate()
	}
	if !*discoverLAN || !c.autoPeer || c.lanEndpoints != nil || !valid(a) || !valid(b) || a.owner.Account == b.owner.Account || a.directIngress == b.directIngress || !netip.PrefixFrom(a.directIngress, 24).Contains(b.directIngress) {
		return partyice.LANPair{}, false
	}
	// Use the other member's server-selected slot to avoid binding all peers to one port.
	p := partyice.LANPair{Local: netip.AddrPortFrom(a.directIngress, b.localSlot), Peer: netip.AddrPortFrom(b.directIngress, a.localSlot)}
	return p, p.Valid()
}

// Owned by the lower member under directController.mu. A hint can only
// supply endpoints to a brand new two-way proof, never skip that proof.
type recent6 struct {
	actors       [2]directActor
	endpoints    [2]netip.AddrPort
	scope, epoch uint64
	until        time.Time
}

func (r *directSignalingPair) hint6(a, b *relaySession, side int, q directSignalRequest, now, expires time.Time, save bool) bool {
	if !a.reoffer6 || !b.reoffer6 || q.TrialOf != 0 || q.Scope == 0 || q.Epoch == 0 || !now.Before(expires) {
		return false
	}
	if side == 1 {
		a, b = b, a
	}
	slot := &a.recent6[0]
	for i := range a.recent6 {
		p := &a.recent6[i]
		if p.actors == r.actors {
			slot = p
			break
		}
		if p.until.Before(slot.until) {
			slot = p
		}
	}
	if save {
		if !r.ip6.selected {
			return false
		}
		end := now.Add(1500 * time.Millisecond)
		if expires.Before(end) {
			end = expires
		}
		*slot = recent6{r.actors, r.ip6.endpoints, q.Scope, q.Epoch, end}
		return true
	}
	if !r.ip6.end.IsZero() || r.ip6.disabled || r.ip6.selected || slot.actors != r.actors || slot.scope != q.Scope || slot.epoch == q.Epoch || !now.Before(slot.until) || slot.endpoints[0].Addr() != a.peer6 || slot.endpoints[1].Addr() != b.peer6 {
		return false
	}
	r.ip6.init(a, b, 0, now)
	if r.ip6.disabled {
		return false
	}
	r.ip6.endpoints = slot.endpoints
	*slot = recent6{}
	return true
}
