package main

import (
	"errors"
	"net"
	"net/netip"

	"partyice"
)

const (
	pilotLANHeader  = "X-Relay-Direct-LAN"
	pilotLANProfile = "exact-lan-v2"
)

type exactLANPilotKey struct{}

func sameLocalNetwork(pair partyice.LANPair, prefixes []net.Addr) bool {
	if !pair.Valid() {
		return false
	}
	for _, raw := range prefixes {
		prefix, err := netip.ParsePrefix(raw.String())
		if err != nil || prefix.Addr() != pair.Local.Addr() || !prefix.Contains(pair.Peer.Addr()) {
			continue
		}
		if prefix.Bits() < 31 {
			network := prefix.Masked().Addr()
			mask := net.CIDRMask(prefix.Bits(), 32)
			top := network.As4()
			for i := range top {
				top[i] |= ^mask[i]
			}
			if pair.Peer.Addr() == network || pair.Peer.Addr() == netip.AddrFrom4(top) {
				continue
			}
		}
		return true
	}
	return false
}

func approvedLANAddress(local net.Addr) netip.Addr {
	host, _, err := net.SplitHostPort(local.String())
	if err != nil {
		return netip.Addr{}
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.Is4() || !ip.IsPrivate() {
		return netip.Addr{}
	}
	return ip
}

func (e *edgeClient) pilotICEConfig(f pilotFence, start pilotReply, attempt [16]byte) (partyice.Config, error) {
	return e.pilotICEConfigOn(f, start, attempt, net.InterfaceAddrs)
}

func (e *edgeClient) pilotICEConfigOn(f pilotFence, start pilotReply, attempt [16]byte, interfaces func() ([]net.Addr, error)) (partyice.Config, error) {
	role := partyice.Controlling
	if e.cfg.Grant.Member > f.node.Route.Member {
		role = partyice.Controlled
	}
	config := partyice.Config{Role: role, Attempt: attempt, LocalMember: e.cfg.Grant.Member, RemoteMember: f.node.Route.Member}
	if e.directLAN || e.autoPeer && start.LAN != nil {
		if start.LAN == nil || !start.LAN.Valid() || start.LAN.Local.Addr() != e.directLANIP {
			return partyice.Config{}, errors.New("invalid exact LAN binding")
		}
		prefixes, err := interfaces()
		if err != nil || !sameLocalNetwork(*start.LAN, prefixes) {
			return partyice.Config{}, errors.New("approved peer is outside the local interface subnet")
		}
		config.Mode = partyice.LAN
		config.ExactLAN = *start.LAN
		config.AllowRemoteIP = func(ip netip.Addr) bool { return ip == config.ExactLAN.Peer.Addr() }
	} else {
		if start.LAN != nil {
			return partyice.Config{}, errors.New("unnegotiated exact LAN binding")
		}
		config.Mode = partyice.Loopback
		loopback := netip.AddrFrom4([4]byte{127, 0, 0, 1})
		config.AllowRemoteIP = func(ip netip.Addr) bool { return ip == loopback }
	}
	return config, nil
}
