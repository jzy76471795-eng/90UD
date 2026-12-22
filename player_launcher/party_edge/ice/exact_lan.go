package partyice

import (
	"errors"
	"net"
	"net/netip"
)

type LANPair struct {
	Local netip.AddrPort `json:"local"`
	Peer  netip.AddrPort `json:"peer"`
}

func ValidLANEndpoint(a netip.AddrPort) bool {
	ip := a.Addr()
	return a.IsValid() && ip.Is4() && ip.Zone() == "" && ip.IsPrivate() &&
		!ip.IsMulticast() && a.Port() >= 1024
}

func (p LANPair) Valid() bool {
	return p.Local != p.Peer && ValidLANEndpoint(p.Local) && ValidLANEndpoint(p.Peer)
}

// The kernel filters the remote UDP tuple. Pion's network layer can neither
// write to nor admit a peer-reflexive address outside the authenticated pair.
type exactLANConn struct {
	net.Conn
	remote netip.AddrPort
}

func dialExactLAN(p LANPair) (*exactLANConn, error) {
	if !p.Valid() {
		return nil, ErrInvalidConfig
	}
	conn, err := net.DialUDP("udp4", net.UDPAddrFromAddrPort(p.Local), net.UDPAddrFromAddrPort(p.Peer))
	if err != nil {
		return nil, errors.New("cannot bind approved LAN UDP endpoint")
	}
	return &exactLANConn{Conn: conn, remote: p.Peer}, nil
}

func (s *exactLANConn) ReadFrom(buffer []byte) (int, net.Addr, error) {
	n, err := s.Conn.Read(buffer)
	if err != nil {
		return n, nil, err
	}
	return n, net.UDPAddrFromAddrPort(s.remote), nil
}

func (s *exactLANConn) WriteTo(buffer []byte, addr net.Addr) (int, error) {
	udp, ok := addr.(*net.UDPAddr)
	if !ok || udp.AddrPort().Addr().Unmap() != s.remote.Addr() || udp.AddrPort().Port() != s.remote.Port() {
		return 0, ErrUnexpectedPeer
	}
	return s.Conn.Write(buffer)
}
