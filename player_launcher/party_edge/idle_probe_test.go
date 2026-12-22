package main

import (
	"encoding/hex"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func publishIdleProbeFixture(t *testing.T, h *serviceHarness, warm []uint32, pending []Member) {
	t.Helper()
	h.seq++
	current := Snapshot{Boot: h.s.registry.boot, Version: h.seq, Issued: time.Now().UnixMilli(),
		Lease: 5000, Members: []Member{}, Pending: pending}
	current.sign(h.key)
	value := map[string]any{"snapshot": current, "warm_probe_members": warm}
	if code, body := h.control(http.MethodPut, idleProbeRoute, value); code != http.StatusOK {
		t.Fatalf("publish idle probe policy: status %d: %s", code, body)
	}
}

func TestIdleProbePolicySendsOnlySmallKeepaliveUntilWarm(t *testing.T) {
	h := udpHarness(t)
	publishIdleProbeFixture(t, h, []uint32{}, []Member{})
	grant := h.grant(1)
	edge, _ := productTestEdge(t, h, grant, 20)
	h.bind(grant, 1, 20, 1001, 11)
	probe := func(size int) int64 {
		reg := h.s.registry
		reg.mu.RLock()
		defer reg.mu.RUnlock()
		return reg.byID[grant.Member].report.Probe[size]
	}
	waitUDP(t, 2, func() bool { return probe(64) != 0 })
	time.Sleep(1100 * time.Millisecond)
	if probe(512) != 0 || probe(8192) != 0 {
		t.Fatal("idle edge sent full-size probes")
	}
	h.s.registry.mu.RLock()
	routeView := h.s.registry.view
	h.s.registry.mu.RUnlock()
	publishIdleProbeFixture(t, h, []uint32{grant.Member}, []Member{})
	waitUDP(t, 2, func() bool { return probe(8192) != 0 && probe(512) != 0 })
	h.s.registry.mu.RLock()
	changedView := h.s.registry.view
	h.s.registry.mu.RUnlock()
	if routeView != changedView {
		t.Fatal("invitation warming changed the installed route generation")
	}
	edge.mu.RLock()
	nodes := len(edge.nodes)
	edge.mu.RUnlock()
	if nodes != 0 {
		t.Fatal("warming granted a native data route")
	}
	full := probe(8192)
	publishIdleProbeFixture(t, h, []uint32{}, []Member{})
	waitUDP(t, 2, func() bool {
		edge.mu.RLock()
		defer edge.mu.RUnlock()
		return edge.remote.idleProbe
	})
	time.Sleep(1100 * time.Millisecond)
	if probe(8192) != full {
		t.Fatal("edge did not return to lightweight probes")
	}
	publishIdleProbeFixture(t, h, []uint32{}, []Member{{ID: grant.Member, Scope: 10, Epoch: 1}})
	waitUDP(t, 2, func() bool { return probe(8192) > full })
}

func TestIdleProbeCompatibilityForLegacyEdgeAndController(t *testing.T) {
	h := harness(t)
	grant := h.grant(1)
	legacy := h.edge(grant)
	defer legacy.c.Close()
	h.bind(grant, 1, 20, 1001, 11)
	publishIdleProbeFixture(t, h, []uint32{}, []Member{})
	read := func(optIn bool, tag string, wantStatus int) (string, string) {
		path := "/v1/edge/state"
		req, err := http.NewRequest(http.MethodGet, h.http.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		secret, err := hex.DecodeString(grant.Secret)
		if err != nil {
			t.Fatal(err)
		}
		signRequest(req, nil, derive(secret, "product/edge-http"), "edge-v1")
		req.Header.Set("X-Relay-Member", fmt.Sprint(grant.Member))
		req.Header.Set("X-Relay-Session", fmt.Sprint(grant.Session))
		if optIn {
			req.Header.Set(idleProbeHeader, "idle-v1")
			req.Header.Set("If-None-Match", tag)
		}
		res, err := h.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != wantStatus {
			t.Fatalf("state: %d", res.StatusCode)
		}
		return res.Header.Get(idleProbeHeader), res.Header.Get("ETag")
	}
	if policy, _ := read(false, "", http.StatusOK); policy != "" {
		t.Fatal("legacy edge got a policy unsupported by its protocol")
	}
	policy, tag := read(true, `""`, http.StatusOK)
	if policy != "idle-v1" || tag == "" {
		t.Fatal("new edge did not negotiate idle mode")
	}
	if policy, same := read(true, tag, http.StatusNotModified); policy != "idle-v1" || same != tag {
		t.Fatal("unchanged idle state omitted negotiated policy")
	}
	publishIdleProbeFixture(t, h, []uint32{grant.Member}, []Member{})
	if policy, fresh := read(true, tag, http.StatusOK); policy != "" || fresh != "" {
		t.Fatal("invitation warming was hidden by the old idle state")
	}
	if code, _ := h.routes(nil, nil); code != http.StatusOK {
		t.Fatalf("legacy route update: %d", code)
	}
	if policy, _ := read(true, tag, http.StatusOK); policy != "" {
		t.Fatal("legacy controller did not return edge to original probes")
	}
}

func TestWarmUDPDoesNotRepeatLargeWSSProbeUntilWSSIsNeeded(t *testing.T) {
	h := udpHarness(t)
	grant := h.grant(1)
	h.bind(grant, 1, 20, 1001, 11)
	publishIdleProbeFixture(t, h, []uint32{grant.Member}, []Member{})
	edge, _ := productTestEdge(t, h, grant, 20)
	lastWSS := func() time.Time {
		edge.mu.RLock()
		defer edge.mu.RUnlock()
		return edge.wssVerified[8192]
	}
	waitUDP(t, 4, func() bool { return edge.udpDestination(false) != nil })
	time.Sleep(350 * time.Millisecond)
	before := lastWSS()
	if !before.IsZero() {
		t.Fatal("UDP succeeded during prewarm but full WSS proof was already sent")
	}
	renewUntil := time.Now().Add(2300 * time.Millisecond)
	for time.Now().Before(renewUntil) {
		time.Sleep(100 * time.Millisecond)
		if edge.udpDestination(false) == nil {
			t.Fatal("warm UDP must keep a current complete selection")
		}
	}
	if !lastWSS().Equal(before) {
		t.Fatal("healthy unscoped UDP repeated full WSS proof")
	}

	// A WSS route can still be selected, for example if UDP selection has
	// just expired on the relay. Its proof must resume immediately.
	u := h.s.registry.lookup(grant.Member).udp
	u.mu.Lock()
	u.selected = false
	u.mu.Unlock()
	if code, body := h.routes([]Member{{ID: grant.Member, Scope: 9, Epoch: 1, Active: true}}, nil); code != http.StatusOK {
		t.Fatalf("publish WSS attempt: %d %s", code, body)
	}
	waitUDP(t, 2, func() bool {
		edge.mu.RLock()
		defer edge.mu.RUnlock()
		return edge.remote.Transport.Mode == "wss" && edge.wssVerified[8192].After(before)
	})
}
