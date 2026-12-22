package partywss

import (
	"context"
	"net"
	"net/netip"
)

// NetworkApproval is an explicit address policy from authenticated rendezvous.
// Zero values keep the relevant operation loopback-only. A non-loopback
// listener needs both ListenIP and AcceptFrom, and its caller must still name
// the exact binding. A non-loopback dial needs the exact DialPeer IP and port.
type NetworkApproval struct {
	ListenIP   netip.Addr
	AcceptFrom netip.Addr
	DialPeer   netip.AddrPort
	// If either tuple is provided, both sides must use the approved LAN
	// addresses and ports. Never retry a bind on a wildcard or ephemeral port.
	ExactLocal netip.AddrPort
	ExactPeer  netip.AddrPort
}

func (a NetworkApproval) validExactPair() bool {
	if a.ExactLocal == (netip.AddrPort{}) && a.ExactPeer == (netip.AddrPort{}) {
		return true
	}
	for _, ep := range []netip.AddrPort{a.ExactLocal, a.ExactPeer} {
		if !ep.Addr().Is4() || !ep.Addr().IsPrivate() || ep.Port() < 1024 {
			return false
		}
	}
	return a.ExactLocal != a.ExactPeer && a.ListenIP == a.ExactLocal.Addr() &&
		a.AcceptFrom == a.ExactPeer.Addr() && a.DialPeer == a.ExactPeer
}

func usableEndpointIP(ip netip.Addr) bool {
	return ip.IsValid() && ip.Zone() == "" && !ip.Is4In6() &&
		(ip.IsLoopback() || ip.IsGlobalUnicast())
}

func numericAddress(address string) (netip.AddrPort, bool) {
	endpoint, err := netip.ParseAddrPort(address)
	return endpoint, err == nil && usableEndpointIP(endpoint.Addr())
}

func listenerAddresses(address string, approval NetworkApproval) (netip.AddrPort, netip.Addr, error) {
	optedIn := approval.ListenIP.IsValid() || approval.AcceptFrom.IsValid()
	if !optedIn && address == "" {
		address = "127.0.0.1:0"
	}
	bind, ok := numericAddress(address)
	if !approval.validExactPair() || approval.ExactLocal.IsValid() && bind != approval.ExactLocal {
		return netip.AddrPort{}, netip.Addr{}, ErrEndpointNotApproved
	}
	if !optedIn {
		if !ok || !bind.Addr().IsLoopback() {
			return netip.AddrPort{}, netip.Addr{}, ErrNotLoopback
		}
		return bind, netip.Addr{}, nil
	}
	if !ok || !usableEndpointIP(approval.ListenIP) || !usableEndpointIP(approval.AcceptFrom) ||
		bind.Addr() != approval.ListenIP || approval.ListenIP.Is4() != approval.AcceptFrom.Is4() {
		return netip.AddrPort{}, netip.Addr{}, ErrEndpointNotApproved
	}
	return bind, approval.AcceptFrom, nil
}

func dialAddress(address string, approval NetworkApproval) (netip.AddrPort, error) {
	if !approval.validExactPair() {
		return netip.AddrPort{}, ErrEndpointNotApproved
	}
	endpoint, ok := numericAddress(address)
	if !approval.DialPeer.IsValid() {
		if !ok || endpoint.Port() == 0 || !endpoint.Addr().IsLoopback() {
			return netip.AddrPort{}, ErrNotLoopback
		}
		return endpoint, nil
	}
	if !ok || endpoint.Port() == 0 || endpoint != approval.DialPeer {
		return netip.AddrPort{}, ErrEndpointNotApproved
	}
	return endpoint, nil
}

func acceptedRemote(address net.Addr, approved netip.Addr) bool {
	tcp, ok := address.(*net.TCPAddr)
	if !ok {
		return false
	}
	actual := tcp.AddrPort().Addr().Unmap()
	if !usableEndpointIP(actual) {
		return false
	}
	if approved.IsValid() {
		return actual == approved
	}
	return actual.IsLoopback()
}

type remoteListener struct {
	net.Listener
	approved netip.Addr
}

func (l remoteListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if acceptedRemote(conn.RemoteAddr(), l.approved) {
			return conn, nil
		}
		_ = conn.Close()
	}
}

func tcpFamily(ip netip.Addr) string {
	if ip.Is4() {
		return "tcp4"
	}
	return "tcp6"
}

func onlyDialPeer(target netip.AddrPort) func(context.Context, string, string) (net.Conn, error) {
	return dialPeerFrom(target, netip.AddrPort{})
}

func dialPeerFrom(target, local netip.AddrPort) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, requested string) (net.Conn, error) {
		if actual, ok := numericAddress(requested); !ok || actual != target {
			return nil, ErrEndpointNotApproved
		}
		var dialer net.Dialer
		if local.IsValid() {
			dialer.LocalAddr = net.TCPAddrFromAddrPort(local)
		}
		conn, err := dialer.DialContext(ctx, tcpFamily(target.Addr()), target.String())
		if err != nil {
			return nil, err
		}
		peer, ok := conn.RemoteAddr().(*net.TCPAddr)
		if !ok || netip.AddrPortFrom(peer.AddrPort().Addr().Unmap(), peer.AddrPort().Port()) != target ||
			local.IsValid() && !matchesTuple(conn.LocalAddr(), local) {
			_ = conn.Close()
			return nil, ErrEndpointNotApproved
		}
		return conn, nil
	}
}

func matchesTuple(addr net.Addr, expected netip.AddrPort) bool {
	tcp, ok := addr.(*net.TCPAddr)
	return ok && tcp.AddrPort().Addr().Unmap() == expected.Addr() && tcp.AddrPort().Port() == expected.Port()
}

type tupleListener struct {
	net.Listener
	local, peer netip.AddrPort
}

func (l tupleListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if matchesTuple(conn.LocalAddr(), l.local) && matchesTuple(conn.RemoteAddr(), l.peer) {
			return conn, nil
		}
		_ = conn.Close()
	}
}
