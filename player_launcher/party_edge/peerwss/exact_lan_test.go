package partywss

import (
	"errors"
	"net"
	"net/netip"
	"testing"
)

type lanRecordedConn struct {
	*recordedConn
	local net.Addr
}

func (c *lanRecordedConn) LocalAddr() net.Addr { return c.local }

func TestExactLANWSSRejectsUnapprovedTCPPort(t *testing.T) {
	// Synthetic addresses, neither endpoint is contacted.
	local := netip.MustParseAddrPort("10.7.1.3:54001")
	peer := netip.MustParseAddrPort("10.7.1.4:54002")
	policy := NetworkApproval{ExactLocal: local, ExactPeer: peer, ListenIP: local.Addr(), AcceptFrom: peer.Addr(), DialPeer: peer}
	if !policy.validExactPair() {
		t.Fatal("complete approved pair rejected")
	}
	if _, _, err := listenerAddresses("10.7.1.3:54003", policy); !errors.Is(err, ErrEndpointNotApproved) {
		t.Fatal("listener port was not fenced")
	}
	if _, err := dialAddress("10.7.1.4:54003", policy); !errors.Is(err, ErrEndpointNotApproved) {
		t.Fatal("destination port was not fenced")
	}
	bad := policy
	bad.ExactLocal = netip.AddrPort{}
	if _, err := dialAddress(peer.String(), bad); !errors.Is(err, ErrEndpointNotApproved) {
		t.Fatal("incomplete local binding accepted")
	}
	bad = policy
	bad.DialPeer = local
	if _, err := dialAddress(local.String(), bad); !errors.Is(err, ErrEndpointNotApproved) {
		t.Fatal("inconsistent approved addresses accepted")
	}
	makeRecord := func(remote netip.AddrPort) *recordedConn {
		c := &lanRecordedConn{recordedConn: &recordedConn{}, local: net.TCPAddrFromAddrPort(local)}
		return &recordedConn{Conn: c, address: net.TCPAddrFromAddrPort(remote)}
	}
	wrong := makeRecord(netip.AddrPortFrom(peer.Addr(), 54003))
	right := makeRecord(peer)
	l := tupleListener{&fixtureListener{conns: []*recordedConn{wrong, right}}, local, peer}
	accepted, err := l.Accept()
	if err != nil || accepted != right || !wrong.closed || right.closed {
		t.Fatal("unexpected accepted TCP source port")
	}
}
