package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func directSignedRequest(t *testing.T, base, path string, grant sessionGrant, value any) *http.Request {
	t.Helper()
	var raw []byte
	if value != nil {
		var err error
		raw, err = json.Marshal(value)
		if err != nil {
			t.Fatal("request encoding failed")
		}
	}
	request, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal("request creation failed")
	}
	request.Header.Set("X-Relay-Member", strconv.FormatUint(uint64(grant.Member), 10))
	request.Header.Set("X-Relay-Session", strconv.FormatUint(grant.Session, 10))
	request.Header.Set(directSignalHeader, directSignalProfile)
	secret, err := hex.DecodeString(grant.Secret)
	if err != nil {
		t.Fatal("test grant invalid")
	}
	signRequest(request, raw, derive(secret, "product/edge-http"), "edge-v1")
	return request
}

func directExpectResponse(t *testing.T, client *http.Client, request *http.Request, proto, code int) directSignalReply {
	t.Helper()
	res, err := client.Do(request)
	if err != nil {
		t.Fatal("HTTPS request failed")
	}
	defer res.Body.Close()
	if res.ProtoMajor != proto || res.StatusCode != code {
		t.Fatalf("action %q returned HTTP/%d status %d, want HTTP/%d status %d", request.URL.Path, res.ProtoMajor, res.StatusCode, proto, code)
	}
	var output directSignalReply
	if code == http.StatusOK && request.URL.Path == directSignalPath {
		if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get(directSignalHeader) != directSignalProfile ||
			json.NewDecoder(res.Body).Decode(&output) != nil {
			t.Fatal("invalid pair signal response")
		}
	} else {
		_, _ = io.Copy(io.Discard, res.Body)
	}
	return output
}

func directTLSFixture(t *testing.T) (*serviceHarness, *http.Client) {
	t.Helper()
	return directTLSFixtureWithLease(t, false)
}

func directTLSFixtureWithLease(t *testing.T, enable bool) (*serviceHarness, *http.Client) {
	t.Helper()
	return directTLSFixturePolicy(t, enable, nil)
}

func directTLSFixturePolicy(t *testing.T, enable bool, pilot map[uint32]bool, decorate ...func(http.Handler) http.Handler) (*serviceHarness, *http.Client) {
	t.Helper()
	return directTLSFixturePolicyAt(t, enable, pilot, netip.MustParseAddr("127.0.0.1"), decorate...)
}

func directTLSFixturePolicyAt(t *testing.T, enable bool, pilot map[uint32]bool, local netip.Addr, decorate ...func(http.Handler) http.Handler) (*serviceHarness, *http.Client) {
	t.Helper()
	certificate, roots, err := laboratoryTLS(net.IP(local.AsSlice()))
	if err != nil {
		t.Fatal("test certificate creation failed")
	}
	listener, err := net.Listen("tcp4", netip.AddrPortFrom(local, 0).String())
	if err != nil {
		t.Fatal("test listener unavailable")
	}
	key := bytes.Repeat([]byte{0x31}, 32)
	svc := newService(key, 16)
	svc.directParty = newDirectController(false)
	svc.directParty.pilotAccounts = pilot
	svc.independentControl = enable
	server := newRelayHTTPServer(svc, certificate)
	if len(decorate) > 0 {
		server.Handler = decorate[0](server.Handler)
	}
	go server.ServeTLS(listener, "", "")
	t.Cleanup(func() {
		svc.close()
		_ = server.Close()
	})
	tlsConfig := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}
	dialer := websocket.Dialer{TLSClientConfig: tlsConfig, Subprotocols: []string{"90us-rlv2-v1"}}
	client := func(allowH2 bool) *http.Client {
		cfg := tlsConfig.Clone()
		if allowH2 {
			cfg.NextProtos = []string{"h2", "http/1.1"}
		}
		return &http.Client{
			Transport: &http.Transport{TLSClientConfig: cfg, Protocols: edgeHTTPSProtocols(allowH2)},
			Timeout:   2 * time.Second,
		}
	}
	h1, h2 := client(false), client(true)
	t.Cleanup(h1.CloseIdleConnections)
	t.Cleanup(h2.CloseIdleConnections)
	base := "https://" + listener.Addr().String()
	return &serviceHarness{t: t, s: svc, http: &httptest.Server{URL: base}, key: key, client: h1, dial: dialer}, h2
}

func directFixtureConnect(t *testing.T, h *serviceHarness, grant sessionGrant, capable bool) {
	t.Helper()
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+grant.Token)
	headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
	if capable {
		headers.Set(directSignalHeader, directSignalProfile)
		if h.s.independentControl {
			headers.Set(independentControlHeader, independentControlProfile)
			headers.Set(managedRelayWireHeader, managedRelayWireProfile)
		}
	}
	ws := strings.Replace(h.http.URL, "https:", "wss:", 1) + "/v1/edge"
	conn, res, err := h.dial.DialContext(context.Background(), ws, headers)
	if err != nil {
		t.Fatal("test edge upgrade failed")
	}
	t.Cleanup(func() { _ = conn.Close() })
	expected := capable
	if h.s.directParty.pilotAccounts != nil {
		h.s.registry.mu.RLock()
		s := h.s.registry.byID[grant.Member]
		expected = s != nil && capable && h.s.directParty.pilotAccounts[s.owner.Account]
		h.s.registry.mu.RUnlock()
	}
	if (res.Header.Get(directSignalHeader) == directSignalProfile) != expected {
		t.Fatal("direct capability was not explicitly negotiated")
	}
	if res.Header.Get(edgeHTTPSProfileHeader) != edgeHTTPSHTTP2Profile {
		t.Fatal("H2 control capability not negotiated")
	}
	await(t, func() bool { return h.s.registry.lookup(grant.Member).connected.Load() })
}

type directFixtureActor struct {
	grant sessionGrant
	actor uint32
	ctx   uint32
}

func directFixtureParty(t *testing.T, h *serviceHarness) ([]directFixtureActor, uint64) {
	t.Helper()
	actors := make([]directFixtureActor, 4)
	rows := make([]Member, 0, len(actors))
	for index := range actors {
		account := uint32(index + 1)
		g := h.grant(account)
		actor := account + 100
		h.bind(g, account, actor, account+10, 1)
		directFixtureConnect(t, h, g, index != 3)
		actors[index] = directFixtureActor{g, actor, account + 20}
		rows = append(rows, Member{ID: g.Member, Scope: 81, Epoch: 7, Active: true})
	}
	if code, _ := h.routes(rows, nil); code != http.StatusOK {
		t.Fatal("signed party authority unavailable")
	}
	h.s.registry.mu.RLock()
	version := h.s.registry.view
	h.s.registry.mu.RUnlock()
	for _, a := range actors {
		report := nativeReport{Actor: a.actor, Socket: 19, Port: 32000, Context: a.ctx, Installed: version}
		r := directSignedRequest(t, h.http.URL, "/v1/edge/report", a.grant, report)
		directExpectResponse(t, h.client, r, 1, http.StatusOK)
	}
	return actors, version
}

func TestDirectSignalMixedHTTPSPairTransaction(t *testing.T) {
	h, h2 := directTLSFixture(t)
	actors, view := directFixtureParty(t, h)
	a, b, c, legacy := actors[0], actors[1], actors[2], actors[3]
	base := h.http.URL
	send := func(a, b directFixtureActor, req directSignalRequest, code int) directSignalReply {
		t.Helper()
		req.Scope, req.Epoch, req.View, req.Context, req.Peer = 81, 7, view, a.ctx, b.grant.Member
		client, proto := h2, 2
		if a.grant.Member == b.grant.Member {
			client, proto = h.client, 1
		}
		return directExpectResponse(t, client, directSignedRequest(t, base, directSignalPath, a.grant, req), proto, code)
	}
	blank := func(res directSignalReply) {
		t.Helper()
		if res.ICE != nil || res.Key != "" || res.Receipt != "" {
			t.Fatal("pair materials were disclosed outside the accepted phase")
		}
	}
	request := directSignalRequest{Action: "probe", Scope: 81, Epoch: 7, View: view, Context: a.ctx, Peer: b.grant.Member}
	unsigned := directSignedRequest(t, base, directSignalPath, a.grant, request)
	unsigned.Header.Del("X-Relay-MAC")
	directExpectResponse(t, h2, unsigned, 2, http.StatusUnauthorized)
	crossSession := directSignedRequest(t, base, directSignalPath, a.grant, request)
	crossSession.Header.Set("X-Relay-Session", strconv.FormatUint(b.grant.Session, 10))
	directExpectResponse(t, h2, crossSession, 2, http.StatusUnauthorized)
	wrongScope := request
	wrongScope.Scope++
	directExpectResponse(t, h2, directSignedRequest(t, base, directSignalPath, a.grant, wrongScope), 2, http.StatusConflict)
	wrongView := request
	wrongView.View++
	directExpectResponse(t, h2, directSignedRequest(t, base, directSignalPath, a.grant, wrongView), 2, http.StatusConflict)
	wrongContext := request
	wrongContext.Context = b.ctx
	directExpectResponse(t, h2, directSignedRequest(t, base, directSignalPath, a.grant, wrongContext), 2, http.StatusConflict)
	if response := send(a, legacy, directSignalRequest{Action: "probe"}, http.StatusOK); response.Mode != "legacy" || response.Attempt != "" {
		t.Fatal("mixed pair did not retain its existing relay semantics")
	} else {
		blank(response)
	}
	initial := directSignedRequest(t, base, directSignalPath, a.grant, request)
	first := directExpectResponse(t, h.client, initial, 1, http.StatusOK)
	if first.Mode != "probing" || len(first.Attempt) != 32 {
		t.Fatal("unexpected initial pair state")
	}
	blank(first)
	replay := initial.Clone(initial.Context())
	if getBody := initial.GetBody; getBody != nil {
		replay.Body, _ = getBody()
	}
	directExpectResponse(t, h2, replay, 2, http.StatusUnauthorized)

	newSignal := func(from, to directFixtureActor, attempt string, port uint16) *directICESignal {
		return &directICESignal{
			Attempt: attempt, From: from.grant.Member, To: to.grant.Member,
			Ufrag: "testICE", Password: strings.Repeat("P", 24),
			Candidates: []directICECandidate{{
				Endpoint: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port),
				Priority: 31, Foundation: "test",
			}},
		}
	}
	signalA := newSignal(a, b, first.Attempt, 31011)
	signalB := newSignal(b, a, first.Attempt, 31012)
	bogus := *newSignal(b, a, first.Attempt, 31012)
	bogus.Candidates[0].Endpoint = netip.MustParseAddrPort("192.0.2.7:31012")
	send(b, a, directSignalRequest{Action: "probe", Revision: first.Revision, ICE: &bogus}, http.StatusConflict)
	blank(send(a, b, directSignalRequest{Action: "probe", Revision: first.Revision, ICE: signalA}, http.StatusOK))
	otherPair := send(c, a, directSignalRequest{Action: "probe"}, http.StatusOK)
	blank(otherPair)
	if otherPair.Attempt == "" || otherPair.Attempt == first.Attempt {
		t.Fatal("unrelated pair did not obtain its own transaction")
	}
	bProbe := send(b, a, directSignalRequest{Action: "probe", Revision: first.Revision, ICE: signalB}, http.StatusOK)
	aProbe := send(a, b, directSignalRequest{Action: "probe"}, http.StatusOK)
	if aProbe.Key == "" || aProbe.Key != bProbe.Key || aProbe.Receipt == "" || bProbe.Receipt == "" || aProbe.Receipt == bProbe.Receipt ||
		aProbe.ICE == nil || aProbe.ICE.From != b.grant.Member || bProbe.ICE == nil || bProbe.ICE.From != a.grant.Member {
		t.Fatal("pair material was not mutually and narrowly distributed")
	}
	send(b, a, directSignalRequest{Action: "verified", Revision: first.Revision, Receipt: bProbe.Receipt}, http.StatusConflict)
	verifiedA := send(a, b, directSignalRequest{Action: "verified", Revision: first.Revision, Receipt: bProbe.Receipt}, http.StatusOK)
	if verifiedA.Mode != "probing" || verifiedA.Revision != first.Revision {
		t.Fatal("one-sided proof selected the route")
	}
	verifiedB := send(b, a, directSignalRequest{Action: "verified", Revision: first.Revision, Receipt: aProbe.Receipt}, http.StatusOK)
	if verifiedB.Mode != "installing" || verifiedB.Revision <= first.Revision {
		t.Fatal("two-sided proof did not advance to installation")
	}
	send(b, a, directSignalRequest{Action: "installed", Revision: first.Revision}, http.StatusConflict)
	if res := send(a, b, directSignalRequest{Action: "installed", Revision: verifiedB.Revision}, http.StatusOK); res.Mode != "installing" {
		t.Fatal("one native installation selected the route")
	}
	established := send(b, a, directSignalRequest{Action: "installed", Revision: verifiedB.Revision}, http.StatusOK)
	if established.Mode != "direct" || established.Revision <= verifiedB.Revision {
		t.Fatal("matching peer installations failed to commit")
	}
	// Consent tokens must be newer than the initial direct commit.
	time.Sleep(2 * time.Millisecond)
	consent := send(b, a, directSignalRequest{Action: "probe"}, http.StatusOK)
	if consent.Receipt == "" || consent.Receipt == bProbe.Receipt {
		t.Fatal("current consent reused setup material")
	}
	send(a, b, directSignalRequest{Action: "consent", Revision: established.Revision, Receipt: consent.Receipt}, http.StatusOK)
	send(a, b, directSignalRequest{Action: "consent", Revision: established.Revision, Receipt: consent.Receipt}, http.StatusConflict)
	fallback := send(b, a, directSignalRequest{Action: "fallback", Revision: established.Revision}, http.StatusOK)
	if fallback.Mode != "relay" || fallback.Revision <= established.Revision {
		t.Fatal("valid fallback did not retire the direct generation")
	}
	blank(fallback)
	remaining := send(c, a, directSignalRequest{Action: "probe"}, http.StatusOK)
	if remaining.Attempt != otherPair.Attempt || remaining.Revision != otherPair.Revision || remaining.Mode != "probing" {
		t.Fatal("fallback disturbed an unrelated pair in the same team")
	}
	replacement := []Member{
		{ID: a.grant.Member, Scope: 82, Epoch: 8, Active: true},
		{ID: b.grant.Member, Scope: 82, Epoch: 8, Active: true},
	}
	if status, _ := h.routes(replacement, nil); status != http.StatusOK {
		t.Fatal("authority failed to revoke the previous roster")
	}
	send(b, a, directSignalRequest{Action: "probe"}, http.StatusConflict)
}

func TestDirectSignalDisabledAndInputBounds(t *testing.T) {
	h := harness(t)
	g := h.grant(22)
	edge := h.edge(g)
	defer edge.c.Close()
	await(t, func() bool { return h.s.registry.lookup(g.Member).connected.Load() })
	base := h.http.URL
	r := directSignedRequest(t, base, directSignalPath, g, struct{}{})
	directExpectResponse(t, h.client, r, 1, http.StatusNotFound)
	r = directSignedRequest(t, base, directSignalPath, g, map[string]string{"padding": strings.Repeat("x", directSignalLimit)})
	directExpectResponse(t, h.client, r, 1, http.StatusRequestEntityTooLarge)
	if _, ok := directSocketSource("192.0.2.18:34567", true); ok {
		t.Fatal("unverified public endpoint capability admitted")
	}
	if _, ok := directSocketSource("10.1.2.3:34567", false); ok {
		t.Fatal("LAN signaling activated without its explicit opt-in")
	}
	if _, ok := directSocketSource("10.1.2.3:34567", true); !ok {
		t.Fatal("explicit LAN host policy not available")
	}
}

func TestDirectSignalPerSessionRateLimit(t *testing.T) {
	h, h2 := directTLSFixture(t)
	actors, view := directFixtureParty(t, h)
	a, b := actors[0], actors[1]
	request := directSignalRequest{
		Peer: b.grant.Member, Scope: 81, Epoch: 7, View: view, Context: a.ctx, Action: "probe",
	}
	for range 12 {
		r := directSignedRequest(t, h.http.URL, directSignalPath, a.grant, request)
		directExpectResponse(t, h2, r, 2, http.StatusOK)
	}
	r := directSignedRequest(t, h.http.URL, directSignalPath, a.grant, request)
	directExpectResponse(t, h2, r, 2, http.StatusTooManyRequests)
	request.Peer, request.Context = a.grant.Member, b.ctx
	r = directSignedRequest(t, h.http.URL, directSignalPath, b.grant, request)
	directExpectResponse(t, h2, r, 2, http.StatusOK)
}
