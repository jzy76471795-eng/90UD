package main

import (
	"bytes"
	"context"
	"crypto/rand"
	mrand "math/rand"
	"net"
	"testing"
	"time"

	partypayload "90us.local/direct-party-payload"
	"partyice"
)

func TestPartyWireICEDeliversOpaqueGamePacketsBothWays(t *testing.T) {
	runUDPBridge(t, false, false, false)
}
func TestPeerBundleLiveUDP(t *testing.T)    { runUDPBridge(t, true, false, false) }
func TestPeerCompactLiveUDP(t *testing.T)   { runUDPBridge(t, true, true, false) }
func TestPeerUDPReferenceLive(t *testing.T) { runUDPBridge(t, true, true, true) }
func runUDPBridge(t *testing.T, media, compact, reference bool) {

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var attempt [16]byte
	var key [32]byte
	if _, err := rand.Read(attempt[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}

	type side struct {
		measured *refMeasured
		edge     *edgeClient
		native   *net.UDPConn
		ice      *partyice.Endpoint
		signal   partyice.Signal
		decision partyWireRoute
		out      chan Packet
		codec    *partypayload.Pair
	}
	var sides [2]side
	const mtu = 1200
	for i := range sides {
		p := &sides[i]
		me, peer := uint32(i+1), uint32(2-i)
		edge, edgeCtx, failures := nativeEdgeFixture(t)
		game, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer game.Close()
		edge.cfg.Grant.Member = me
		edge.peerMedia, edge.cfg.peerOnly = media, media
		edge.peerCompact = compact
		edge.peerUDPReference = reference
		if media {
			edge.localMedia = &peerMediaAudit{dir: t.TempDir()}
			t.Cleanup(edge.localMedia.close)
		}
		edge.native.Port = uint16(game.LocalAddr().(*net.UDPAddr).Port)
		view := peerView(1)
		view.Member = me
		view.Peers[0].Member = peer
		if err := edge.installRemote(edgeCtx, view, failures); err != nil {
			t.Fatal(err)
		}
		edge.mu.RLock()
		native := edge.native
		edge.mu.RUnlock()
		native.Installed = 1
		edge.nativeExchange(native)

		role := partyice.Controlling
		if i == 1 {
			role = partyice.Controlled
		}
		ice, err := partyice.New(partyice.Config{
			Mode: partyice.Loopback, Role: role, Attempt: attempt,
			LocalMember: me, RemoteMember: peer,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer ice.Close()
		signal, err := ice.Gather(ctx)
		if err != nil {
			t.Fatal(err)
		}
		frames, err := partypayload.New(key, partypayload.Route{
			Local: me, Peer: peer, Scope: 9, Epoch: 1, Revision: 1,
		}, mtu)
		if err != nil {
			t.Fatal(err)
		}
		out := make(chan Packet, 8)
		p.edge, p.native, p.ice, p.signal, p.out, p.codec = edge, game, ice, signal, out, frames
		p.decision = partyWireRoute{peerMedia: media, peerCompact: compact, peerUDPReference: reference, node: edge.nodes[peer], revision: 1, mode: partyWireDirectUDP, out: out}
	}

	bridge := make(chan error, len(sides))
	connected := make(chan error, len(sides))
	startIO := make(chan struct{})
	for i := range sides {
		go func(p *side, signal partyice.Signal) {
			socket, err := p.ice.Connect(ctx, signal)
			if reference && err == nil {
				p.measured = &refMeasured{Conn: socket}
				socket = p.measured
			}
			connected <- err
			if err != nil {
				bridge <- err
				return
			}
			select {
			case <-startIO:
				bridge <- p.edge.runPartyUDP(ctx, socket, p.decision, p.out, p.codec, mtu)
			case <-ctx.Done():
				bridge <- ctx.Err()
			}
		}(&sides[i], sides[1-i].signal)
	}
	for range sides {
		if err := <-connected; err != nil {
			t.Fatal(err)
		}
	}
	for i := range sides {
		p := &sides[i]
		p.edge.mu.Lock()
		p.edge.deadline = time.Now().Add(750 * time.Millisecond)
		p.edge.nativeAt = time.Now()
		p.edge.mu.Unlock()
		p.decision.until = time.Now().Add(time.Second)
		if !p.edge.installPartyWire(p.decision) {
			t.Fatal("committed direct carrier could not be installed")
		}
	}
	if media {
		seedTownTwins(sides[0].edge, sides[0].decision, sides[0].out)
	}
	close(startIO)
	if media {
		verifyTownTwins(t, sides[1].native)
	}

	for k, size := range []int{8, 8192, 512, 512, 512, 512, 513, 513, 2048, 2048, 1757, 1757, 2289, 2289, 3049, 3049} {
		i := k % 2
		source, target := &sides[i], &sides[1-i]
		body := bytes.Repeat([]byte{byte(i + 3)}, size)
		if size == 1757 || size == 2289 || size == 3049 {
			body = syntheticEventPacket(123456, (size-9)/38)
		}
		if _, err := source.native.WriteToUDP(body, source.decision.node.Conn.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatal(err)
		}
		if err := target.native.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		buffer := make([]byte, maxNative+1)
		n, addr, err := target.native.ReadFromUDP(buffer)
		if err != nil {
			select {
			case failure := <-bridge:
				t.Fatalf("party carrier worker stopped: %v", failure)
			default:
				t.Fatalf("direct native datagram missing: %v", err)
			}
		}
		wantPort := target.decision.node.Conn.LocalAddr().(*net.UDPAddr).Port
		if !bytes.Equal(body, buffer[:n]) || addr.Port != wantPort {
			t.Fatal("ICE changed datagram bytes, boundaries or the game-facing peer port")
		}
		if _, ok := source.edge.data.pop(); ok {
			t.Fatal("direct datagram also entered the formal relay queue")
		}
	}
	if media {
		checkBundleStats(t, sides[0].edge, sides[1].edge, 0)
	}

	if reference {
		src, dst := &sides[0], &sides[1]
		before, back := src.measured.wire.Load(), dst.measured.wire.Load()
		opaque := make([]byte, 1024)
		mrand.New(mrand.NewSource(287)).Read(opaque)
		opaque[0] = udpHaveToken
		if packPeerCompact(partyWireDirectUDP, opaque) != nil {
			t.Fatal("fixture must remain raw")
		}
		for i := 0; i < 6; i++ {
			if _, err := src.native.WriteToUDP(opaque, src.decision.node.Conn.LocalAddr().(*net.UDPAddr)); err != nil {
				t.Fatal(err)
			}
			_ = dst.native.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
			data := make([]byte, 2048)
			n, _, err := dst.native.ReadFromUDP(data)
			if err != nil || !bytes.Equal(data[:n], opaque) {
				t.Fatal("actual ICE data missing")
			}
			if i == 2 {
				limit := time.Now().Add(120 * time.Millisecond)
				for dst.measured.wire.Load() == back && time.Now().Before(limit) {
					time.Sleep(time.Millisecond)
				}
				// Allow the real ICE socket to deliver the ACK to its reader.
				time.Sleep(8 * time.Millisecond)
			}
		}
		sent := src.measured.wire.Load() - before
		ack := dst.measured.wire.Load() - back
		t.Logf("actual ICE baseline=%d data=%d feedback=%d total=%d", 6*1120, sent, ack, sent+ack)
		if sent != 3*1120+3*87 || ack != 87 {
			t.Fatal("actual peer media budget")
		}
		checkTransportCounts(t, src.edge, dst.edge, 0, 3, 87)
	}
}
