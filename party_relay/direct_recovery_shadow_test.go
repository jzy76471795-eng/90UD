package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	partywss "90us.local/direct-party-wss"
	"partyice"
)

type shadowCall func(int, directRecoveryRequest, int) directRecoveryReply

func TestSignedProductKeepsManagedRelayDuringRealDirectShadows(t *testing.T) {
	for _, profile := range []string{directRecoveryProfile, directRecoveryWSSProfile} {
		t.Run(profile, func(t *testing.T) {
			t.Parallel()
			h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{1: true, 2: true, 3: true})
			h.s.directRecoveryShadow.Store(true)
			actors, endpoints, view := newManagedRelayFixture(t, h, profile == directRecoveryWSSProfile, profile)
			active := func(from, to int, action string, rev uint64) directSignalReply {
				request := directSignalRequest{Action: action, Revision: rev, Context: actors[from].ctx, View: view,
					Scope: wssFixtureScope, Epoch: wssFixtureEpoch, Peer: actors[to].grant.Member}
				r := directSignedRequest(t, h.http.URL, directSignalPath, actors[from].grant, request)
				return directExpectResponse(t, h2, r, 2, http.StatusOK)
			}
			before := active(0, 1, "probe", 0)
			active(1, 0, "probe", 0)
			if before.Mode != "probing" {
				t.Fatal("normal signed pair flow did not initialize")
			}
			relay := active(0, 1, "fallback", before.Revision)
			if relay.Mode == "probing_wss" {
				relay = active(1, 0, "fallback", relay.Revision)
			}
			if relay.Mode != "relay" || relay.PairWire != managedRelayWireProfile {
				t.Fatal("existing managed relay did not activate")
			}
			a, b, old := endpoints[0], endpoints[1], endpoints[2]
			sendBoth := func() {
				t.Helper()
				for i, size := range []int{8, 8192} {
					data := bytes.Repeat([]byte{byte(i + 1)}, size)
					writeManagedFixture(t, a, b, wssFixtureScope, wssFixtureEpoch, relay.Revision, data)
					receiveManagedFixture(t, b, a, relay.Revision, data)
					writeManagedFixture(t, b, a, wssFixtureScope, wssFixtureEpoch, relay.Revision, data)
					receiveManagedFixture(t, a, b, relay.Revision, data)
				}
			}
			sendBoth()

			signed := func(from, to int, q directRecoveryRequest) *http.Request {
				t.Helper()
				q.Peer, q.Scope, q.Epoch, q.Context = actors[to].grant.Member, wssFixtureScope, wssFixtureEpoch, actors[from].ctx
				if q.View == 0 {
					q.View = view
				}
				if q.RelayRevision == 0 {
					q.RelayRevision = relay.Revision
				}
				r := directSignedRequest(t, h.http.URL, directRecoveryPath, actors[from].grant, q)
				r.Header.Set(directRecoveryHeader, profile)
				return r
			}
			exchange := func(r *http.Request, expected int) directRecoveryReply {
				t.Helper()
				res, err := h2.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				if res.ProtoMajor != 2 || res.StatusCode != expected {
					t.Fatalf("signed product shadow returned HTTP/%d %d, expected HTTP/2 %d", res.ProtoMajor, res.StatusCode, expected)
				}
				var reply directRecoveryReply
				if expected == http.StatusOK {
					if res.Header.Get(directRecoveryHeader) != profile || res.Header.Get("Cache-Control") != "no-store" ||
						json.NewDecoder(res.Body).Decode(&reply) != nil {
						t.Fatal("invalid signed shadow result")
					}
					if reply.Active.Mode != "relay" || reply.Active.Revision != relay.Revision {
						t.Fatal("shadow altered the selected managed relay")
					}
				} else {
					_, _ = io.Copy(io.Discard, res.Body)
				}
				return reply
			}
			poll := directRecoveryRequest{Action: "poll"}
			unsigned := signed(0, 1, poll)
			unsigned.Header.Del("X-Relay-MAC")
			exchange(unsigned, http.StatusUnauthorized)
			exchange(signed(0, 2, poll), http.StatusConflict)
			exchange(signed(2, 0, poll), http.StatusNotFound)
			exchange(signed(0, 1, directRecoveryRequest{Action: "poll", View: view + 1}), http.StatusConflict)
			exchange(signed(0, 1, directRecoveryRequest{Action: "poll", RelayRevision: relay.Revision + 1}), http.StatusConflict)
			call := func(from int, q directRecoveryRequest, status int) directRecoveryReply {
				return exchange(signed(from, 1-from, q), status)
			}
			first := call(0, poll, http.StatusOK)
			second := call(1, poll, http.StatusOK)
			directExpectResponse(t, h.client, signed(0, 1, poll), 1, http.StatusMisdirectedRequest)
			if first.Shadow == nil || second.Shadow == nil || first.Shadow.Attempt != second.Shadow.Attempt ||
				first.Shadow.Revision <= relay.Revision || first.Shadow.Key != "" || first.Shadow.Receipt != "" {
				t.Fatal("shadow allowed either stale state or premature proof material")
			}
			start := *first.Shadow
			call(1, directRecoveryRequest{Action: "receive_ready", Attempt: start.Attempt, Revision: start.Revision,
				Receipt: "00000000000000000000000000000001"}, http.StatusConflict)
			var seen [2]string
			if profile == directRecoveryProfile {
				if start.Mode != "probing" {
					t.Fatal("UDP shadow was not preferred")
				}
				seen = signedShadowICE(t, actors, call, start)
			} else {
				if start.Mode != "probing_wss" {
					t.Fatal("WSS-only proof profile did not choose WSS")
				}
				seen = signedShadowWSS(t, actors, call, start)
			}
			sendBoth()
			for i, receipt := range seen {
				q := directRecoveryRequest{Action: "verified", Attempt: start.Attempt, Revision: start.Revision, Receipt: receipt}
				response := call(i, q, http.StatusOK)
				want := "probing"
				if i == 1 {
					want = "receive_ready_required"
				}
				if response.Phase != want {
					t.Fatalf("expected %s after actual peer proof %d, got %s", want, i, response.Phase)
				}
				if i == 1 {
					call(i, directRecoveryRequest{Action: "receive_ready", Attempt: start.Attempt, Revision: start.Revision,
						Receipt: response.ReadyToken}, http.StatusConflict)
				}
				if i == 0 {
					if duplicate := call(i, q, http.StatusOK); duplicate.Phase != "probing" {
						t.Fatal("idempotent retry changed the original verification phase")
					}
				}
			}
			// None of the ready/drain/commit steps exists in verified-retry-v2. A
			// signed caller cannot self-certify or select the new carrier.
			call(0, directRecoveryRequest{Action: "armed", Attempt: start.Attempt, Revision: start.Revision}, http.StatusBadRequest)
			call(1, directRecoveryRequest{Action: "accept_commit", Attempt: start.Attempt, Revision: start.Revision}, http.StatusBadRequest)
			sendBoth()
			// Traffic for a different pair still uses its existing v2 wire.
			old.send(t, a.g.Member, wssFixtureScope, wssFixtureEpoch, []byte("unrelated signed pair"))
			receiveManagedFixture(t, a, old, 0, []byte("unrelated signed pair"))

			undone := call(0, directRecoveryRequest{Action: "abort", Attempt: start.Attempt, Revision: start.Revision}, http.StatusOK)
			if undone.Phase != "relay" || undone.Shadow != nil {
				t.Fatal("abort leaked an expired shadow")
			}
			after := call(1, poll, http.StatusOK)
			if after.Phase != "relay" || after.Shadow != nil {
				t.Fatal("retry backoff was bypassed")
			}
			sendBoth()
		})
	}
}

func signedShadowICE(t *testing.T, actors [4]directFixtureActor, call shadowCall, start directSignalReply) [2]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	attempt, err := hex.DecodeString(start.Attempt)
	if err != nil || len(attempt) != 16 {
		t.Fatal("invalid shadow ICE binding")
	}
	var agents [2]*partyice.Endpoint
	var local [2]directSignalReply
	for i := range agents {
		role := partyice.Controlling
		if i == 1 {
			role = partyice.Controlled
		}
		agents[i], err = partyice.New(partyice.Config{Mode: partyice.Loopback, Role: role, Attempt: [16]byte(attempt),
			LocalMember: actors[i].grant.Member, RemoteMember: actors[1-i].grant.Member})
		if err != nil {
			t.Fatal(err)
		}
		defer agents[i].Close()
		batch, err := agents[i].Gather(ctx)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(batch)
		if err != nil {
			t.Fatal(err)
		}
		var signal directICESignal
		if err := json.Unmarshal(data, &signal); err != nil {
			t.Fatal(err)
		}
		offered := call(i, directRecoveryRequest{Action: "offer", Attempt: start.Attempt, Revision: start.Revision, ICE: &signal}, http.StatusOK)
		if offered.Shadow == nil {
			t.Fatal("missing UDP shadow")
		}
		local[i] = *offered.Shadow
	}
	local[0] = *call(0, directRecoveryRequest{Action: "poll"}, http.StatusOK).Shadow
	var sockets [2]net.Conn
	connected := make(chan error, 2)
	for i := range sockets {
		data, err := json.Marshal(local[i].ICE)
		if err != nil || local[i].Receipt == "" || local[i].Key == "" || local[i].Key != local[1-i].Key {
			t.Fatal("signed UDP peer material unavailable")
		}
		batch, err := partyice.DecodeSignal(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			var e error
			sockets[i], e = agents[i].Connect(ctx, batch)
			connected <- e
		}()
	}
	for range sockets {
		if e := <-connected; e != nil {
			t.Fatal(e)
		}
	}
	key, err := hex.DecodeString(local[0].Key)
	if err != nil || len(key) != 32 {
		t.Fatal("invalid UDP shadow key length")
	}
	proveCtx, stop := context.WithCancel(ctx)
	defer stop()
	var results [2]chan [16]byte
	stopped := make(chan error, 2)
	for i := range sockets {
		token, err := hex.DecodeString(local[i].Receipt)
		if err != nil || len(token) != 16 {
			t.Fatal("invalid UDP shadow receipt")
		}
		results[i] = make(chan [16]byte, 1)
		proof := partyUDPChallenge{attempt: [16]byte(attempt), key: [32]byte(key), revision: start.Revision,
			local: actors[i].grant.Member, peer: actors[1-i].grant.Member, ownReceipt: [16]byte(token)}
		go func() { stopped <- proof.prove(proveCtx, sockets[i], results[i]) }()
	}
	var seen [2]string
	for i, result := range results {
		select {
		case token := <-result:
			seen[i] = hex.EncodeToString(token[:])
		case e := <-stopped:
			t.Fatalf("peer UDP proof ended early: %v", e)
		case <-ctx.Done():
			t.Fatal("actual UDP receipts did not arrive")
		}
	}
	stop()
	for range sockets {
		<-stopped
	}
	return seen
}

func signedShadowWSS(t *testing.T, actors [4]directFixtureActor, call shadowCall, start directSignalReply) [2]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	lowID, lowPin, err := partywss.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	highID, highPin, err := partywss.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	lowOffer := directWSSOffer{Attempt: start.Attempt, Pin: hex.EncodeToString(lowPin[:])}
	highOffer := directWSSOffer{Attempt: start.Attempt, Pin: hex.EncodeToString(highPin[:])}
	offer := func(i int, material *directWSSOffer) directSignalReply {
		t.Helper()
		reply := call(i, directRecoveryRequest{Action: "offer", Attempt: start.Attempt, Revision: start.Revision, WSS: material}, http.StatusOK)
		if reply.Shadow == nil {
			t.Fatal("missing WSS shadow")
		}
		return *reply.Shadow
	}
	if material := offer(0, &lowOffer); material.Key != "" || material.Receipt != "" {
		t.Fatal("one-sided WSS shadow exposed material")
	}
	highPending := offer(1, &highOffer)
	lowPending := *call(0, directRecoveryRequest{Action: "poll"}, http.StatusOK).Shadow
	if highPending.WSS == nil || lowPending.WSS == nil || highPending.Key == "" || highPending.Key != lowPending.Key ||
		highPending.Receipt != "" || lowPending.Receipt != "" || highPending.WSS.Endpoint != "" {
		t.Fatal("premature WSS proof receipt or mismatched pair")
	}
	secret, err := hex.DecodeString(highPending.Key)
	if err != nil || len(secret) != 32 {
		t.Fatal("invalid WSS shadow key length")
	}
	pin := func(p string) partywss.Pin {
		raw, err := hex.DecodeString(p)
		if err != nil || len(raw) != 32 {
			t.Fatal("invalid pinned shadow identity")
		}
		return partywss.Pin(raw)
	}
	route := func(i int) partywss.Route {
		return partywss.Route{Scope: wssFixtureScope, Epoch: wssFixtureEpoch, Revision: start.WSSBindingRevision,
			Local: actors[i].grant.Member, Peer: actors[1-i].grant.Member}
	}
	listener, err := partywss.Listen(partywss.Config{Route: route(0), PairSecret: [32]byte(secret), Identity: lowID, PeerPin: pin(lowPending.WSS.Pin)}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	addr, err := url.Parse(listener.URL())
	if err != nil {
		t.Fatal(err)
	}
	lowOffer.Endpoint = addr.Host
	low := offer(0, &lowOffer)
	high := *call(1, directRecoveryRequest{Action: "poll"}, http.StatusOK).Shadow
	if low.Receipt == "" || high.Receipt == "" || high.WSS.Endpoint != addr.Host {
		t.Fatal("missing actual loopback WSS endpoint or receipts")
	}
	dialed, err := partywss.Dial(ctx, partywss.Config{Route: route(1), PairSecret: [32]byte(secret), Identity: highID, PeerPin: pin(high.WSS.Pin)}, listener.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer dialed.Close()
	accepted, err := listener.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	if err := accepted.Send([]byte(low.Receipt)); err != nil {
		t.Fatal(err)
	}
	if err := dialed.Send([]byte(high.Receipt)); err != nil {
		t.Fatal(err)
	}
	var seen [2]string
	for i, conn := range []*partywss.Conn{accepted, dialed} {
		token, err := conn.Receive(ctx)
		if err != nil {
			t.Fatal(err)
		}
		seen[i] = string(token)
	}
	return seen
}

func TestSignedShadowKeepsDetachedManagedUDPAndBothNativeDirections(t *testing.T) {
	h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{1: true, 2: true})
	h.s.directRecoveryShadow.Store(true)
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.s.attachUDP(socket, socket.LocalAddr().String()); err != nil {
		_ = socket.Close()
		t.Fatal(err)
	}
	actors, endpoints, view := newManagedRelayFixture(t, h, false, directRecoveryProfile)
	peers := [2]managedUDPTestPeer{prepareManagedUDP(t, h, h2, actors[0], endpoints[0]), prepareManagedUDP(t, h, h2, actors[1], endpoints[1])}
	signal := func(i int, action string, revision uint64) directSignalReply {
		a, b := actors[i], actors[1-i]
		req := directSignalRequest{Peer: b.grant.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, View: view,
			Context: a.ctx, Action: action, Revision: revision}
		return directExpectResponse(t, h2, directSignedRequest(t, h.http.URL, directSignalPath, a.grant, req), 2, http.StatusOK)
	}
	begin := signal(0, "probe", 0)
	signal(1, "probe", 0)
	wss := signal(0, "fallback", begin.Revision)
	if wss.Mode != "relay" {
		t.Fatal("initial managed WSS was not selected")
	}
	session := h.s.registry.lookup(actors[0].grant.Member)
	if err := session.disconnect(); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return !session.connected.Load() })
	relayed := signal(0, "wss_unavailable", wss.Revision)
	if relayed.Mode != "relay_udp" {
		t.Fatal("managed UDP did not take over after real WSS socket closed")
	}
	call := func(i int, q directRecoveryRequest, expected int) directRecoveryReply {
		a, b := actors[i], actors[1-i]
		q.Peer, q.Scope, q.Epoch, q.View, q.Context, q.RelayRevision = b.grant.Member, wssFixtureScope, wssFixtureEpoch, view, a.ctx, relayed.Revision
		r := directSignedRequest(t, h.http.URL, directRecoveryPath, a.grant, q)
		r.Header.Set(directRecoveryHeader, directRecoveryProfile)
		res, err := h2.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != expected || res.ProtoMajor != 2 || res.Header.Get(directRecoveryHeader) != directRecoveryProfile {
			t.Fatalf("detached signed shadow returned HTTP/%d %d", res.ProtoMajor, res.StatusCode)
		}
		var result directRecoveryReply
		if err := json.NewDecoder(res.Body).Decode(&result); err != nil || result.Active.Mode != "relay_udp" || result.Active.Revision != relayed.Revision {
			t.Fatal("shadow chose a different relay after WSS disconnected")
		}
		return result
	}
	first := call(0, directRecoveryRequest{Action: "poll"}, http.StatusOK)
	if first.Shadow == nil {
		t.Fatal("no shadow over signed detached control")
	}
	start := *first.Shadow
	for i, receipt := range signedShadowICE(t, actors, call, start) {
		got := call(i, directRecoveryRequest{Action: "verified", Revision: start.Revision, Attempt: start.Attempt, Receipt: receipt}, http.StatusOK)
		if i == 1 && got.Phase != "receive_ready_required" {
			t.Fatal("both isolated peer proofs did not reach the handoff boundary")
		}
	}
	for _, size := range []int{8, 8192} {
		for i, peer := range peers {
			data := bytes.Repeat([]byte{byte(i + 3)}, size)
			frames, err := peer.up.encodeManagedTransport(actors[i].grant.Member, actors[1-i].grant.Member, wssFixtureScope, wssFixtureEpoch, relayed.Revision, data)
			if err != nil {
				t.Fatal(err)
			}
			for _, frame := range frames {
				if n, err := peer.conn.Write(frame); err != nil || n != len(frame) {
					t.Fatal("detached media send failed")
				}
			}
			if got := managedUDPBody(t, peers[1-i], size, relayed.Revision); !bytes.Equal(got, data) {
				t.Fatal("detached relay changed the original native datagram")
			}
		}
	}
	if session.connected.Load() || h.s.udp.nativeSent.Load() != 4 {
		t.Fatal("shadow leaked or rerouted active detached media")
	}
}
