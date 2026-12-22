package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const (
	wssFixtureScope = 81
	wssFixtureEpoch = 7
)

func openManagedWSSFixture(t *testing.T, h *serviceHarness, grant sessionGrant, signal, wire, expect, peerWSS bool, profiles ...string) *testEdge {
	t.Helper()
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+grant.Token)
	headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
	if signal {
		headers.Set(directSignalHeader, directSignalProfile)
		headers.Set(independentControlHeader, independentControlProfile)
	}
	if wire {
		headers.Set(managedRelayWireHeader, managedRelayWireProfile)
	}
	offerReady := len(profiles) > 0 && profiles[0] == readyWSSProfile
	if offerReady {
		headers.Set(readyWSSHeader, readyWSSProfile)
		profiles = profiles[1:]
	}
	if len(profiles) != 0 {
		headers.Set(directRecoveryHeader, profiles[0])
	}
	if peerWSS {
		headers.Set(directWSSHeader, directWSSProfile)
	}
	url := strings.Replace(h.http.URL, "https:", "wss:", 1) + "/v1/edge"
	conn, res, err := h.dial.DialContext(context.Background(), url, headers)
	if err != nil {
		t.Fatal("test edge upgrade failed")
	}
	t.Cleanup(func() { _ = conn.Close() })
	if (res.Header.Get(managedRelayWireHeader) == managedRelayWireProfile) != expect {
		t.Fatal("managed wire profile was not scoped to the expected eligible sessions")
	}
	if readyNegotiated(true, res.Header) != offerReady {
		t.Fatal("wrong WSS ready pair capability")
	}
	if len(profiles) != 0 && res.Header.Get(directRecoveryHeader) != profiles[0] {
		t.Fatal("shadow pilot profile was not negotiated")
	}
	if (res.Header.Get(directWSSHeader) == directWSSProfile) != peerWSS {
		t.Fatal("unexpected peer WSS platform profile")
	}
	if conn.UnderlyingConn().(*tls.Conn).ConnectionState().NegotiatedProtocol != "http/1.1" {
		t.Fatal("managed relay data must use a real HTTP/1.1 WSS connection")
	}
	secret, err := hex.DecodeString(grant.Secret)
	if err != nil {
		t.Fatal("test fixture grant invalid")
	}
	label := fmt.Sprintf("product/boot-%s/member-%d", grant.Boot, grant.Member)
	edge := &testEdge{
		g: grant, c: conn,
		up:   newCodec(secret, label+"/to-relay", grant.Session, 1, grant.MTU, &Budget{limit: 512 * 1024}),
		down: newCodec(secret, label+"/from-relay", grant.Session, 1, grant.MTU, &Budget{limit: 512 * 1024}),
	}
	await(t, func() bool { return h.s.registry.lookup(grant.Member).connected.Load() })
	return edge
}

func writeManagedFixture(t *testing.T, from, to *testEdge, scope, epoch, revision uint64, p []byte) {
	t.Helper()
	frames, err := from.up.encodeManagedTransport(from.g.Member, to.g.Member, scope, epoch, revision, p)
	if err != nil {
		t.Fatal("managed fixture encoding failed")
	}
	for _, f := range frames {
		if from.c.WriteMessage(websocket.BinaryMessage, f) != nil {
			t.Fatal("managed fixture WSS write failed")
		}
	}
}

func receiveManagedFixture(t *testing.T, to, from *testEdge, revision uint64, want []byte) {
	t.Helper()
	if err := to.c.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal("fixture WSS read deadline failed")
	}
	for {
		kind, frame, err := to.c.ReadMessage()
		if kind != websocket.BinaryMessage || err != nil {
			t.Fatal("managed fixture WSS read failed")
		}
		h, p, err := to.down.decodeTransportProfile(frame, time.Now(), false, true, func(h Header) bool {
			return h.Source == from.g.Member && h.Target == to.g.Member && h.Scope == wssFixtureScope &&
				h.Epoch == wssFixtureEpoch
		})
		if err != nil || h.PairRevision != revision {
			t.Fatal("unexpected legacy, stale or invalid datagram on WSS")
		}
		if p != nil {
			if !bytes.Equal(want, p) {
				t.Fatal("relay WSS changed the original datagram")
			}
			return
		}
	}
}

func newManagedRelayFixture(t *testing.T, h *serviceHarness, peerWSS bool, profiles ...string) ([4]directFixtureActor, [4]*testEdge, uint64) {
	t.Helper()
	const contextBase = 20
	var actors [4]directFixtureActor
	var endpoints [4]*testEdge
	rows := make([]Member, 0, len(actors))
	for i := range actors {
		account := uint32(i + 1)
		grant := h.grant(account)
		actors[i] = directFixtureActor{grant, account + 100, account + contextBase}
		h.bind(grant, account, actors[i].actor, account+10, 1)
		// The third account can signal but keeps the legacy wire. The
		// fourth advertises managed WSS but is outside the pilot.
		var offered []string
		if i < 2 {
			offered = profiles
		}
		if i == 1 && len(profiles) == 2 && profiles[0] == readyWSSProfile && profiles[1] == "mixed" {
			offered = nil
		}
		if i == 0 && len(profiles) == 2 && profiles[0] == readyWSSProfile && profiles[1] == "mixed" {
			offered = profiles[:1]
		}
		endpoints[i] = openManagedWSSFixture(t, h, grant, true, i != 2, i < 2, peerWSS && i < 2, offered...)
		rows = append(rows, Member{ID: grant.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, Active: true})
	}
	if code, _ := h.routes(rows, nil); code != http.StatusOK {
		t.Fatal("signed WSS test roster failed")
	}
	h.s.registry.mu.RLock()
	version := h.s.registry.view
	h.s.registry.mu.RUnlock()
	for _, a := range actors {
		report := nativeReport{Actor: a.actor, Socket: 19, Port: 32000, Context: a.ctx, Installed: version}
		r := directSignedRequest(t, h.http.URL, "/v1/edge/report", a.grant, report)
		directExpectResponse(t, h.client, r, 1, http.StatusOK)
	}
	return actors, endpoints, version
}

func TestManagedWSSUsesIndependentPairRevisionOnRealSockets(t *testing.T) {
	h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{1: true, 2: true, 3: true})
	actors, endpoints, version := newManagedRelayFixture(t, h, false)
	signal := func(from, to int, action string, revision uint64) directSignalReply {
		t.Helper()
		request := directSignalRequest{
			Peer: actors[to].grant.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch,
			View: version, Context: actors[from].ctx, Action: action, Revision: revision,
		}
		r := directSignedRequest(t, h.http.URL, directSignalPath, actors[from].grant, request)
		return directExpectResponse(t, h2, r, 2, http.StatusOK)
	}

	a, b, c, d := endpoints[0], endpoints[1], endpoints[2], endpoints[3]
	first := signal(0, 1, "probe", 0)
	second := signal(1, 0, "probe", 0)
	if first.Mode != "probing" || first.Revision != second.Revision {
		t.Fatal("matching pair did not enter its authorized trial")
	}
	before := []byte("legacy while only probing")
	a.send(t, b.g.Member, wssFixtureScope, wssFixtureEpoch, before)
	receiveManagedFixture(t, b, a, 0, before)
	fallback := signal(0, 1, "fallback", first.Revision)
	if fallback.Mode != "relay" || fallback.Revision <= first.Revision || fallback.PairWire != managedRelayWireProfile {
		t.Fatal("no authoritative managed WSS decision")
	}

	rejected := h.s.rejected.Load()
	writeManagedFixture(t, a, b, wssFixtureScope, wssFixtureEpoch, first.Revision, []byte("stale"))
	writeManagedFixture(t, a, b, wssFixtureScope, wssFixtureEpoch+1, fallback.Revision, []byte("wrong epoch"))
	a.send(t, b.g.Member, wssFixtureScope, wssFixtureEpoch, []byte("unmanaged downgrade"))
	writeManagedFixture(t, c, a, wssFixtureScope, wssFixtureEpoch, fallback.Revision, []byte("unnegotiated sender"))
	writeManagedFixture(t, d, b, wssFixtureScope, wssFixtureEpoch, fallback.Revision, []byte("not in pilot"))
	await(t, func() bool { return h.s.rejected.Load() >= rejected+5 })

	// A complete old packet admitted before a hypothetical policy change is
	// also fenced at the final destination writer.
	dest := h.s.registry.lookup(b.g.Member)
	oldWriteRejected := h.s.nativeRevokedBeforeWrite.Load()
	if !dest.q.put(Packet{
		H:    Header{Kind: 1, Source: a.g.Member, Target: b.g.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, PairRevision: first.Revision},
		Data: []byte("already queued in the previous revision"), At: time.Now(),
	}) {
		t.Fatal("queue setup failed")
	}
	await(t, func() bool { return h.s.nativeRevokedBeforeWrite.Load() > oldWriteRejected })

	for _, size := range []int{8, 8192} {
		p := bytes.Repeat([]byte{byte(size % 23)}, size)
		writeManagedFixture(t, a, b, wssFixtureScope, wssFixtureEpoch, fallback.Revision, p)
		receiveManagedFixture(t, b, a, fallback.Revision, p)
		writeManagedFixture(t, b, a, wssFixtureScope, wssFixtureEpoch, fallback.Revision, p)
		receiveManagedFixture(t, a, b, fallback.Revision, p)
	}
	a.send(t, c.g.Member, wssFixtureScope, wssFixtureEpoch, []byte("independent peer"))
	receiveManagedFixture(t, c, a, 0, []byte("independent peer"))
	d.send(t, b.g.Member, wssFixtureScope, wssFixtureEpoch, []byte("legacy teammate"))
	receiveManagedFixture(t, b, d, 0, []byte("legacy teammate"))

	p := []byte("WSS owns only this pair")
	aSession := h.s.registry.lookup(a.g.Member)
	aSession.path.mu.Lock()
	aSession.path.view = pathView{Scope: wssFixtureScope, Epoch: wssFixtureEpoch, Mode: "udp", Revision: 5, Failed: true}
	aSession.path.mu.Unlock()
	writeManagedFixture(t, a, b, wssFixtureScope, wssFixtureEpoch, fallback.Revision, p)
	receiveManagedFixture(t, b, a, fallback.Revision, p)
	writeManagedFixture(t, b, a, wssFixtureScope, wssFixtureEpoch, fallback.Revision, p)
	receiveManagedFixture(t, a, b, fallback.Revision, p)
}
