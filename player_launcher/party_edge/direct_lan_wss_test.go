package main

import (
	"net/netip"
	"partyice"
	"testing"
)

func TestExactLANWSSBindsAllReplies(t *testing.T) {
	a := netip.MustParseAddrPort("10.8.1.3:52521")
	b := netip.MustParseAddrPort("10.8.1.4:52522")
	first := pilotReply{LAN: &partyice.LANPair{Local: a, Peer: b}, Attempt: "fixture", WSSBindingRevision: 4}
	r := first
	if !samePilotWSSAttempt(first, r) {
		t.Fatal("matching exact WSS pair rejected")
	}
	r.LAN = &partyice.LANPair{Local: b, Peer: a}
	if samePilotWSSAttempt(first, r) {
		t.Fatal("changed LAN pair during WSS phase")
	}
	r.LAN = nil
	if samePilotWSSAttempt(first, r) {
		t.Fatal("LAN binding removed during WSS phase")
	}
}
