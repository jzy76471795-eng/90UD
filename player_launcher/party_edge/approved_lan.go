package main

import "net"

const lanRankHeader = "X-Relay-Approved-LAN-Rank"
const lanRankProfile = "paired-lan6-v1"
const lanPreparation = "approved-lan"
const lan6RetryHeader = "X-Relay-Approved-LAN-Retry"
const lan6RetryProfile = "paired6-v1"

// IPv6 may be unavailable on the new attempt. Only return to the exact
// LAN WSS offer of this same binding, with the normal NIC and subnet guard.
func (e *edgeClient) approvedLANAfter6(start, last, next pilotReply) bool {
	if !e.lan6Retry || !e.cfg.peerOnly || !e.autoPeer || e.directLAN || start.Check6 == nil || start.LAN != nil ||
		!start.Check6.ok(e.cfg.local6) || start.WAN != nil || next.Mode != "probing_wss" || next.Internet != nil ||
		next.LAN == nil || next.Peer != start.Peer || next.Scope != start.Scope || next.Epoch != start.Epoch ||
		next.Revision <= start.Revision || last.LAN != nil && !samePilotLANBinding(last, next) ||
		next.LAN.Local.Addr() != e.directLANIP {
		return false
	}
	prefixes, err := net.InterfaceAddrs()
	return err == nil && sameLocalNetwork(*next.LAN, prefixes)
}
