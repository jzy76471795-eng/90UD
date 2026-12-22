package main

import (
	"net"
	"testing"
	"time"
)

func TestWSSLargesSuppressedOnlyWithAllThreeManagedUDPLeases(t *testing.T) {
	now := time.Now()
	conn := &net.UDPConn{}
	view := remoteView{
		Version: 9, Active: true, guardedUDPRenew: true,
		Transport: pathView{Scope: 75, Epoch: 2, Revision: 1, Mode: "wss"},
		Peers:     []localRoute{{Member: 2}, {Member: 3}, {Member: 4}},
	}
	edge := &edgeClient{
		managedRelayWire: true, pilotLeaseUntil: now.Add(time.Second),
		remote: view, published: view.Version, native: nativeReport{Installed: view.Version}, deadline: now.Add(time.Second),
		udp: &edgeUDP{
			conn: conn, generation: "isolated-fixture", selected: true,
			verified: map[int]time.Time{64: now, 512: now, udpLargeProbeSize: now},
		},
		nodes: map[uint32]*edgeRoute{},
	}
	for _, peer := range view.Peers {
		node := &edgeRoute{Route: peer}
		node.partyWire = partyWireRoute{node: node, revision: 4, mode: partyWireRelayUDP, until: now.Add(time.Second)}
		node.managedUDPLease = managedUDPLease{revision: 4, generation: edge.udp.generation, conn: conn, until: now.Add(time.Second)}
		edge.nodes[peer.Member] = node
	}
	if !edge.allGamePairsUseManagedUDP(view) {
		t.Fatal("all three current managed UDP pair leases should qualify")
	}
	changed := edge.nodes[3]
	changed.partyWire.mode = partyWireRelayWSS
	if edge.allGamePairsUseManagedUDP(view) {
		t.Fatal("a WSS pair lost its full-sized probe because other peers used UDP")
	}
	changed.partyWire.mode = partyWireRelayUDP
	changed.managedUDPLease.until = now
	if edge.allGamePairsUseManagedUDP(view) {
		t.Fatal("a pending renew counted as a currently usable selection")
	}
}
