package main

import (
	"bytes"
	"context"
	"crypto/rand"
	mrand "math/rand"
	"net"
	"testing"
	"time"

	partywss "90us.local/direct-party-wss"
)

func TestPartyWireAuthenticatedPlayerWSSAfterUDP(t *testing.T) {
	runWSSBridge(t, false, false, false)
}
func TestPeerBundleLiveWSS(t *testing.T)    { runWSSBridge(t, true, false, false) }
func TestPeerCompactLiveWSS(t *testing.T)   { runWSSBridge(t, true, true, false) }
func TestPeerReferenceLiveWSS(t *testing.T) { runWSSBridge(t, true, true, true) }
func runWSSBridge(t *testing.T, media, compact, reference bool) {

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		t.Fatal(err)
	}
	tlsA, pinA, err := partywss.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	tlsB, pinB, err := partywss.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	a := partywss.Config{
		Route:      partywss.Route{Local: 1, Peer: 2, Scope: 9, Epoch: 1, Revision: 2},
		PairSecret: secret, Identity: tlsA, PeerPin: pinB,
	}
	b := partywss.Config{
		Route:      partywss.Route{Local: 2, Peer: 1, Scope: 9, Epoch: 1, Revision: 2},
		PairSecret: secret, Identity: tlsB, PeerPin: pinA,
	}
	listener, err := partywss.Listen(a, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	remote, err := partywss.Dial(ctx, b, listener.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	local, err := listener.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()

	type side struct {
		e    *edgeClient
		game *net.UDPConn
		port *net.UDPAddr
	}
	var sides [2]side
	for i, conn := range []*partywss.Conn{local, remote} {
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
		edge.peerReference = reference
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

		node := edge.nodes[peer]
		port := node.Conn.LocalAddr().(*net.UDPAddr)
		udp := partyWireRoute{
			node: node, revision: 1, mode: partyWireDirectUDP,
			out: make(chan Packet, 1), until: time.Now().Add(time.Second),
		}
		if !edge.installPartyWire(udp) {
			t.Fatal("could not install the earlier peer UDP attempt")
		}
		out := make(chan Packet, 4)
		wss := partyWireRoute{peerMedia: media, peerCompact: compact, peerReference: reference, node: node, revision: 2, mode: partyWireDirectWSS, out: out, until: udp.until}
		if !edge.installPartyWire(wss) {
			t.Fatal("could not install the new peer WSS carrier")
		}
		if err := edge.receivePartyWire(udp, Header{Kind: 1, Source: peer, Target: me, Scope: 9, Epoch: 1}, []byte("stale")); err != nil {
			t.Fatal(err)
		}
		sides[i] = side{edge, game, port}
		if media {
			edge.roomPack = true
			edge.refreshPeerBatch(wss, pilotReply{Mode: "direct_wss", Revision: wss.revision, RoomPack: 21, PeerMedia: peerMediaProfile, PeerCompact: compact, batchUntil: time.Now().Add(450 * time.Millisecond), until: wss.until})
		}
		if media && i == 1 {
			seedTownTwins(edge, wss, out)
		}
		go func() { _ = edge.runPartyWSS(ctx, conn, wss, out) }()
	}
	if media {
		verifyTownTwins(t, sides[0].game)
	}
	for k, size := range []int{8192, 8, 512, 512, 512, 512, 513, 513, 2048, 2048, 1757, 1757, 2289, 2289, 3049, 3049} {
		i := k % 2
		from, to := sides[i], sides[1-i]
		data := bytes.Repeat([]byte{byte(size % 7)}, size)
		if reference && size == 512 {
			// Two repeats per direction. A binary datagram and an escaped marker
			// collision use the same ordered dictionary, independently per socket.
			mrand.New(mrand.NewSource(921 + int64(i))).Read(data)
			if i == 1 {
				copy(data, compactTag)
				data[len(compactTag)] = peerReferenceToken
			}
			if packPeerCompact(partyWireDirectWSS, data) != nil {
				t.Fatal("expected opaque literal")
			}
		}
		if compact && size == 8 {
			copy(data, compactTag)
		}
		if size == 1757 || size == 2289 || size == 3049 {
			data = syntheticEventPacket(123456, (size-9)/38)
		}
		if _, err := from.game.WriteToUDP(data, from.port); err != nil {
			t.Fatal(err)
		}
		if err := to.game.SetReadDeadline(time.Now().Add(400 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, maxNative+1)
		n, source, err := to.game.ReadFromUDP(got)
		if err != nil || source.Port != to.port.Port || !bytes.Equal(got[:n], data) {
			t.Fatalf("WSS changed the game payload, boundary or native port: %v", err)
		}
		if _, ok := from.e.data.pop(); ok {
			t.Fatal("the same WSS game data also entered the formal relay")
		}
	}
	if media {
		checkBundleStats(t, sides[1].e, sides[0].e, 2)
	}
	if reference {
		checkTransportCounts(t, sides[1].e, sides[0].e, 2, 1, 0)
	}
}
