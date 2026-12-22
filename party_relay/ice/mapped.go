package partyice

import (
	"net"
	"net/netip"
)

// PublicPair is issued by the relay only after return-path checks for both
// sockets. Neither player supplies destination addresses for the other.
type PublicPair struct {
	Local netip.AddrPort `json:"local"`
	Peer  netip.AddrPort `json:"peer"`
}

func ValidPublicEndpoint(a netip.AddrPort) bool {
	return a.IsValid() && a.Port() >= 1024 && isPublic(a.Addr())
}
func (p PublicPair) Valid() bool {
	return ValidPublicEndpoint(p.Local) && ValidPublicEndpoint(p.Peer) && p.Local.Addr() != p.Peer.Addr()
}

type PublicOffer struct {
	Challenge string      `json:"challenge"`
	Pair      *PublicPair `json:"pair,omitempty"`
}

// Keep the same socket that completed discovery. The ICE mux sees only
// traffic from the approved tuple and cannot send to any other destination.
type mappedConn struct {
	*net.UDPConn
	peer netip.AddrPort
}

func (c *mappedConn) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		n, a, err := c.ReadFromUDPAddrPort(b)
		if err != nil {
			return 0, nil, err
		}
		if a == c.peer {
			return n, net.UDPAddrFromAddrPort(a), nil
		}
	}
}
func (c *mappedConn) WriteTo(b []byte, a net.Addr) (int, error) {
	remote, ok := a.(*net.UDPAddr)
	if !ok || remote == nil || remote.AddrPort() != c.peer {
		return 0, ErrUnexpectedPeer
	}
	return c.WriteToUDPAddrPort(b, c.peer)
}
func (c Config) bindAddr() netip.AddrPort {
	if c.MappedSocket == nil {
		return netip.AddrPort{}
	}
	a, ok := c.MappedSocket.LocalAddr().(*net.UDPAddr)
	if !ok || a == nil {
		return netip.AddrPort{}
	}
	return a.AddrPort()
}

// ValidHairpin is separate from Valid. It is only for two explicitly opted-in
// clients that proved different external UDP ports on one public IPv4 ingress.
func (p PublicPair) ValidHairpin() bool {
	return ValidPublicEndpoint(p.Local) && ValidPublicEndpoint(p.Peer) && p.Local.Addr() == p.Peer.Addr() && p.Local.Port() != p.Peer.Port()
}
