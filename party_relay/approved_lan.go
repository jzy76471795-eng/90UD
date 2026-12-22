package main

import (
	"partyice"
)

const lanRankHeader = "X-Relay-Approved-LAN-Rank"
const lanRankProfile = "paired-lan6-v1"
const lanPreparation = "approved-lan"
const lan6RetryHeader = "X-Relay-Approved-LAN-Retry"
const lan6RetryProfile = "paired6-v1"

// A mixed profile never grants a new private destination. Both addresses and
// ports are supplied exclusively by the existing two-account operator policy.
func (c *directController) mixedLANPair(a, b *relaySession) (partyice.LANPair, bool) {
	if a == nil || b == nil || a.directLAN == b.directLAN || !c.autoPeer || !c.allowLANWSS ||
		!a.peerOnly || !b.peerOnly || !a.directWire || !b.directWire || !c.negotiatedWSS(a) || !c.negotiatedWSS(b) ||
		a.owner.Account == 0 || b.owner.Account == 0 || a.owner.Account == b.owner.Account || wantPublic(a, b) {
		return partyice.LANPair{}, false
	}
	fixed, auto := a, b
	if b.directLAN {
		fixed, auto = b, a
	}
	if fixed.autoPeer || !auto.autoPeer || auto.autoLocal != c.lanEndpoints[auto.owner.Account].Addr() ||
		fixed.directSource != c.lanEndpoints[fixed.owner.Account].Addr() {
		return partyice.LANPair{}, false
	}
	p := partyice.LANPair{Local: c.lanEndpoints[a.owner.Account], Peer: c.lanEndpoints[b.owner.Account]}
	private := a.directIngress == p.Local.Addr() && b.directIngress == p.Peer.Addr()
	shared := a.directIngress == b.directIngress && publicIngress(a.directIngress)
	if !p.Valid() || (!private && !shared) {
		return partyice.LANPair{}, false
	}
	return p, true
}

// Only a fresh, mutually requested retry after LAN UDP and LAN WSS ran
// out of options. A pinned LAN participant can never opt into this branch.
func (c *directController) mayRetryLAN6(a, b *relaySession, p *peerRetry) bool {
	if p == nil || !p.sawLANUDP || !p.sawLANWSS || !c.autoPeer || a == nil || b == nil ||
		!a.peerOnly || !b.peerOnly || !a.peerRecovery || !b.peerRecovery ||
		a.directLAN || b.directLAN || !a.lan6Retry || !b.lan6Retry ||
		!global6(a.peer6) || !global6(b.peer6) || a.peer6 == b.peer6 {
		return false
	}
	_, ok := c.autoLANPair(a, b)
	return ok
}

func (c *directController) canRankLAN(a, b *relaySession) bool {
	if !c.autoPeer || a == nil || b == nil || !a.rankLAN || !b.rankLAN || !a.rankDual || !b.rankDual || !a.lan6Retry || !b.lan6Retry ||
		a.directLAN || b.directLAN || !a.peerOnly || !b.peerOnly || !a.peerRecovery || !b.peerRecovery ||
		!global6(a.peer6) || !global6(b.peer6) || a.peer6 == b.peer6 {
		return false
	}
	_, ok := c.autoLANPair(a, b)
	return ok
}
