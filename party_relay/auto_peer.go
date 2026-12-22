package main

import (
	"net/http"
	"net/netip"
	"partyice"
	"strconv"
)

const peerAutoHeader = "X-Relay-Peer-Auto"
const peerAutoProfile = "signed-route-v1"

// A client can signal willingness to listen, never choose another
// participant's destination. The listener must own its observed IP.
func (c *directController) autoAddress(h http.Header, ingress netip.Addr, account uint32) (netip.Addr, bool) {
	return c.eligibleAutoAddress(h, ingress, account, false)
}
func (c *directController) eligibleAutoAddress(h http.Header, ingress netip.Addr, account uint32, opted bool) (netip.Addr, bool) {
	if !c.autoPeer || account == 0 || (!opted && !c.pilotAccounts[account]) || len(h.Values(peerAutoHeader)) != 1 {
		return netip.Addr{}, false
	}
	val := h.Get(peerAutoHeader)
	if val == "dial" {
		return netip.Addr{}, true
	}
	local, err := netip.ParseAddr(val)
	if err != nil || !local.Is4() || !local.IsGlobalUnicast() || local.String() != val {
		return netip.Addr{}, false
	}
	if local == ingress && publicIngress(local) || local.IsPrivate() && c.lanEndpoints[account].Addr() == local {
		return local, true
	}
	return netip.Addr{}, true
}
func autoPublicListener(a, b *relaySession) *relaySession {
	if !wantPublic(a, b) || !a.autoPeer || !b.autoPeer || !a.directWSS || !b.directWSS {
		return nil
	}
	if a.grant.Member > b.grant.Member {
		a, b = b, a
	}
	for _, s := range []*relaySession{a, b} {
		if s.autoLocal == s.directIngress && publicIngress(s.directIngress) {
			return s
		}
	}
	return nil
}
func (c *directController) autoLANPair(a, b *relaySession) (partyice.LANPair, bool) {
	if p, ok := c.observedPair(a, b); ok {
		return p, true
	}
	if a == nil || b == nil || !a.autoPeer || !b.autoPeer || !c.allowLANWSS || wantPublic(a, b) {
		return partyice.LANPair{}, false
	}
	pair := partyice.LANPair{Local: c.lanEndpoints[a.owner.Account], Peer: c.lanEndpoints[b.owner.Account]}
	if !pair.Valid() || a.autoLocal != pair.Local.Addr() || b.autoLocal != pair.Peer.Addr() {
		return partyice.LANPair{}, false
	}
	private := a.directIngress == a.autoLocal && b.directIngress == b.autoLocal
	shared := a.directIngress == b.directIngress && publicIngress(a.directIngress)
	return pair, private || shared
}
func (p *directWSSAttempt) bindPublic(a, b *relaySession) bool {
	return p.bindPublicRetry(a, b, nil)
}

// Reverse roles only on a fresh, mutually requested retry when both
// participants are already eligible public listeners. Never add a new
// address or change the endpoint of an in-progress WSS attempt.
func (p *directWSSAttempt) bindPublicRetry(a, b *relaySession, recovery *peerRetry) bool {
	l := autoPublicListener(a, b)
	if l == nil {
		return false
	}
	other := a
	if l == a {
		other = b
	}
	if other.autoLocal == other.directIngress && publicIngress(other.directIngress) {
		reverse := recovery != nil && recovery.restoredAttempts%2 == 1 &&
			a.peerOnly && b.peerOnly && a.peerRecovery && b.peerRecovery && !a.directLAN && !b.directLAN
		if p.internet != nil {
			reverse = p.internet.Listener == other.grant.Member
		}
		if reverse {
			l, other = other, l
		}
	}
	if p.internet == nil {
		port, err := strconv.ParseUint(randomHex(2), 16, 16)
		if err != nil {
			return false
		}
		p.internet = &partyice.PeerTCP{Listener: l.grant.Member, Endpoint: netip.AddrPortFrom(l.directIngress, 49152+uint16(port%16384)), ClientIP: other.directIngress}
	}
	return p.internet.Valid(a.grant.Member, b.grant.Member) && p.internet.Listener == l.grant.Member &&
		p.internet.Endpoint.Addr() == l.directIngress && p.internet.ClientIP == other.directIngress
}
