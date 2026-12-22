package main

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

func availableLAN(t *testing.T) netip.Addr {
	t.Helper()
	interfaces, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal("can not enumerate local IPv4 addresses")
	}
	for _, addr := range interfaces {
		prefix, err := netip.ParsePrefix(addr.String())
		if err != nil {
			continue
		}
		ip := prefix.Addr()
		if ip.Is4() && ip.IsPrivate() && !ip.IsLoopback() {
			return ip
		}
	}
	t.Skip("host has no private IPv4 interface")
	return netip.Addr{}
}

func reserveExactLAN(t *testing.T, ip netip.Addr) [2]netip.AddrPort {
	t.Helper()
	var out [2]netip.AddrPort
	for i := range out {
		socket, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
		if err != nil {
			t.Fatal("can not reserve this host's private UDP endpoint")
		}
		defer socket.Close()
		out[i] = socket.LocalAddr().(*net.UDPAddr).AddrPort()
	}
	return out
}

func connectExactLANFixture(t *testing.T, h *serviceHarness, g sessionGrant, offer, approved bool) {
	t.Helper()
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+g.Token)
	headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
	headers.Set(directSignalHeader, directSignalProfile)
	if offer {
		headers.Set(directSignalHeader, directLANProfile)
		headers.Set(directLANHeader, directLANProfile)
	}
	url := strings.Replace(h.http.URL, "https:", "wss:", 1) + "/v1/edge"
	conn, reply, err := h.dial.DialContext(context.Background(), url, headers)
	if err != nil {
		t.Fatal("private TLS edge upgrade failed")
	}
	t.Cleanup(func() { _ = conn.Close() })
	if (reply.Header.Get(directLANHeader) == directLANProfile) != approved ||
		(reply.Header.Get(directSignalHeader) == directSignalProfile) != approved {
		t.Fatal("private TLS offer/echo mismatch")
	}
	await(t, func() bool { return h.s.registry.lookup(g.Member).connected.Load() })
}

func TestExactLANApprovedPrivateNICAndSameTeamSignedICE(t *testing.T) {
	ip := availableLAN(t)
	endpoints := reserveExactLAN(t, ip)
	h, client := directTLSFixturePolicyAt(t, true, nil, ip)
	h.s.directParty.lanEndpoints = map[uint32]netip.AddrPort{1: endpoints[0], 2: endpoints[1]}
	fixture := make([]directFixtureActor, 4)
	var scope []Member
	for i := range fixture {
		account := uint32(i + 1)
		g := h.grant(account)
		h.bind(g, account, 100+account, 10+account, 1)
		connectExactLANFixture(t, h, g, i != 2, i < 2)
		fixture[i] = directFixtureActor{g, 100 + account, 20 + account}
		scope = append(scope, Member{ID: g.Member, Scope: 81, Epoch: 7, Active: true})
	}
	if code, _ := h.routes(scope, nil); code != http.StatusOK {
		t.Fatal("test authority")
	}
	h.s.registry.mu.RLock()
	version := h.s.registry.view
	h.s.registry.mu.RUnlock()
	for _, side := range fixture {
		report := nativeReport{Actor: side.actor, Socket: 19, Port: 32000, Context: side.ctx, Installed: version}
		r := directSignedRequest(t, h.http.URL, "/v1/edge/report", side.grant, report)
		directExpectResponse(t, h.client, r, 1, http.StatusOK)
	}
	signal := func(i, j int, q directSignalRequest, st int, offered bool) directSignalReply {
		t.Helper()
		local, peer := fixture[i], fixture[j]
		if q.Scope == 0 {
			q.Scope = 81
		}
		q.Epoch, q.Context, q.View, q.Peer = 7, local.ctx, version, peer.grant.Member
		r := directSignedRequest(t, h.http.URL, directSignalPath, local.grant, q)
		if offered {
			r.Header.Set(directLANHeader, directLANProfile)
		}
		return directExpectResponse(t, client, r, 2, st)
	}
	q := directSignalRequest{Action: "probe"}
	if legacy := signal(0, 2, q, http.StatusOK, true); legacy.Mode != "legacy" || legacy.LAN != nil || legacy.Key != "" {
		t.Fatal("same-team older client was exposed to LAN or changed from legacy")
	}
	signal(3, 0, q, http.StatusNotFound, true)
	signal(0, 1, q, http.StatusNotFound, false)
	signal(0, 1, directSignalRequest{Action: "probe", Scope: 82}, http.StatusConflict, true)
	start := signal(0, 1, q, http.StatusOK, true)
	if start.LAN == nil || start.LAN.Local != endpoints[0] || start.LAN.Peer != endpoints[1] || start.Mode != "probing" {
		t.Fatal("private TLS did not yield exact team endpoint grants")
	}
	for _, wrong := range []netip.AddrPort{endpoints[1], netip.AddrPortFrom(ip, endpointOtherPort(endpoints[0].Port()))} {
		rejected := directICESignal{
			Attempt: start.Attempt, From: fixture[0].grant.Member, To: fixture[1].grant.Member,
			Ufrag: "fixture", Password: "FixturePasswordFixture",
			Candidates: []directICECandidate{{Endpoint: wrong, Priority: 1, Foundation: "1"}},
		}
		signal(0, 1, directSignalRequest{Action: "probe", Revision: start.Revision, ICE: &rejected}, http.StatusConflict, true)
	}
	signal(0, 1, directSignalRequest{Action: "verified", Revision: start.Revision,
		Receipt: "00112233445566778899aabbccddeeff"}, http.StatusConflict, true)
	req := func(i int, q directSignalRequest) directSignalReply { return signal(i, 1-i, q, http.StatusOK, true) }
	result := exerciseSignedPeerICE(t, fixture, req)
	if result.LAN == nil {
		t.Fatal("ICE/HMAC proof did not retain exact endpoint binding")
	}
	if fallback := req(1, directSignalRequest{Action: "fallback", Revision: result.Revision}); fallback.Mode != "relay" || fallback.LAN != nil {
		t.Fatal("ended LAN attempt did not return to formal WSS fallback")
	}
	t.Log("two userspace endpoints on one real private NIC, TLS + ICE + HMAC, original game lengths 8 and 8192 verified on actual UDP")
}

func endpointOtherPort(port uint16) uint16 {
	if port == 65535 {
		return port - 1
	}
	return port + 1
}

func TestExactLANPolicyRejectsBroadOrThirdEndpoint(t *testing.T) {
	for _, invalid := range []string{
		`{"peers":[{"account":1,"endpoint":"127.0.0.1:40000"},{"account":2,"endpoint":"10.2.0.2:40000"}]}`,
		`{"peers":[{"account":1,"endpoint":"192.0.2.1:40000"},{"account":2,"endpoint":"10.2.0.2:40000"}]}`,
		`{"peers":[{"account":1,"endpoint":"10.2.0.1:40000"},{"account":2,"endpoint":"10.2.0.1:40000"}]}`,
		`{"peers":[{"account":1,"endpoint":"10.2.0.1:40000"},{"account":2,"endpoint":"10.2.0.2:40000"},{"account":3,"endpoint":"10.2.0.3:40000"}]}`,
	} {
		if _, err := loadExactLAN([]byte(invalid)); err == nil {
			t.Fatal("invalid LAN approval passed")
		}
	}
	policy, err := loadExactLAN([]byte(`{"peers":[{"account":1,"endpoint":"10.2.0.1:40000"},{"account":2,"endpoint":"10.2.0.2:40000"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	controller := newDirectController(false)
	controller.lanEndpoints = policy
	if _, ok := controller.exactLANSource(1, "10.2.0.3:32340"); ok {
		t.Fatal("other local NIC accepted")
	}
	if _, ok := controller.exactLANSource(1, "10.2.0.1:32340"); !ok {
		t.Fatal("exact LAN address denied")
	}
	if _, ok := controller.exactLANSource(3, "10.2.0.1:32340"); ok {
		t.Fatal("unapproved account accepted")
	}
	a := &relaySession{owner: binding{Account: 1}, directLAN: true, directSource: policy[1].Addr(), directIngress: netip.MustParseAddr("192.0.2.1")}
	b := &relaySession{owner: binding{Account: 2}, directLAN: true, directSource: policy[2].Addr(), directIngress: a.directIngress}
	if pair, ok := controller.exactLANPair(a, b); !ok || pair.Local != policy[1] || pair.Peer != policy[2] {
		t.Fatal("approved LAN pair behind a hosted relay was denied")
	}
	b.directIngress = netip.MustParseAddr("192.0.2.2")
	if _, ok := controller.exactLANPair(a, b); ok {
		t.Fatal("hosted relay accepted different ingress addresses")
	}
	b.directIngress = a.directIngress
	b.directLAN = false
	if _, ok := controller.exactLANPair(a, b); ok {
		t.Fatal("single-sided participation allowed")
	}
	b.directLAN = true
	b.directSource = a.directSource
	if _, ok := controller.exactLANPair(a, b); ok {
		t.Fatal("incorrect bound endpoint accepted")
	}
}
