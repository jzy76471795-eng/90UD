package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"
)

type managedUDPTestPeer struct {
	conn      *net.UDPConn
	up, down  *Codec
	selectUDP func()
}

func managedUDPBody(t *testing.T, peer managedUDPTestPeer, size int, revision uint64) []byte {
	t.Helper()
	if err := peer.conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	defer peer.conn.SetReadDeadline(time.Time{})
	var buf [1500]byte
	for {
		n, err := peer.conn.Read(buf[:])
		if err != nil {
			t.Fatal(err)
		}
		_, payload, err := peer.down.decodeTransportProfile(buf[:n], time.Now(), false, revision != 0, func(h Header) bool {
			return h.PairRevision == revision
		})
		if err != nil {
			t.Fatal(err)
		}
		if payload != nil {
			if len(payload) != size {
				t.Fatalf("wrong datagram size: %d", len(payload))
			}
			return payload
		}
	}
}

func prepareManagedUDP(t *testing.T, h *serviceHarness, https *http.Client, actor directFixtureActor, edge *testEdge) managedUDPTestPeer {
	t.Helper()
	grant := actor.grant
	member := grant.Member
	signed := func(path string, body any, output any) {
		t.Helper()
		res, err := https.Do(directSignedRequest(t, h.http.URL, path, grant, body))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(output) != nil {
			t.Fatalf("authenticated UDP operation %s did not finish, code %d", path, res.StatusCode)
		}
	}
	conn, err := net.DialUDP("udp4", nil, h.s.udp.conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var start struct {
		Challenge string `json:"challenge"`
	}
	signed("/v1/edge/udp/prepare", struct{}{}, &start)
	secret, err := hex.DecodeString(grant.Secret)
	if err != nil {
		t.Fatal(err)
	}
	session := &relaySession{grant: grant, secret: secret}
	challenge := challengeFrame(session, 1, start.Challenge, "")
	if _, err := conn.Write(challenge); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var echo [udpChallengeSize]byte
	n, err := conn.Read(echo[:])
	if err != nil || n != len(echo) || !validChallenge(session, echo[:], 2) {
		t.Fatal("UDP return path did not prove session ownership")
	}
	var confirmed map[string]bool
	signed("/v1/edge/udp/confirm", map[string]string{
		"challenge": start.Challenge, "receipt": hex.EncodeToString(echo[44:60]),
	}, &confirmed)
	peer := managedUDPTestPeer{conn: conn, up: edge.up, down: edge.down}
	peer.selectUDP = func() {
		var selection map[string]bool
		signed("/v1/edge/udp/select", map[string]any{"generation": start.Challenge, "enabled": true}, &selection)
		if !selection["selected"] {
			t.Fatal("UDP fallback endpoint did not become ready")
		}
	}
	touchManagedUDPProbes(t, peer, member)
	return peer
}

func touchManagedUDPProbes(t *testing.T, peer managedUDPTestPeer, member uint32) {
	t.Helper()
	for _, size := range []int{64, 512, 8192} {
		payload := bytes.Repeat([]byte{byte(size + 7)}, size)
		frames, err := peer.up.encodeTransport(member, member, ^uint64(0), 1, payload, 2, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range frames {
			if _, err := peer.conn.Write(frame); err != nil {
				t.Fatal(err)
			}
		}
		if got := managedUDPBody(t, peer, size, 0); !bytes.Equal(got, payload) {
			t.Fatal("invalid UDP readiness echo")
		}
	}
	peer.selectUDP()
}

func TestPilotManagedUDPBecomesLastPathAfterRealWSSClosure(t *testing.T) {
	exerciseManagedRelayTransition(t, false, false)
}

func TestSamePairExercisesAllFourAuthenticatedCarriers(t *testing.T) {
	exerciseManagedRelayTransition(t, true, false)
}

func exerciseManagedRelayTransition(t *testing.T, peerWSS, guardedRenew bool) {
	t.Helper()
	h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{1: true, 2: true})
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.s.attachUDP(listener, listener.LocalAddr().String()); err != nil {
		listener.Close()
		t.Fatal(err)
	}
	actors, wssPeers, view := newManagedRelayFixture(t, h, peerWSS)
	// Preserve the separate pair's original WSS leg before prewarming the
	// UDP transport for the managed pair. Both share the real edge session.
	wssPeers[1].send(t, wssPeers[3].g.Member, wssFixtureScope, wssFixtureEpoch, []byte("legacy before UDP warmup"))
	receiveManagedFixture(t, wssPeers[3], wssPeers[1], 0, []byte("legacy before UDP warmup"))
	peers := [2]managedUDPTestPeer{
		prepareManagedUDP(t, h, h2, actors[0], wssPeers[0]),
		prepareManagedUDP(t, h, h2, actors[1], wssPeers[1]),
	}
	refreshNative := func(actor directFixtureActor) {
		t.Helper()
		report := nativeReport{Actor: actor.actor, Socket: 19, Port: 32000, Context: actor.ctx, Installed: view}
		directExpectResponse(t, h2, directSignedRequest(t, h.http.URL, "/v1/edge/report", actor.grant, report), 2, http.StatusOK)
	}
	signal := func(local, other directFixtureActor, req directSignalRequest, code int) directSignalReply {
		t.Helper()
		if peerWSS {
			// Retain the real direct-signal rate limit and keep both native
			// contexts fresh across the full chain.
			time.Sleep(80 * time.Millisecond)
			refreshNative(local)
			refreshNative(other)
		}
		req.Peer, req.Scope, req.Epoch, req.View, req.Context = other.grant.Member, 81, 7, view, local.ctx
		r := directSignedRequest(t, h.http.URL, directSignalPath, local.grant, req)
		return directExpectResponse(t, h2, r, 2, code)
	}
	request := func(i int, action string, revision uint64, code int) directSignalReply {
		t.Helper()
		return signal(actors[i], actors[1-i], directSignalRequest{Action: action, Revision: revision}, code)
	}
	first := request(0, "probe", 0, http.StatusOK)
	if first.Mode != "probing" {
		t.Fatal("pilot skipped its first route")
	}

	var wss directSignalReply
	if peerWSS {
		peerUDP := exerciseSignedPeerICE(t, actors[:2], func(i int, q directSignalRequest) directSignalReply {
			return signal(actors[i], actors[1-i], q, http.StatusOK)
		})
		if peerUDP.PairWire != managedRelayWireProfile {
			t.Fatal("the current ICE pair did not establish the managed profile")
		}
		probePeerWSS := request(0, "fallback", peerUDP.Revision, http.StatusOK)
		if probePeerWSS.Mode != "probing_wss" || probePeerWSS.Revision <= peerUDP.Revision ||
			probePeerWSS.PairWire != managedRelayWireProfile {
			t.Fatal("retiring direct UDP did not start the authorized peer WSS attempt")
		}
		peerTLS := exerciseSignedPeerWSS(t, actors[0], actors[1], signal, probePeerWSS, nil)
		if peerTLS.PairWire != managedRelayWireProfile {
			t.Fatal("peer WSS lost the pair's previously negotiated relay wire")
		}
		wss = request(1, "fallback", peerTLS.Revision, http.StatusOK)
		if wss.Revision <= peerTLS.Revision {
			t.Fatal("server WSS reused the retired peer WSS revision")
		}
		rows := make([]Member, 0, len(actors))
		for _, actor := range actors {
			rows = append(rows, Member{ID: actor.grant.Member, Scope: 81, Epoch: 7, Active: true})
		}
		if code, _ := h.routes(rows, nil); code != http.StatusOK {
			t.Fatal("same-roster authority heartbeat failed")
		}
		for i, peer := range peers {
			touchManagedUDPProbes(t, peer, actors[i].grant.Member)
		}
	} else {
		request(1, "probe", 0, http.StatusOK)
		wss = request(0, "fallback", first.Revision, http.StatusOK)
	}
	if wss.Mode != "relay" || wss.PairWire != managedRelayWireProfile {
		t.Fatal("pilot skipped WSS before attempting managed UDP")
	}
	for _, size := range []int{8, 8192} {
		payload := bytes.Repeat([]byte{byte(size % 31)}, size)
		for i := range peers {
			writeManagedFixture(t, wssPeers[i], wssPeers[1-i], wssFixtureScope, wssFixtureEpoch, wss.Revision, payload)
			receiveManagedFixture(t, wssPeers[1-i], wssPeers[i], wss.Revision, payload)
		}
	}
	request(0, "wss_unavailable", wss.Revision, http.StatusConflict)
	keepControl := func(actor directFixtureActor) {
		t.Helper()
		keep := directSignedRequest(t, h.http.URL, independentControlKeepPath, actor.grant, nil)
		keep.Header.Set(independentControlHeader, independentControlProfile)
		directExpectResponse(t, h2, keep, 2, http.StatusOK)
	}
	// A real worker renews the independent lane during WSS service, before
	// it can be needed to survive loss of the media socket.
	for _, actor := range actors[:2] {
		keepControl(actor)
	}
	s := h.s.registry.lookup(actors[0].grant.Member)
	if s == nil || s.disconnect() != nil {
		t.Fatal("failed to close actual WSS")
	}
	await(t, func() bool { return !s.connected.Load() })
	udp := request(0, "wss_unavailable", wss.Revision, http.StatusOK)
	if udp.Mode != "relay_udp" || udp.Revision <= wss.Revision || udp.PairWire != managedRelayWireProfile {
		t.Fatal("last path did not receive a fresh managed UDP revision")
	}
	if v := request(1, "probe", 0, http.StatusOK); v.Revision != udp.Revision || v.Mode != udp.Mode ||
		v.PairWire != managedRelayWireProfile {
		t.Fatal("peer did not observe the same authorized path")
	}
	rejected := h.s.rejected.Load()
	writeManagedFixture(t, wssPeers[1], wssPeers[0], wssFixtureScope, wssFixtureEpoch, wss.Revision, []byte("stale WSS"))
	writeManagedFixture(t, wssPeers[1], wssPeers[0], wssFixtureScope, wssFixtureEpoch, udp.Revision, []byte("wrong WSS carrier"))
	await(t, func() bool { return h.s.rejected.Load() >= rejected+2 })
	wssPeers[1].send(t, wssPeers[3].g.Member, wssFixtureScope, wssFixtureEpoch, []byte("separate legacy pair"))
	receiveManagedFixture(t, wssPeers[3], wssPeers[1], 0, []byte("separate legacy pair"))
	send := func(i int, revision uint64, data []byte) {
		t.Helper()
		frames, err := peers[i].up.encodeManagedTransport(actors[i].grant.Member, actors[1-i].grant.Member, 81, 7, revision, data)
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range frames {
			if _, err := peers[i].conn.Write(frame); err != nil {
				t.Fatal(err)
			}
		}
	}
	send(0, wss.Revision, []byte("stale"))
	for _, size := range []int{8, 8192} {
		for i := range peers {
			data := bytes.Repeat([]byte{byte(i + 7)}, size)
			send(i, udp.Revision, data)
			if got := managedUDPBody(t, peers[1-i], size, udp.Revision); !bytes.Equal(got, data) {
				t.Fatal("crossing to formal UDP changed the original datagram")
			}
		}
	}
	if h.s.udp.nativeSent.Load() != 4 {
		t.Fatal("old or unrelated managed UDP data was forwarded")
	}
	if guardedRenew {
		exerciseManagedGuardedRenew(t, h, h2, actors[:], peers, view, wss.Revision, udp.Revision, send)
	}
	for round := 0; round < 4; round++ {
		time.Sleep(540 * time.Millisecond)
		for i, peer := range peers {
			user := actors[i]
			refreshNative(user)
			touchManagedUDPProbes(t, peer, user.grant.Member)
		}
		keepControl(actors[0])
	}
	after := []byte("after several UDP renewals")
	for i := range peers {
		send(i, udp.Revision, after)
		if got := managedUDPBody(t, peers[1-i], len(after), udp.Revision); !bytes.Equal(got, after) || s.connected.Load() {
			t.Fatal("detached UDP could not retain the route beyond the initial WSS lease")
		}
	}
}
