package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type onlyFixture struct {
	*serviceHarness
	h2     *http.Client
	actors []directFixtureActor
	edges  []*testEdge
	view   uint64
}

func newOnlyFixture(t *testing.T, enabled bool, offers ...string) *onlyFixture {
	return newPeerMonitorFixture(t, enabled, false, offers...)
}
func newPeerMonitorFixture(t *testing.T, enabled, recovery bool, offers ...string) *onlyFixture {
	t.Helper()
	// The first two synthetic accounts are deliberately outside this pilot.
	h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{3: true, 4: true})
	if enabled {
		h.s.enablePeerOnly(true, true, true, true)
		if recovery {
			h.s.peerRecovery = true
		}
	}
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("loopback unavailable")
	}
	if err = h.s.attachUDP(listener, listener.LocalAddr().String()); err != nil {
		listener.Close()
		t.Fatal("loopback setup")
	}
	f := &onlyFixture{serviceHarness: h, h2: h2}
	var roster []Member
	for i, offer := range offers {
		account := uint32(i + 1)
		grant := h.grant(account)
		h.bind(grant, account, account+100, account+10, 1)
		headers := http.Header{}
		headers.Set("Authorization", "Bearer "+grant.Token)
		headers.Set(directSignalHeader, directSignalProfile)
		headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
		headers.Set(independentControlHeader, independentControlProfile)
		headers.Set(managedRelayWireHeader, managedRelayWireProfile)
		headers.Set(directWSSHeader, directWSSProfile)
		headers.Set(readyWSSHeader, readyWSSProfile)
		headers.Set(udpPackHeader, udpPackProfile)
		room := offer == "room"
		if room || offer == "room-duplicate" {
			headers.Set(peerRoomHeader, peerRoomProfile)
			headers.Set(peerCodecHeader, peerCodecProfile)
			if !room {
				headers.Add(peerRoomHeader, peerRoomProfile)
				headers.Add(peerCodecHeader, peerCodecProfile)
			}
			offer = "bundle"
		}
		media := offer == "bundle"
		switch offer {
		case "bundle", "duplicate-media", "bad-media":
			headers.Set(peerMediaHeader, peerMediaProfile)
			if offer == "duplicate-media" {
				headers.Add(peerMediaHeader, peerMediaProfile)
			} else if offer == "bad-media" {
				headers.Set(peerMediaHeader, "unknown")
			}
			offer = peerOnlyProfile
		}
		if offer != "" {
			headers.Set(peerOnlyHeader, offer)
		}
		if recovery {
			headers.Set(peerRecoveryHeader, "v1")
		}
		if offer == "duplicate" {
			headers.Set(peerOnlyHeader, peerOnlyProfile)
			headers.Add(peerOnlyHeader, peerOnlyProfile)
		}
		if offer == "no-wire" {
			headers.Set(peerOnlyHeader, peerOnlyProfile)
			headers.Del(managedRelayWireHeader)
		}
		socket, res, err := h.dial.DialContext(context.Background(), strings.Replace(h.http.URL, "https:", "wss:", 1)+"/v1/edge", headers)
		if err != nil {
			t.Fatal("handshake failed")
		}
		t.Cleanup(func() { socket.Close() })
		accepted := enabled && offer == peerOnlyProfile
		if (res.Header.Get(peerRoomHeader) == peerRoomProfile) != (accepted && room && recovery) || (res.Header.Get(peerCodecHeader) == peerCodecProfile) != (accepted && room && media) {
			t.Fatal("unexpected room or codec negotiation")
		}
		if (res.Header.Get(peerMediaHeader) == peerMediaProfile) != (accepted && media) {
			t.Fatal("unexpected media answer")
		}
		if (res.Header.Get(peerOnlyHeader) == peerOnlyProfile) != accepted {
			t.Fatal("unexpected peer-only answer")
		}
		if enabled {
			if (res.Header.Get(directSignalHeader) == directSignalProfile) != accepted ||
				(res.Header.Get(directWSSHeader) == directWSSProfile) != accepted ||
				res.Header.Get(udpPackHeader) != "" || res.Header.Get(readyWSSHeader) != "" {
				t.Fatal("capability isolation")
			}
		}
		await(t, func() bool { return h.s.registry.lookup(grant.Member).connected.Load() })
		secret, _ := hex.DecodeString(grant.Secret)
		label := fmt.Sprintf("product/boot-%s/member-%d", grant.Boot, grant.Member)
		edge := &testEdge{g: grant, c: socket, up: newCodec(secret, label+"/to-relay", grant.Session, 1, grant.MTU, &Budget{limit: 1 << 20}),
			down: newCodec(secret, label+"/from-relay", grant.Session, 1, grant.MTU, &Budget{limit: 1 << 20})}
		f.edges = append(f.edges, edge)
		f.actors = append(f.actors, directFixtureActor{grant, account + 100, account + 20})
		roster = append(roster, Member{ID: grant.Member, Scope: 81, Epoch: 7, Active: true})
		state := h.s.statusFor([]uint32{grant.Member})
		sessions := state["sessions"].([]map[string]any)
		if state["direct_party_peer_only"] != enabled || len(sessions) != 1 || sessions[0]["peer_only"] != accepted {
			t.Fatal("session readiness")
		}
	}
	if len(roster) > 1 {
		if code, _ := h.routes(roster, nil); code != http.StatusOK {
			t.Fatal("route authorization")
		}
		h.s.registry.mu.RLock()
		f.view = h.s.registry.view
		h.s.registry.mu.RUnlock()
		for _, actor := range f.actors {
			f.refresh(t, actor)
		}
	}
	return f
}
func (f *onlyFixture) refresh(t *testing.T, a directFixtureActor) {
	t.Helper()
	report := nativeReport{Actor: a.actor, Socket: 19, Port: 32000, Context: a.ctx, Installed: f.view}
	directExpectResponse(t, f.h2, directSignedRequest(t, f.http.URL, "/v1/edge/report", a.grant, report), 2, http.StatusOK)
}
func (f *onlyFixture) signal(t *testing.T, a, b directFixtureActor, q directSignalRequest, code int) directSignalReply {
	t.Helper()
	q.Peer, q.Scope, q.Epoch, q.View, q.Context = b.grant.Member, 81, 7, f.view, a.ctx
	return directExpectResponse(t, f.h2, directSignedRequest(t, f.http.URL, directSignalPath, a.grant, q), 2, code)
}
func checkOnlyProbe(t *testing.T, e *testEdge) {
	t.Helper()
	data := bytes.Repeat([]byte{17}, 64)
	frames, err := e.up.encodeTransport(e.g.Member, e.g.Member, ^uint64(0), 1, data, 2, false)
	if err != nil || e.c.WriteMessage(websocket.BinaryMessage, frames[0]) != nil || !bytes.Equal(e.receive(t), data) {
		t.Fatal("authenticated probe unavailable")
	}
}
func TestPeerOnlyMixedAndSolo(t *testing.T) {
	solo := newOnlyFixture(t, true, "")
	checkOnlyProbe(t, solo.edges[0])
	f := newOnlyFixture(t, true, "v1", "", "duplicate", "no-wire")
	for _, e := range f.edges {
		checkOnlyProbe(t, e)
	}
	for _, other := range f.actors[1:] {
		reply := f.signal(t, f.actors[0], other, directSignalRequest{Action: "probe"}, http.StatusOK)
		checkOnlyTerminal(t, reply, "incompatible")
	}
	old := newOnlyFixture(t, false, "v1")
	checkOnlyProbe(t, old.edges[0])
}
func TestPeerOnlyDirectSignedPlayers(t *testing.T) {
	f := newOnlyFixture(t, true, "v1", "v1")
	signal := func(a, b directFixtureActor, q directSignalRequest, code int) directSignalReply {
		t.Helper()
		time.Sleep(80 * time.Millisecond)
		f.refresh(t, a)
		f.refresh(t, b)
		return f.signal(t, a, b, q, code)
	}
	a, b := f.actors[0], f.actors[1]
	udp := exerciseSignedPeerICE(t, f.actors, func(i int, q directSignalRequest) directSignalReply {
		return signal(f.actors[i], f.actors[1-i], q, http.StatusOK)
	})
	if udp.Mode != "direct" {
		t.Fatal("UDP not committed")
	}
	trial := signal(a, b, directSignalRequest{Action: "fallback", Revision: udp.Revision}, http.StatusOK)
	if trial.Mode != "probing_wss" {
		t.Fatal("WSS probe not started")
	}
	tls := exerciseSignedPeerWSS(t, a, b, signal, trial, nil)
	if tls.Mode != "direct_wss" {
		t.Fatal("WSS not committed")
	}
	retired := signal(b, a, directSignalRequest{Action: "fallback", Revision: tls.Revision}, http.StatusOK)
	checkOnlyTerminal(t, retired, "unavailable")
	checkOnlyTerminal(t, signal(a, b, directSignalRequest{Action: "probe"}, http.StatusOK), "unavailable")
	teams := f.s.trafficPage(0)["teams"].([]teamSample)
	if len(teams) != 1 || teams[0].Pairs["unavailable"] != 1 {
		t.Fatal("terminal status exposed a relay path")
	}
	if retired.Key != "" || retired.WSS != nil || retired.ICE != nil || retired.RetryAllowed {
		t.Fatal("retired material")
	}
	if f.s.nativeForwarded.Load() != 0 {
		t.Fatal("unexpected game relay")
	}
	events := f.s.peerMetrics.snapshot()
	for _, k := range []string{"udp_verified", "udp_active_committed", "udp_active_fallback", "wss_verified", "wss_active_committed", "wss_active_fallback"} {
		if events[k] != 1 {
			t.Errorf("expected exactly one %s, got %d", k, events[k])
		}
	}
	t.Log("real peer UDP and WSS both delivered; relay native count 0")
}
func checkOnlyTerminal(t *testing.T, r directSignalReply, mode string) {
	t.Helper()
	if r.Mode != mode || r.Peer == 0 || r.Scope != 81 || r.Epoch != 7 || r.Revision == 0 || r.ValidForMS <= 0 || r.ValidForMS > 6000 ||
		r.ICE != nil || r.WAN != nil || r.WSS != nil || r.LAN != nil || r.Internet != nil ||
		r.Attempt != "" || r.Key != "" || r.Receipt != "" || r.PairWire != "" || r.MaterialsUnchanged || r.OrderedReliable || r.RetryAllowed {
		t.Fatal("unexpected terminal signal")
	}
}
func TestPeerOnlyFour(t *testing.T) {
	f := newOnlyFixture(t, true, "v1", "v1", "v1", "v1")
	for _, pair := range [][2]int{{0, 1}, {2, 3}, {0, 2}, {1, 3}, {0, 3}, {1, 2}} {
		actors := []directFixtureActor{f.actors[pair[0]], f.actors[pair[1]]}
		f.refresh(t, actors[0])
		f.refresh(t, actors[1])
		active := exerciseSignedPeerICE(t, actors, func(i int, q directSignalRequest) directSignalReply {
			return f.signal(t, actors[i], actors[1-i], q, http.StatusOK)
		})
		if active.Mode != "direct" {
			t.Fatal("missing direct pair")
		}
		time.Sleep(100 * time.Millisecond)
	}
	teams := f.s.trafficPage(0)["teams"].([]teamSample)
	if len(teams) != 1 || teams[0].Eligible != 4 || teams[0].Pairs["peer_udp"] != 6 || f.s.nativeForwarded.Load() != 0 {
		t.Fatal("four-player direct readiness")
	}
	t.Log("4 peer-only actors, 6 real ICE pairs, 0 server native forwards")
}

func TestPeerOnlyDiscoveryIndependent(t *testing.T) {
	f := newOnlyFixture(t, true, "v1", "v1")
	_ = prepareManagedUDP(t, f.serviceHarness, f.h2, f.actors[0], f.edges[0])
	s := f.s.registry.lookup(f.actors[0].grant.Member)
	now := time.Now()
	first := s.transport(81, 7, now)
	if first.Mode != "wss" || first.Failed || first.Revision == 0 || s.failTransport(first) {
		t.Fatal("selected server media route")
	}
	if s.transport(81, 7, now.Add(10*time.Second)) != first {
		t.Fatal("idle UDP selection affected discovery")
	}
	state, _, _, _, _ := f.s.edgeState(s)
	if state["udp_endpoint"] == "" || state["active"] != true {
		t.Fatal("lost discovery or authority")
	}
}
func TestPeerOnlyDataPaths(t *testing.T) {
	for _, profile := range []string{"", "v1"} {
		t.Run(map[bool]string{true: "legacy", false: "negotiated"}[profile == ""], func(t *testing.T) {
			f := newOnlyFixture(t, true, profile, profile)
			peers := []managedUDPTestPeer{prepareManagedUDP(t, f.serviceHarness, f.h2, f.actors[0], f.edges[0]), prepareManagedUDP(t, f.serviceHarness, f.h2, f.actors[1], f.edges[1])}
			for i, e := range f.edges {
				peer := f.edges[1-i]
				for _, rev := range []uint64{0, 9} {
					h := Header{Session: e.g.Session, Source: e.g.Member, Target: peer.g.Member, Kind: 1, Scope: 81, Epoch: 7, PairRevision: rev}
					data := []byte("game-one")
					frames, err := e.up.encodeProfile(h.Source, h.Target, h.Scope, h.Epoch, rev, data, 1, false, false)
					if err != nil || e.c.WriteMessage(websocket.BinaryMessage, frames[0]) != nil {
						t.Fatal("WSS send")
					}
					frames, err = e.up.encodeProfile(h.Source, h.Target, h.Scope, h.Epoch, rev, data, 1, false, false)
					if err != nil {
						t.Fatal("UDP encode")
					}
					if _, err = peers[i].conn.Write(frames[0]); err != nil {
						t.Fatal("UDP send")
					}
					s := f.s.registry.lookup(peer.g.Member)
					if err = f.s.writeFrames(nil, s, Packet{H: h, At: time.Now(), Data: data}); err != errAttemptPath {
						t.Fatal("legacy queue egress")
					}
					if _, ok := f.s.fenceManagedRelayWire(s, h, true, time.Now()); ok {
						t.Fatal("managed authorization")
					}
					if target, _ := f.s.managedUDPRoute(f.s.registry.lookup(e.g.Member), h, peers[i].conn.LocalAddr().(*net.UDPAddr), time.Now()); target != nil {
						t.Fatal("managed UDP egress")
					}
				}
			}
			await(t, func() bool { counts := f.s.peerOnlyStatus(); return counts["udp_in"] == 4 && counts["out"] == 4 })
			for i, e := range f.edges {
				checkOnlyProbe(t, e)
				touchManagedUDPProbes(t, peers[i], e.g.Member)
			}
			counts := f.s.peerOnlyStatus()
			expect := uint64(4)
			if profile == "" {
				expect = 2
			} // v4 was already refused before data authorization.
			if counts["wss_in"] != expect {
				t.Fatal("unexpected WSS admission", counts)
			}
			traffic := &f.s.registry.authority.traffic
			if traffic.total.udpGame.snapshot() != (byteSnapshot{}) || traffic.total.wssGame.snapshot() != (byteSnapshot{}) ||
				f.s.nativeForwarded.Load() != 0 || f.s.udp.nativeSent.Load() != 0 || f.s.udp.nativeReceived.Load() != 0 {
				t.Fatal("native traffic escaped")
			}
			t.Log("both directions, WSS and UDP native bytes 0; 64/512/8192 probe echo intact")
		})
	}
}
