package partyice

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestExactLANKernelRejectsThirdPortOnSameNIC(t *testing.T) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal("interface inventory unavailable")
	}
	ip := netip.Addr{}
	for _, a := range addresses {
		p, e := netip.ParsePrefix(a.String())
		if e == nil && p.Addr().Is4() && p.Addr().IsPrivate() {
			ip = p.Addr()
			break
		}
	}
	if !ip.IsValid() {
		t.Skip("no private IPv4 interface")
	}
	bind := func() *net.UDPConn {
		t.Helper()
		c, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
		if err != nil {
			t.Fatal("private socket fixture unavailable")
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	fakeLocal, peer, third := bind(), bind(), bind()
	local := fakeLocal.LocalAddr().(*net.UDPAddr).AddrPort()
	remote := peer.LocalAddr().(*net.UDPAddr).AddrPort()
	_ = fakeLocal.Close()
	socket, err := dialExactLAN(LANPair{Local: local, Peer: remote})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	if n, e := socket.WriteTo([]byte("third"), third.LocalAddr()); n != 0 || !errors.Is(e, ErrUnexpectedPeer) {
		t.Fatal("third port accepted by local send guard")
	}
	if _, err = third.WriteToUDPAddrPort([]byte("unapproved"), local); err != nil {
		t.Fatal("third fixture write failed")
	}
	original := []byte("approved")
	if _, err = peer.WriteToUDPAddrPort(original, local); err != nil {
		t.Fatal("approved fixture write failed")
	}
	_ = socket.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	var got [32]byte
	n, from, err := socket.ReadFrom(got[:])
	if err != nil || !bytes.Equal(got[:n], original) || from.(*net.UDPAddr).AddrPort() != remote {
		t.Fatal("third port entered the connected socket")
	}
}
