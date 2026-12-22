package main

import (
	"net"
	"net/netip"
	"partyice"
	"testing"
)

func TestExactLANLauncherDefaultAndOtherNICRejected(t *testing.T) {
	edge := &edgeClient{cfg: edgeStartup{Grant: sessionGrant{Member: 1}}}
	fence := pilotFence{node: &edgeRoute{Route: localRoute{Member: 2}}}
	attempt := [16]byte{7}
	pair := partyice.LANPair{Local: netip.MustParseAddrPort("10.17.0.2:50001"), Peer: netip.MustParseAddrPort("10.17.0.3:50002")}
	if _, err := edge.pilotICEConfig(fence, pilotReply{LAN: &pair}, attempt); err == nil {
		t.Fatal("default build accepted a LAN address")
	}
	cfg, err := edge.pilotICEConfig(fence, pilotReply{}, attempt)
	if err != nil || cfg.Mode != partyice.Loopback || cfg.AllowRemoteIP(pair.Peer.Addr()) {
		t.Fatal("existing same-host behavior changed")
	}
	edge.directLAN = true
	edge.directLANIP = netip.MustParseAddr("10.99.0.9")
	if _, err := edge.pilotICEConfig(fence, pilotReply{LAN: &pair}, attempt); err == nil {
		t.Fatal("different local NIC could be selected")
	}
	edge.directLANIP = pair.Local.Addr()
	interfaces := func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.IP(pair.Local.Addr().AsSlice()), Mask: net.CIDRMask(24, 32)}}, nil
	}
	cfg, err = edge.pilotICEConfigOn(fence, pilotReply{LAN: &pair}, attempt, interfaces)
	if err != nil || cfg.Mode != partyice.LAN || cfg.ExactLAN != pair || !cfg.AllowRemoteIP(pair.Peer.Addr()) ||
		cfg.AllowRemoteIP(netip.MustParseAddr("10.17.0.4")) {
		t.Fatal("candidate did not stick to the two authorized LAN endpoints")
	}
	for _, bad := range []string{"10.17.1.1:50002", "10.17.0.255:50002", "10.17.0.0:50002"} {
		pair.Peer = netip.MustParseAddrPort(bad)
		if _, err := edge.pilotICEConfigOn(fence, pilotReply{LAN: &pair}, attempt, interfaces); err == nil {
			t.Fatal("off-subnet, broadcast or network address was accepted")
		}
	}
}
