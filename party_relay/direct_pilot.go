package main

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
)

const maxDirectPilotAccounts = 8

func directPilotAccountList(data []byte) (map[uint32]bool, error) {
	invalid := errors.New("direct pilot account list is invalid")
	var input struct {
		Accounts []uint32 `json:"accounts"`
	}
	if len(data) > 1024 || strictJSON(data, &input) != nil || len(input.Accounts) < 2 ||
		len(input.Accounts) > maxDirectPilotAccounts {
		return nil, invalid
	}
	allowed := make(map[uint32]bool, len(input.Accounts))
	for _, account := range input.Accounts {
		if account == 0 || allowed[account] {
			return nil, invalid
		}
		allowed[account] = true
	}
	return allowed, nil
}

func readDirectPilotAccounts(path string) (map[uint32]bool, error) {
	policy, err := os.Open(path)
	if err != nil {
		return nil, errors.New("direct pilot account list is unavailable")
	}
	defer policy.Close()
	data, err := io.ReadAll(io.LimitReader(policy, 1025))
	if err != nil {
		return nil, errors.New("direct pilot account list is unavailable")
	}
	return directPilotAccountList(data)
}

func (c *directController) candidateSource(account uint32, remote string) (netip.Addr, bool) {
	if c.pilotAccounts == nil {
		return directSocketSource(remote, c.lan)
	}
	if !c.pilotAccounts[account] {
		return netip.Addr{}, false
	}
	if !directTransportIP(remote).IsValid() {
		return netip.Addr{}, false
	}
	// This pilot can verify same-host traffic through an actual loopback ICE
	// round trip. It does not announce or dial a public or LAN address.
	return netip.AddrFrom4([4]byte{127, 0, 0, 1}), true
}

func directTransportIP(remote string) netip.Addr {
	host, port, err := net.SplitHostPort(remote)
	if err != nil || port == "" {
		return netip.Addr{}
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.IsUnspecified() || ip.IsMulticast() {
		return netip.Addr{}
	}
	return ip.Unmap()
}
