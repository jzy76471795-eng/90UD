package main

import (
	"errors"
	"io"
	"net/netip"
	"os"

	"partyice"
)

const (
	directLANHeader  = "X-Relay-Direct-LAN"
	directLANProfile = "exact-lan-v2"
)

func loadExactLAN(raw []byte) (map[uint32]netip.AddrPort, error) {
	invalid := errors.New("invalid exact LAN pilot policy")
	var policy struct {
		Peers []struct {
			Account  uint32         `json:"account"`
			Endpoint netip.AddrPort `json:"endpoint"`
		} `json:"peers"`
	}
	if len(raw) > 1024 || strictJSON(raw, &policy) != nil || len(policy.Peers) != 2 {
		return nil, invalid
	}
	approved := make(map[uint32]netip.AddrPort, 2)
	endpoints := make(map[netip.AddrPort]bool, 2)
	for _, peer := range policy.Peers {
		if peer.Account == 0 || approved[peer.Account].IsValid() || endpoints[peer.Endpoint] ||
			!partyice.ValidLANEndpoint(peer.Endpoint) {
			return nil, invalid
		}
		endpoints[peer.Endpoint] = true
		approved[peer.Account] = peer.Endpoint
	}
	return approved, nil
}

func readExactLAN(path string) (map[uint32]netip.AddrPort, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("exact LAN pilot policy unavailable")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 1025))
	if err != nil {
		return nil, errors.New("exact LAN pilot policy unavailable")
	}
	return loadExactLAN(raw)
}

func (c *directController) exactLANSource(account uint32, remote string) (netip.Addr, bool) {
	endpoint, ok := c.lanEndpoints[account]
	ingress := directTransportIP(remote)
	if !ok || !ingress.Is4() || !ingress.IsGlobalUnicast() {
		return netip.Addr{}, false
	}
	// A private relay sees the interface itself. A hosted relay sees the
	// external address, which must match the other approved member's ingress.
	return endpoint.Addr(), !ingress.IsPrivate() || ingress == endpoint.Addr()
}

// Called only after both members passed the same authority view and native
// installed checks. Each address was fixed by a per-account exact policy.
func (c *directController) exactLANPair(s, peer *relaySession) (partyice.LANPair, bool) {
	if !s.directLAN || !peer.directLAN {
		return partyice.LANPair{}, false
	}
	local, remote := c.lanEndpoints[s.owner.Account], c.lanEndpoints[peer.owner.Account]
	pair := partyice.LANPair{Local: local, Peer: remote}
	if !pair.Valid() || local.Addr() != s.directSource || remote.Addr() != peer.directSource {
		return partyice.LANPair{}, false
	}
	private := local.Addr() == s.directIngress && remote.Addr() == peer.directIngress
	shared := s.directIngress == peer.directIngress && s.directIngress.Is4() &&
		s.directIngress.IsGlobalUnicast() && !s.directIngress.IsPrivate()
	if !private && !shared {
		return partyice.LANPair{}, false
	}
	return pair, true
}
