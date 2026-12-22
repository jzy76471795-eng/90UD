package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"partyrelay/directparty"
	"testing"
	"time"
)

type renewGate struct{ entered, release chan struct{} }

func newRenewGate() renewGate {
	return renewGate{make(chan struct{}), make(chan struct{})}
}

func (g renewGate) wait(t *testing.T) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(time.Second):
		t.Fatal("fixture request did not reach hold point")
	}
}

func attachGuardedTestUDP(t *testing.T, h *serviceHarness) {
	t.Helper()
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("fixture UDP listener failed")
	}
	if err := h.s.attachUDP(listener, listener.LocalAddr().String()); err != nil {
		listener.Close()
		t.Fatal("fixture UDP service failed")
	}
}

func guardedTestState(t *testing.T, base string, grant sessionGrant, advertise bool) *http.Request {
	t.Helper()
	signed := directSignedRequest(t, base, "/v1/edge/state", grant, nil)
	r, err := http.NewRequest(http.MethodGet, signed.URL.String(), nil)
	if err != nil {
		t.Fatal("fixture state request failed")
	}
	secret, err := hex.DecodeString(grant.Secret)
	if err != nil {
		t.Fatal("fixture grant failed")
	}
	r.Header = signed.Header
	r.Header.Set(udpExtendedHeader, udpExtendedPolicy)
	r.Header.Set(steadyUDPProbeHeader, steadyUDPProbePolicy)
	r.Header.Set(udpBudgetHeader, udpBudgetPolicy)
	r.Header.Set(edgeStateCacheHeader, edgeStateCachePolicy)
	if advertise {
		r.Header.Set(udpGuardedRenewHeader, udpGuardedRenewPolicy)
	}
	signRequest(r, nil, derive(secret, "product/edge-http"), "edge-v1")
	return r
}

func guardedTestRequest(t *testing.T, base string, grant sessionGrant, renewal udpGuardedRenewRequest) *http.Request {
	t.Helper()
	r := directSignedRequest(t, base, udpGuardedRenewPath, grant, renewal)
	r.Header.Set(udpGuardedRenewHeader, udpGuardedRenewPolicy)
	if renewal.Peer == 0 {
		r.Header.Set(steadyUDPProbeHeader, steadyUDPProbePolicy)
		r.Header.Set(udpBudgetHeader, udpBudgetPolicy)
	}
	return r
}

func expectGuardedRenew(t *testing.T, client *http.Client, req *http.Request, proto, status int) {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("guarded renewal request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != status || resp.ProtoMajor != proto {
		t.Fatalf("guarded renewal got HTTP/%d %d, want HTTP/%d %d", resp.ProtoMajor, resp.StatusCode, proto, status)
	}
	if status == http.StatusOK {
		var result struct{ Selected bool }
		if resp.Header.Get(udpGuardedRenewHeader) != udpGuardedRenewPolicy ||
			resp.Header.Get("Cache-Control") != "no-store" ||
			json.NewDecoder(resp.Body).Decode(&result) != nil || !result.Selected {
			t.Fatal("invalid guarded renewal response")
		}
	}
}

func TestGuardedRenewSignedHTTPSDoesNotWaitForStateAndRejectsLateAuthority(t *testing.T) {
	stateGate, lateGate := newRenewGate(), newRenewGate()
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var gate renewGate
			switch r.Header.Get("X-Loopback-Renewal-Fixture") {
			case "hold-state":
				gate = stateGate
			case "hold-renew":
				gate = lateGate
			}
			if gate.entered != nil {
				close(gate.entered)
				select {
				case <-gate.release:
				case <-r.Context().Done():
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
	h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{1: true, 2: true}, wrap)
	checkStatus := func(want bool) {
		t.Helper()
		status, raw := h.control(http.MethodGet, "/v1/control/status", nil)
		var health struct {
			Guarded *bool `json:"udp_guarded_renew_v1"`
		}
		if status != http.StatusOK || json.Unmarshal(raw, &health) != nil ||
			health.Guarded == nil || *health.Guarded != want {
			t.Fatal("guarded renewal health capability was not accurate")
		}
	}
	checkStatus(false)
	attachGuardedTestUDP(t, h)
	checkStatus(true)
	fixture, edges, view := newManagedRelayFixture(t, h, false)
	member := fixture[0]
	_ = prepareManagedUDP(t, h, h2, member, edges[0])
	s := h.s.registry.lookup(member.grant.Member)
	rows := make([]Member, 0, len(fixture))
	for _, actor := range fixture {
		rows = append(rows, Member{ID: actor.grant.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, Active: true})
	}
	if status, _ := h.routesWithBudget(rows, nil, true); status != http.StatusOK {
		t.Fatal("fixture could not publish current UDP budget")
	}
	base := h.http.URL
	fetch := func(advertise bool, etag string, status int) (remoteView, string) {
		t.Helper()
		q := guardedTestState(t, base, member.grant, advertise)
		if etag != "" {
			q.Header.Set("If-None-Match", etag)
		}
		resp, err := h2.Do(q)
		if err != nil {
			t.Fatal("state HTTPS failed")
		}
		defer resp.Body.Close()
		if resp.StatusCode != status || resp.ProtoMajor != 2 ||
			(resp.Header.Get(udpGuardedRenewHeader) == udpGuardedRenewPolicy) != advertise {
			t.Fatalf("state profile or status mismatch: %d", resp.StatusCode)
		}
		var result remoteView
		if status == http.StatusOK && json.NewDecoder(resp.Body).Decode(&result) != nil {
			t.Fatal("invalid route state")
		}
		return result, resp.Header.Get("ETag")
	}
	fetch(false, "", http.StatusOK)
	state, etag := fetch(true, "", http.StatusOK)
	if etag == "" || state.Version != view || state.Transport.Mode != "udp" || state.Transport.Revision == 0 {
		t.Fatal("state did not describe the established authorized UDP attempt")
	}
	fetch(true, etag, http.StatusNotModified)

	s.udp.mu.Lock()
	generation := s.udp.generation
	s.udp.mu.Unlock()
	start := directSignedRequest(t, base, "/v1/edge/udp/select", member.grant, map[string]any{
		"generation": generation, "enabled": true,
	})
	start.Header.Set(steadyUDPProbeHeader, steadyUDPProbePolicy)
	start.Header.Set(udpBudgetHeader, udpBudgetPolicy)
	directExpectResponse(t, h2, start, 2, http.StatusOK)
	renewal := udpGuardedRenewRequest{
		Generation: generation, Scope: wssFixtureScope, Epoch: wssFixtureEpoch,
		Revision: state.Transport.Revision, View: view,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	schedule := func(q *http.Request, mark string) <-chan int {
		out := make(chan int, 1)
		q = q.WithContext(ctx)
		q.Header.Set("X-Loopback-Renewal-Fixture", mark)
		go func() {
			resp, err := h2.Do(q)
			if err != nil {
				out <- 0
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			out <- resp.StatusCode
		}()
		return out
	}
	stateDone := schedule(guardedTestState(t, base, member.grant, true), "hold-state")
	stateGate.wait(t)
	renew := guardedTestRequest(t, base, member.grant, renewal)
	expectGuardedRenew(t, h2, renew, 2, http.StatusOK)
	select {
	case <-stateDone:
		t.Fatal("held state finished before the independent renewal")
	default:
	}
	close(stateGate.release)
	if status := <-stateDone; status != http.StatusOK {
		t.Fatal("held signed state did not finish")
	}

	replay := renew.Clone(context.Background())
	replay.Body, _ = renew.GetBody()
	expectGuardedRenew(t, h2, replay, 2, http.StatusUnauthorized)
	foreign := guardedTestRequest(t, base, member.grant, renewal)
	foreign.Header.Del("X-Relay-MAC")
	expectGuardedRenew(t, h2, foreign, 2, http.StatusUnauthorized)
	expectGuardedRenew(t, h.client, guardedTestRequest(t, base, member.grant, renewal), 1, http.StatusOK)

	s.udp.mu.Lock()
	at := s.udp.selectedAt
	s.udp.mu.Unlock()
	oldDone := schedule(guardedTestRequest(t, base, member.grant, renewal), "hold-renew")
	lateGate.wait(t)
	for i := range rows {
		rows[i].Scope++
		rows[i].Epoch++
	}
	if status, _ := h.routesWithBudget(rows, nil, true); status != http.StatusOK {
		t.Fatal("fixture could not publish a fresh team generation")
	}
	close(lateGate.release)
	if status := <-oldDone; status != http.StatusConflict {
		t.Fatalf("delayed old epoch was not fenced: %d", status)
	}
	s.udp.mu.Lock()
	unchanged := s.udp.selectedAt.Equal(at)
	s.udp.mu.Unlock()
	if !unchanged {
		t.Fatal("rejected stale renewal changed the selection timestamp")
	}
}

func TestGuardedManagedUDPRenewsOnlyCurrentPairAndSide(t *testing.T) {
	exerciseManagedRelayTransition(t, false, true)
}

func exerciseManagedGuardedRenew(t *testing.T, h *serviceHarness, h2 *http.Client, actors []directFixtureActor,
	peers [2]managedUDPTestPeer, view, oldRevision, revision uint64, send func(int, uint64, []byte)) {
	t.Helper()
	team := directparty.Team{Scope: wssFixtureScope, Epoch: wssFixtureEpoch}
	pair := directparty.Pair{Low: actors[0].grant.Member, High: actors[1].grant.Member}
	_, wire := h.s.directParty.managedPair(team, pair)
	if wire == nil {
		t.Fatal("committed pair is missing")
	}
	var requests [2]udpGuardedRenewRequest
	var sessions [2]*relaySession
	var selectedAt [2]time.Time
	for i := range sessions {
		s := h.s.registry.lookup(actors[i].grant.Member)
		sessions[i] = s
		s.udp.mu.Lock()
		requests[i].Generation = s.udp.generation
		selectedAt[i] = s.udp.selectedAt
		s.udp.mu.Unlock()
		requests[i].Scope, requests[i].Epoch, requests[i].View = wssFixtureScope, wssFixtureEpoch, view
		requests[i].Peer, requests[i].PairRevision = actors[1-i].grant.Member, revision
	}
	base := h.http.URL
	post := func(i int, req udpGuardedRenewRequest, want int) {
		t.Helper()
		expectGuardedRenew(t, h2, guardedTestRequest(t, base, actors[i].grant, req), 2, want)
	}
	retired := requests[0]
	retired.PairRevision = oldRevision
	post(0, retired, http.StatusConflict)
	other := requests[0]
	other.Peer = actors[2].grant.Member
	post(0, other, http.StatusConflict)
	incorrect := requests[0]
	incorrect.Generation = randomHex(16)
	post(0, incorrect, http.StatusConflict)
	post(0, requests[0], http.StatusOK)
	wire.mu.RLock()
	left, right := wire.selection[0], wire.selection[1]
	wire.mu.RUnlock()
	if left.revision != revision || left.generation != requests[0].Generation || left.until.IsZero() || !right.until.IsZero() {
		t.Fatal("guarded renewal did not remain limited to the sending leg")
	}
	post(1, requests[1], http.StatusOK)

	// Move the ordinary selections beyond their one second window without
	// sleeping through the independent lease from these same exchanges.
	for i, s := range sessions {
		s.udp.mu.Lock()
		if !s.udp.selectedAt.Equal(selectedAt[i]) {
			s.udp.mu.Unlock()
			t.Fatal("managed renewal updated the global selection")
		}
		s.udp.selectedAt = time.Now().Add(-1100 * time.Millisecond)
		s.udp.mu.Unlock()
	}
	defer func() {
		for i, s := range sessions {
			s.udp.mu.Lock()
			s.udp.selectedAt = selectedAt[i]
			s.udp.mu.Unlock()
		}
	}()
	for i := range peers {
		p := []byte("scoped UDP credit")
		send(i, revision, p)
		got := managedUDPBody(t, peers[1-i], len(p), revision)
		if string(got) != string(p) {
			t.Fatal("pair-scoped selection did not carry the native packet")
		}
	}
	wire.mu.Lock()
	wire.selection[1].until = time.Now().Add(-time.Millisecond)
	wire.mu.Unlock()
	post(1, requests[1], http.StatusConflict)
}
