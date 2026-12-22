package main

import (
	"bytes"
	"net"
	"testing"
	"time"
)

func TestManagedEdgeAcceptsOnlyCurrentRelayCarrierAndRevision(t *testing.T) {
	edge, ctx, failures := nativeEdgeFixture(t)
	loopback := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	game, err := net.ListenUDP("udp4", loopback)
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	relay, err := net.ListenUDP("udp4", loopback)
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	uplink, err := net.DialUDP("udp4", nil, relay.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer uplink.Close()
	edge.native.Port = uint16(game.LocalAddr().(*net.UDPAddr).Port)
	edge.control = newControlQueue(&Budget{limit: controlQueueBytes})
	edge.managedRelayWire = true
	edge.up = newCodec(make([]byte, 32), "uplink", 1, 1, 1200, &Budget{limit: 512 * 1024})
	serverReceive := newCodec(make([]byte, 32), "uplink", 1, 1, 1200, &Budget{limit: 512 * 1024})
	serverSend := newCodec(make([]byte, 32), "fixture", 1, 1, 512, &Budget{limit: 512 * 1024})
	view := peerView(1)
	view.Transport.Mode = "wss"
	if err := edge.installRemote(ctx, view, failures); err != nil {
		t.Fatal(err)
	}
	native := edge.native
	native.Installed = 1
	edge.nativeExchange(native)
	n := edge.nodes[2]
	port := n.Conn.LocalAddr().(*net.UDPAddr)
	now := time.Now()
	edge.udp = &edgeUDP{conn: uplink, generation: "proof", selected: true, selectedAt: now, verified: map[int]time.Time{
		64: now, 512: now, 8192: now,
	}}
	old := partyWireRoute{node: n, revision: 1, mode: partyWireRelayWSS, until: now.Add(time.Second)}
	if !edge.installPartyWire(old) {
		t.Fatal("managed WSS could not attach to the game socket")
	}
	fallback := partyWireRoute{node: n, revision: 2, mode: partyWireRelayUDP, until: old.until}
	if !edge.installPartyWire(fallback) {
		t.Fatal("managed UDP did not accept a newer route")
	}
	sendFromRelay := func(revision uint64, useUDP bool, payload []byte) {
		t.Helper()
		frames, err := serverSend.encodeManagedTransport(2, 1, 9, 1, revision, payload)
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range frames {
			if err := edge.acceptFrame(frame, useUDP); err != nil {
				t.Fatal(err)
			}
		}
	}
	sendFromRelay(1, true, []byte("stale"))
	sendFromRelay(2, false, []byte("wrong carrier"))
	data := bytes.Repeat([]byte{7}, maxNative)
	sendFromRelay(2, true, data)
	if err := game.SetReadDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, maxNative+1)
	size, peer, err := game.ReadFromUDP(buffer)
	if err != nil || peer.Port != port.Port || !bytes.Equal(buffer[:size], data) {
		t.Fatal("edge delivered late traffic, changed port, or corrupted P2P payload")
	}

	go func() { _ = edge.writer(ctx) }()
	if _, err := game.WriteToUDP(data, port); err != nil {
		t.Fatal(err)
	}
	if err := relay.SetReadDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	for {
		size, _, err := relay.ReadFromUDP(buffer)
		if err != nil {
			t.Fatal(err)
		}
		_, body, err := serverReceive.decodeTransportProfile(buffer[:size], time.Now(), false, true, func(h Header) bool {
			return h.PairRevision == 2 && h.Source == 1 && h.Target == 2
		})
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			if !bytes.Equal(body, data) {
				t.Fatal("authenticated managed UDP changed the outbound game packet")
			}
			break
		}
	}
}
