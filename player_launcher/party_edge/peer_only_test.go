package main

import (
	"testing"
	"time"
)

func TestPeerOnlyFences(t *testing.T) {
	e, ctx, failures := nativeEdgeFixture(t)
	e.cfg.peerOnly = true
	e.managedRelayWire = true
	view := peerView(1)
	if err := e.installRemote(ctx, view, failures); err != nil {
		t.Fatal(err)
	}
	native := e.native
	native.Installed = 1
	e.nativeExchange(native)
	n := e.nodes[2]
	if n == nil {
		t.Fatal("fixture not bound")
	}
	for _, rev := range []uint64{0, 1} {
		h := Header{Kind: 1, Source: 2, Target: e.cfg.Grant.Member, Scope: n.Route.Scope, Epoch: n.Route.Epoch, PairRevision: rev}
		e.mu.RLock()
		if e.legacyPartyWireLocked(h) || e.receiverPartyWireLocked(h, false) || e.receiverPartyWireLocked(h, true) {
			e.mu.RUnlock()
			t.Fatal("relay receive permitted")
		}
		e.mu.RUnlock()
	}
	for _, mode := range []partyWireMode{partyWireRelayWSS, partyWireRelayUDP} {
		route := partyWireRoute{node: n, revision: 1, mode: mode, until: time.Now().Add(time.Second), out: make(chan Packet, 1)}
		if e.canQueueManagedRelay(route) || e.installPartyWire(route) {
			t.Fatal("relay selected")
		}
	}
	for i, mode := range []partyWireMode{partyWireDirectUDP, partyWireDirectWSS} {
		if !e.installPartyWire(partyWireRoute{node: n, revision: uint64(i + 1), mode: mode, until: time.Now().Add(time.Second), out: make(chan Packet, 1)}) {
			t.Fatal("direct blocked")
		}
	}
}
func TestPeerOnlyFinalModes(t *testing.T) {
	for _, m := range []string{"unavailable", "incompatible", "legacy", "legacy-relay", "relay", "relay_udp"} {
		if !peerTerminal(m) {
			t.Fatal(m)
		}
	}
	for _, m := range []string{"probing", "probing_wss", "direct", "direct_wss"} {
		if peerTerminal(m) {
			t.Fatal(m)
		}
	}
}
