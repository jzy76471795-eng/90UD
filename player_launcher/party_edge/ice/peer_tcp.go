package partyice

import "net/netip"

// PeerTCP is scoped to one signed pair attempt. The observed addresses
// belong to the two established TLS sessions. The relay chooses the port.
type PeerTCP struct {
	Listener uint32         `json:"listener"`
	Endpoint netip.AddrPort `json:"endpoint"`
	ClientIP netip.Addr     `json:"client_ip"`
}

func (b PeerTCP) Valid(self, peer uint32) bool {
	return self != 0 && peer != 0 && self != peer && (b.Listener == self || b.Listener == peer) &&
		b.Endpoint.Port() >= 49152 && ValidPublicEndpoint(b.Endpoint) &&
		ValidPublicEndpoint(netip.AddrPortFrom(b.ClientIP, 1024)) &&
		b.Endpoint.Addr() != b.ClientIP
}
