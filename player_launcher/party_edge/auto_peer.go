package main

import (
	"net"
	"net/netip"
	"partyice"
)

type autoPeerKey struct{}

const peerAutoHeader = "X-Relay-Peer-Auto"
const peerAutoProfile = "signed-route-v1"

func autoIP(a net.Addr) netip.Addr {
	tcp, ok := a.(*net.TCPAddr)
	if !ok || tcp == nil {
		return netip.Addr{}
	}
	return tcp.AddrPort().Addr().Unmap()
}
func autoAddress(a netip.Addr) string {
	if a.Is4() && (a.IsPrivate() || partyice.ValidPublicEndpoint(netip.AddrPortFrom(a, 1024))) {
		return a.String()
	}
	return "dial"
}
func sameInternet(a, b *partyice.PeerTCP) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
func (e *edgeClient) validInternet(r pilotReply, peer uint32) bool {
	if r.Internet == nil {
		return true
	}
	if !e.autoPeer || !e.directWAN || r.LAN != nil || r.WAN != nil || !r.Internet.Valid(e.cfg.Grant.Member, peer) {
		return false
	}
	return r.Internet.Listener != e.cfg.Grant.Member || autoIP(e.conn.NetConn().LocalAddr()) == r.Internet.Endpoint.Addr()
}
