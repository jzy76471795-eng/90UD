package partywss

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"os"
	"testing"
	"time"
)

var (
	exampleBind = netip.MustParseAddr("192.0.2.17")
	examplePeer = netip.MustParseAddr("192.0.2.29")
)

func TestAddressApprovalRequiresExactLiteralBindingAndDialPort(t *testing.T) {
	approved := NetworkApproval{ListenIP: exampleBind, AcceptFrom: examplePeer,
		DialPeer: netip.AddrPortFrom(examplePeer, 4443)}
	bind, remote, err := listenerAddresses("192.0.2.17:0", approved)
	if err != nil || bind != netip.AddrPortFrom(exampleBind, 0) || remote != examplePeer {
		t.Fatal("exact test binding did not match")
	}
	for _, invalid := range []string{"", "192.0.2.18:0", "0.0.0.0:0", "localhost:0", "[::ffff:c000:211]:0"} {
		if _, _, err := listenerAddresses(invalid, approved); !errors.Is(err, ErrEndpointNotApproved) {
			t.Fatal("incorrect or implicit binding accepted")
		}
	}
	for _, invalid := range []NetworkApproval{
		{ListenIP: exampleBind},
		{AcceptFrom: examplePeer},
		{ListenIP: exampleBind, AcceptFrom: netip.MustParseAddr("0.0.0.0")},
		{ListenIP: exampleBind, AcceptFrom: netip.MustParseAddr("ff02::1")},
	} {
		if _, _, err := listenerAddresses("192.0.2.17:0", invalid); !errors.Is(err, ErrEndpointNotApproved) {
			t.Fatal("partial or wildcard authorization accepted")
		}
	}
	if _, _, err := listenerAddresses("192.0.2.17:0", NetworkApproval{}); !errors.Is(err, ErrNotLoopback) {
		t.Fatal("non-loopback listener accepted without explicit authorization")
	}
	if got, err := dialAddress("192.0.2.29:4443", approved); err != nil || got != approved.DialPeer {
		t.Fatal("exact test address and port did not match")
	}
	for _, invalid := range []string{"192.0.2.29:4444", "192.0.2.30:4443", "192.0.2.29:0",
		"localhost:4443", "127.0.0.1:4443", "[::ffff:c000:21d]:4443"} {
		if _, err := dialAddress(invalid, approved); !errors.Is(err, ErrEndpointNotApproved) {
			t.Fatal("incorrect destination accepted")
		}
	}
	dial := onlyDialPeer(approved.DialPeer)
	if c, err := dial(context.Background(), "tcp", "192.0.2.30:4443"); c != nil || !errors.Is(err, ErrEndpointNotApproved) {
		t.Fatal("dialer did not reject substituted address before I/O")
	}
}

type recordedConn struct {
	net.Conn
	address net.Addr
	closed  bool
}

func (c *recordedConn) RemoteAddr() net.Addr { return c.address }
func (c *recordedConn) Close() error {
	c.closed = true
	return nil
}

type fixtureListener struct {
	net.Listener
	conns []*recordedConn
}

func (l *fixtureListener) Accept() (net.Conn, error) {
	if len(l.conns) == 0 {
		return nil, net.ErrClosed
	}
	c := l.conns[0]
	l.conns = l.conns[1:]
	return c, nil
}

func TestUnapprovedRemoteIsClosedBeforeTLS(t *testing.T) {
	makeConn := func(address netip.Addr) *recordedConn {
		return &recordedConn{address: net.TCPAddrFromAddrPort(netip.AddrPortFrom(address, 4444))}
	}
	wrong := makeConn(exampleBind)
	right := makeConn(examplePeer)
	filter := remoteListener{&fixtureListener{conns: []*recordedConn{wrong, right}}, examplePeer}
	got, err := filter.Accept()
	if err != nil || got != right || !wrong.closed || right.closed {
		t.Fatal("listener passed an unapproved source to TLS")
	}

	defaultFilter := remoteListener{&fixtureListener{conns: []*recordedConn{right}}, netip.Addr{}}
	got, err = defaultFilter.Accept()
	if got != nil || !errors.Is(err, net.ErrClosed) || !right.closed {
		t.Fatal("default listener admitted a non-loopback source")
	}
}

func privateLocalIPv4(t *testing.T) netip.Addr {
	t.Helper()
	if os.Getenv("DIRECT_WSS_TEST_PRIVATE") != "1" {
		t.Skip("local private-interface fixture requires explicit test opt-in")
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Skip("local interface enumeration unavailable")
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			prefix, err := netip.ParsePrefix(address.String())
			if err == nil && prefix.Addr().Is4() && prefix.Addr().IsPrivate() && usableEndpointIP(prefix.Addr()) {
				return prefix.Addr()
			}
		}
	}
	t.Skip("no usable private IPv4 on an existing local interface")
	return netip.Addr{}
}

func TestExplicitPrivateInterfaceEndToEnd(t *testing.T) {
	ip := privateLocalIPv4(t)
	a, b := testConfigs(t)
	b.Network = NetworkApproval{ListenIP: ip, AcceptFrom: ip}
	listener, err := Listen(b, netip.AddrPortFrom(ip, 0).String())
	if err != nil {
		t.Fatal("could not bind approved local interface")
	}
	t.Cleanup(listener.Close)
	endpoint, err := url.Parse(listener.URL())
	if err != nil {
		t.Fatal("local test listener did not supply a usable endpoint")
	}
	target, ok := numericAddress(endpoint.Host)
	if !ok || target.Addr() != ip || target.Port() == 0 {
		t.Fatal("listener did not use exact approved interface")
	}
	a.Network.DialPeer = target
	client, server := testPair(t, a, listener)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, flow := range []struct {
		sender, receiver *Conn
		message          []byte
	}{
		{client, server, []byte{1, 2, 3, 4, 5, 6, 7, 8}},
		{server, client, bytes.Repeat([]byte{3}, MaxNative)},
	} {
		if err := flow.sender.Send(flow.message); err != nil {
			t.Fatal("approved interface send failed")
		}
		got, err := flow.receiver.Receive(ctx)
		if err != nil || !bytes.Equal(got, flow.message) {
			t.Fatal("approved interface did not preserve data boundary")
		}
	}
}
