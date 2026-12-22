package main

import (
	"bytes"
	"net"
	"testing"
	"time"
)

func TestPartyWireStableNativePortsAndPairIsolation(t *testing.T) {
	edge, ctx, failures := nativeEdgeFixture(t)
	game, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	edge.native.Port = uint16(game.LocalAddr().(*net.UDPAddr).Port)
	view := peerView(1)
	for _, peer := range []localRoute{
		{Member: 3, Actor: 30, Key: 333, IP: "198.18.0.3", Port: 20003, Scope: 9, Epoch: 1},
		{Member: 4, Actor: 40, Key: 444, IP: "198.18.0.4", Port: 20004, Scope: 9, Epoch: 1},
	} {
		view.Peers = append(view.Peers, peer)
	}
	if err := edge.installRemote(ctx, view, failures); err != nil {
		t.Fatal(err)
	}
	native := edge.native
	native.Installed = 1
	edge.nativeExchange(native)

	ab := edge.nodes[2]
	ac := edge.nodes[3]
	ad := edge.nodes[4]
	end := time.Now().Add(time.Second)
	abUDP := make(chan Packet, 1)
	acWSS := make(chan Packet, 1)
	udp := partyWireRoute{node: ab, revision: 1, mode: partyWireDirectUDP, until: end, out: abUDP}
	wss := partyWireRoute{node: ac, revision: 1, mode: partyWireDirectWSS, until: end, out: acWSS}
	if !edge.installPartyWire(udp) || !edge.installPartyWire(wss) {
		t.Fatal("negotiated peer paths could not be installed")
	}
	if edge.installPartyWire(partyWireRoute{node: ab, revision: 1, mode: partyWireDirectWSS, until: end, out: acWSS}) {
		t.Fatal("same revision mutated its carrier")
	}

	outbound := func(node *edgeRoute, data []byte) {
		t.Helper()
		if _, err := game.WriteToUDP(data, node.Conn.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatal(err)
		}
	}
	next := func(queue <-chan Packet, member uint32, want []byte) Packet {
		t.Helper()
		select {
		case got := <-queue:
			if got.H.Target != member || !bytes.Equal(got.Data, want) {
				t.Fatalf("native datagram did not reach the selected carrier for member %d", member)
			}
			return got
		case <-time.After(300 * time.Millisecond):
			t.Fatal("missing native datagram")
			return Packet{}
		}
	}
	deliver := func(route partyWireRoute, data []byte) {
		t.Helper()
		if err := edge.receivePartyWire(route, Header{
			Kind: 1, Source: route.node.Route.Member, Target: 1, Scope: 9, Epoch: 1,
		}, data); err != nil {
			t.Fatal(err)
		}
	}
	delivered := func(node *edgeRoute, want []byte) {
		t.Helper()
		if err := game.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, maxNative+1)
		n, peer, err := game.ReadFromUDP(got)
		if err != nil || peer.Port != node.Conn.LocalAddr().(*net.UDPAddr).Port || !bytes.Equal(got[:n], want) {
			t.Fatalf("delivery changed packet bytes, peer port or identity: %v", err)
		}
	}
	data := bytes.Repeat([]byte{0x08}, maxNative)
	outbound(ab, data)
	queuedDirect := next(abUDP, 2, data)
	deliver(udp, data)
	delivered(ab, data)
	relayQueue := make(chan Packet, 1)
	relay := partyWireRoute{node: ab, revision: 2, mode: partyWireRelayWSS, until: end, out: relayQueue}
	if !edge.installPartyWire(relay) || edge.installPartyWire(udp) {
		t.Fatal("fallback did not fence its old revision")
	}
	written := 0
	write := func(b []byte) error {
		if !bytes.Equal(b, data) {
			t.Fatalf("managed carrier changed native datagram")
		}
		written++
		return nil
	}
	if err := edge.sendPartyWire(udp, queuedDirect, write); err != nil || written != 0 {
		t.Fatal("old outbound queue escaped")
	}
	deliver(udp, []byte("stale"))
	deliver(relay, data)
	delivered(ab, data)
	outbound(ab, data)
	if err := edge.sendPartyWire(relay, next(relayQueue, 2, data), write); err != nil || written != 1 {
		t.Fatal("fresh fallback datagram was not sent exactly once")
	}
	outbound(ac, data)
	next(acWSS, 3, data)
	deliver(wss, data)
	delivered(ac, data)
	outbound(ad, []byte("legacy"))
	select {
	case <-edge.data.wake:
		p, ok := edge.data.pop()
		if !ok || p.H.Target != 4 || !bytes.Equal(p.Data, []byte("legacy")) {
			t.Fatal("only the legacy peer may use the old relay queue")
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("legacy peer did not keep its relay carrier")
	}
	if edge.nodes[2] != ab || edge.nodes[3] != ac || edge.nodes[4] != ad {
		t.Fatal("carrier changed the game socket layout")
	}
}
