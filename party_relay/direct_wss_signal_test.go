package main

import (
	partywss "90us.local/direct-party-wss"
	"bytes"
	"context"
	"encoding/hex"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func connectWSSSignalingActor(t *testing.T, h *serviceHarness, grant sessionGrant, declare, expected bool) {
	t.Helper()
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+grant.Token)
	headers.Set(directSignalHeader, directSignalProfile)
	headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
	if declare {
		headers.Set(directWSSHeader, directWSSProfile)
	}
	endpoint := strings.Replace(h.http.URL, "https:", "wss:", 1) + "/v1/edge"
	socket, res, err := h.dial.DialContext(context.Background(), endpoint, headers)
	if err != nil {
		t.Fatal("failed test edge handshake")
	}
	t.Cleanup(func() { _ = socket.Close() })
	if (res.Header.Get(directWSSHeader) == directWSSProfile) != expected {
		t.Fatal("peer WSS negotiation failed the pilot admission gate")
	}
	await(t, func() bool { return h.s.registry.lookup(grant.Member).connected.Load() })
}

func TestPeerWSSRequiresHTTPSNegotiationRealPeerReceiptAndBothInstallations(t *testing.T) {
	h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{1: true, 2: true, 3: true})
	actors := make([]directFixtureActor, 4)
	var sessions []Member
	for i := range actors {
		account := uint32(i + 1)
		g := h.grant(account)
		actor := account + 100
		h.bind(g, account, actor, account+10, 1)
		connectWSSSignalingActor(t, h, g, i != 2, i < 2)
		actors[i] = directFixtureActor{g, actor, account + 20}
		sessions = append(sessions, Member{ID: g.Member, Scope: 81, Epoch: 7, Active: true})
	}
	if code, _ := h.routes(sessions, nil); code != http.StatusOK {
		t.Fatal("could not install synthetic authority")
	}
	h.s.registry.mu.RLock()
	view := h.s.registry.view
	h.s.registry.mu.RUnlock()
	for _, actor := range actors {
		report := nativeReport{Actor: actor.actor, Socket: 19, Port: 32000, Context: actor.ctx, Installed: view}
		req := directSignedRequest(t, h.http.URL, "/v1/edge/report", actor.grant, report)
		directExpectResponse(t, h.client, req, 1, http.StatusOK)
	}
	low, high := actors[0], actors[1]
	if low.grant.Member > high.grant.Member {
		low, high = high, low
	}
	signal := func(from, to directFixtureActor, q directSignalRequest, status int) directSignalReply {
		t.Helper()
		q.Scope, q.Epoch, q.View, q.Context, q.Peer = 81, 7, view, from.ctx, to.grant.Member
		return directExpectResponse(t, h2, directSignedRequest(t, h.http.URL, directSignalPath, from.grant, q), 2, status)
	}
	poll := directSignalRequest{Action: "probe"}
	if unexpected := signal(low, actors[3], poll, http.StatusOK); unexpected.Mode != "legacy" ||
		unexpected.WSS != nil || unexpected.Key != "" {
		t.Fatal("the non-pilot pair received WSS material")
	}
	mixed := signal(actors[2], low, poll, http.StatusOK)
	if mixed.Mode != "probing" {
		t.Fatal("one-sided WSS capability skipped native UDP probing")
	}
	relay := signal(actors[2], low, directSignalRequest{Action: "fallback", Revision: mixed.Revision}, http.StatusOK)
	if relay.Mode != "relay" || relay.WSS != nil || relay.WSSBindingRevision != 0 {
		t.Fatal("mixed pair did not fall back to server WSS without a peer WSS attempt")
	}
	udp := signal(low, high, poll, http.StatusOK)
	if udp.Mode != "probing" || udp.Attempt == "" || udp.WSSBindingRevision != 0 {
		t.Fatal("WSS skipped the UDP-first stage")
	}
	offerICE := func(from, to directFixtureActor) *directICESignal {
		return &directICESignal{Attempt: udp.Attempt, From: from.grant.Member, To: to.grant.Member,
			Ufrag: "iceFixture", Password: strings.Repeat("p", 24),
			Candidates: []directICECandidate{{Endpoint: netip.AddrPortFrom(directWSSLoopback, 32000), Priority: 1, Foundation: "test"}}}
	}
	signal(low, high, directSignalRequest{Action: "probe", Revision: udp.Revision, ICE: offerICE(low, high)}, http.StatusOK)
	withUDPKey := signal(high, low, directSignalRequest{Action: "probe", Revision: udp.Revision, ICE: offerICE(high, low)}, http.StatusOK)
	if withUDPKey.Key == "" || withUDPKey.Receipt == "" {
		t.Fatal("fixture did not issue UDP material")
	}
	wss := signal(low, high, directSignalRequest{Action: "fallback", Revision: udp.Revision}, http.StatusOK)
	if wss.Mode != "probing_wss" || wss.ICE != nil || wss.Key != "" || wss.Attempt == udp.Attempt ||
		wss.WSSBindingRevision != wss.Revision {
		t.Fatal("peer WSS did not retire the UDP attempt")
	}
	active := exerciseSignedPeerWSS(t, low, high, signal, wss, &withUDPKey)
	fellBack := signal(high, low, directSignalRequest{Action: "fallback", Revision: active.Revision}, http.StatusOK)
	if fellBack.Mode != "relay" || fellBack.Key != "" || fellBack.WSS != nil || fellBack.WSSBindingRevision != 0 {
		t.Fatal("retired WSS attempt did not move into server WSS")
	}
}

// Exercise the application proof, socket data and consent with actual pinned
// peer connections. Earlier UDP material enables cross-carrier negative checks.
func exerciseSignedPeerWSS(t *testing.T, low, high directFixtureActor,
	signal func(directFixtureActor, directFixtureActor, directSignalRequest, int) directSignalReply,
	wss directSignalReply, priorUDP *directSignalReply) directSignalReply {
	t.Helper()
	poll := directSignalRequest{Action: "probe"}
	lowID, lowPin, err := partywss.NewIdentity()
	if err != nil {
		t.Fatal("local WSS identity unavailable")
	}
	highID, highPin, err := partywss.NewIdentity()
	if err != nil {
		t.Fatal("peer WSS identity unavailable")
	}
	lowOffer := directWSSOffer{Attempt: wss.Attempt, Pin: hex.EncodeToString(lowPin[:])}
	highOffer := directWSSOffer{Attempt: wss.Attempt, Pin: hex.EncodeToString(highPin[:])}
	q := func(offer *directWSSOffer) directSignalRequest {
		return directSignalRequest{Action: "probe", Revision: wss.Revision, WSS: offer}
	}
	if first := signal(low, high, q(&lowOffer), http.StatusOK); first.WSS != nil || first.Receipt != "" {
		t.Fatal("partial enrollment leaked proof material")
	}
	highBeforeListen := signal(high, low, q(&highOffer), http.StatusOK)
	lowBeforeListen := signal(low, high, poll, http.StatusOK)
	if highBeforeListen.WSS == nil || lowBeforeListen.WSS == nil || highBeforeListen.WSS.Endpoint != "" ||
		lowBeforeListen.Key == "" || lowBeforeListen.Key != highBeforeListen.Key ||
		(priorUDP != nil && lowBeforeListen.Key == priorUDP.Key) || lowBeforeListen.Receipt != "" || highBeforeListen.Receipt != "" {
		t.Fatal("WSS listening stage had wrong or premature credentials")
	}
	if priorUDP != nil {
		bad := lowOffer
		bad.Endpoint = "192.0.2.12:38080"
		signal(low, high, q(&bad), http.StatusConflict)
	}

	pairKey, err := hex.DecodeString(lowBeforeListen.Key)
	if err != nil || len(pairKey) != 32 {
		t.Fatal("invalid WSS key length")
	}
	var secret [32]byte
	copy(secret[:], pairKey)
	readPeerPin := func(material directSignalReply) partywss.Pin {
		raw, err := hex.DecodeString(material.WSS.Pin)
		if err != nil || len(raw) != 32 {
			t.Fatal("invalid peer certificate pin from server")
		}
		var pin partywss.Pin
		copy(pin[:], raw)
		return pin
	}
	configLow := partywss.Config{
		Route: partywss.Route{Local: low.grant.Member, Peer: high.grant.Member,
			Scope: 81, Epoch: 7, Revision: wss.WSSBindingRevision},
		PairSecret: secret, Identity: lowID, PeerPin: readPeerPin(lowBeforeListen),
	}
	configHigh := partywss.Config{
		Route: partywss.Route{Local: high.grant.Member, Peer: low.grant.Member,
			Scope: 81, Epoch: 7, Revision: wss.WSSBindingRevision},
		PairSecret: secret, Identity: highID, PeerPin: readPeerPin(highBeforeListen),
	}
	listener, err := partywss.Listen(configLow, "")
	if err != nil {
		t.Fatal("actual WSS listener unavailable")
	}
	defer listener.Close()
	address, err := url.Parse(listener.URL())
	if err != nil {
		t.Fatal("actual WSS endpoint unavailable")
	}
	lowOffer.Endpoint = address.Host
	lowReady := signal(low, high, q(&lowOffer), http.StatusOK)
	highReady := signal(high, low, poll, http.StatusOK)
	if lowReady.Receipt == "" || highReady.Receipt == "" || highReady.WSS.Endpoint != address.Host ||
		lowReady.WSS.Pin != hex.EncodeToString(highPin[:]) || highReady.WSS.Pin != hex.EncodeToString(lowPin[:]) {
		t.Fatal("actual endpoint and pins were not paired")
	}
	if priorUDP != nil {
		moved := lowOffer
		moved.Endpoint = "127.0.0.1:1"
		if moved.Endpoint != address.Host {
			signal(low, high, q(&moved), http.StatusConflict)
		}
		signal(high, low, directSignalRequest{Action: "installed", Revision: wss.Revision}, http.StatusConflict)
		signal(high, low, directSignalRequest{Action: "verified", Revision: wss.Revision,
			Receipt: highReady.Receipt}, http.StatusConflict)
		signal(high, low, directSignalRequest{Action: "verified", Revision: priorUDP.Revision,
			Receipt: priorUDP.Receipt}, http.StatusConflict)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	fromHigh, err := partywss.Dial(ctx, configHigh, listener.URL())
	if err != nil {
		t.Fatal("actual WSS dial failed")
	}
	defer fromHigh.Close()
	fromLow, err := listener.Accept(ctx)
	if err != nil {
		t.Fatal("actual WSS accept failed")
	}
	defer fromLow.Close()
	if fromLow.Send([]byte(lowReady.Receipt)) != nil || fromHigh.Send([]byte(highReady.Receipt)) != nil {
		t.Fatal("WSS receipt exchange failed")
	}
	seenByLow, err := fromLow.Receive(ctx)
	if err != nil {
		t.Fatal("low did not receive peer WSS proof")
	}
	seenByHigh, err := fromHigh.Receive(ctx)
	if err != nil {
		t.Fatal("high did not receive peer WSS proof")
	}
	lowProved := signal(low, high, directSignalRequest{Action: "verified", Revision: wss.Revision, Receipt: string(seenByLow)}, http.StatusOK)
	if lowProved.Mode != "probing_wss" {
		t.Fatal("only one WSS proof unlocked installation")
	}
	installedView := signal(high, low, directSignalRequest{Action: "verified", Revision: wss.Revision, Receipt: string(seenByHigh)}, http.StatusOK)
	if installedView.Mode != "installing_wss" || installedView.Revision == wss.Revision ||
		installedView.WSSBindingRevision != wss.WSSBindingRevision {
		t.Fatal("WSS installation did not preserve the socket binding revision")
	}
	firstInstall := signal(low, high, directSignalRequest{Action: "installed", Revision: installedView.Revision}, http.StatusOK)
	if firstInstall.Mode != "installing_wss" {
		t.Fatal("only one WSS installation unlocked game data")
	}
	active := signal(high, low, directSignalRequest{Action: "installed", Revision: installedView.Revision}, http.StatusOK)
	if active.Mode != "direct_wss" || active.Revision == installedView.Revision ||
		active.WSSBindingRevision != wss.WSSBindingRevision || active.Key != "" {
		t.Fatal("WSS data gate did not commit both sides")
	}
	// A consent receipt must be issued after the commit, including on a coarse Windows clock.
	time.Sleep(2 * time.Millisecond)
	activeLow := signal(low, high, poll, http.StatusOK)
	if activeLow.Mode != active.Mode || activeLow.Revision != active.Revision {
		t.Fatal("both sides did not obtain the committed WSS revision")
	}
	ack := []byte{0, 1, 2, 3, 4, 5, 6, 7}
	game := bytes.Repeat([]byte{0x30}, partywss.MaxNative)
	if fromLow.Send(ack) != nil || fromHigh.Send(game) != nil {
		t.Fatal("actual WSS data carrier failed")
	}
	left, leftErr := fromLow.Receive(ctx)
	right, rightErr := fromHigh.Receive(ctx)
	if leftErr != nil || rightErr != nil || !bytes.Equal(left, game) || !bytes.Equal(right, ack) {
		t.Fatal("WSS data path did not preserve datagram boundaries and bytes")
	}
	if activeLow.Receipt == "" || fromLow.Send([]byte(activeLow.Receipt)) != nil {
		t.Fatal("active WSS consent receipt not delivered")
	}
	consent, err := fromHigh.Receive(ctx)
	if err != nil {
		t.Fatal("peer WSS consent was unavailable")
	}
	renew := directSignalRequest{Action: "consent", Revision: active.Revision, Receipt: string(consent)}
	if renewed := signal(high, low, renew, http.StatusOK); renewed.Mode != "direct_wss" {
		t.Fatal("current, actually received peer WSS consent did not keep the path available")
	}
	if priorUDP != nil {
		signal(high, low, renew, http.StatusConflict)
	}
	return active
}
