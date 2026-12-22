package partyice

import (
	"net"
	"net/netip"
	"testing"
)

func TestHairpinConfigIsolation(t *testing.T) {
	s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ip := netip.AddrFrom4([4]byte{9, 9, 9, 9})
	pair := PublicPair{Local: netip.AddrPortFrom(ip, 42001), Peer: netip.AddrPortFrom(ip, 42002)}
	if pair.Valid() || !pair.ValidHairpin() {
		t.Fatal("legacy boundary")
	}
	c := Config{Mode: Public, Role: Controlling, Attempt: [16]byte{1}, LocalMember: 1, RemoteMember: 2, MappedPair: pair, MappedSocket: s, AllowRemoteIP: func(i netip.Addr) bool { return i == ip }}
	if _, err := normalizeConfig(c); err == nil {
		t.Fatal("missing opt-in")
	}
	c.VerifiedHairpin = true
	if _, err := normalizeConfig(c); err != nil {
		t.Fatal(err)
	}
	for _, addr := range []netip.AddrPort{pair.Local, netip.AddrPortFrom(ip, 100), netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 1, 1, 1}), 45000)} {
		c.MappedPair.Peer = addr
		if _, err := normalizeConfig(c); err == nil {
			t.Fatal("invalid tuple")
		}
	}
	c.MappedPair = pair
	c.MappedSocket = nil
	if _, err := normalizeConfig(c); err == nil {
		t.Fatal("missing socket")
	}
}
