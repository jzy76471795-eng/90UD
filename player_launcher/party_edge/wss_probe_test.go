package main

import (
	"testing"
	"time"
)

func TestWSSProbeBudgetRequiresFreshInstalledMembership(t *testing.T) {
	now := time.Now()
	reg := newRegistry(nil, 8)
	reg.view = 7
	reg.authority.establishedUDPBudget = true
	reg.authority.expires = now.Add(5 * time.Second)
	reg.authority.heartbeat = now
	mine := Member{ID: 1, Scope: 8, Epoch: 4, Active: true}
	peer := Member{ID: 2, Scope: 8, Epoch: 4, Active: true}
	reg.authority.members = map[uint32]Member{1: mine, 2: peer}
	reg.authority.pending = map[uint32]Member{}
	s := &relaySession{owner: binding{Actor: 10, Key: 100}}
	p := &relaySession{owner: binding{Actor: 20, Key: 200}}
	p.connected.Store(true)
	reg.byID[2] = p
	path := pathView{Scope: 8, Epoch: 4, Mode: "wss", Revision: 3}
	report := nativeReport{Actor: 10, Installed: 7, Peers: []nativePeer{{Key: 200, Confirmed: true}}}
	check := func(want bool) {
		t.Helper()
		if got := reg.budgetWSSLocked(s, mine, path, report, now); got != want {
			t.Fatalf("WSS budget = %v, want %v", got, want)
		}
	}
	check(false)
	s.wssProbeCapable.Store(true)
	check(true)
	report.Peers[0].Confirmed = false
	check(false)
	report.Peers[0].Confirmed = true
	reg.authority.pending[1] = Member{ID: 1, Scope: 9, Epoch: 5}
	check(false)
	delete(reg.authority.pending, 1)
	path.Epoch = 3
	check(false)
	path.Epoch = 4
	report.Installed = 6
	check(false)
	report.Installed = 7
	reg.authority.heartbeat = now.Add(-4 * time.Second)
	check(false)
}
func TestFixedWSSKeepsGameTrafficWhileReducingLargeProbes(t *testing.T) {
	h := harness(t)
	a, b := h.grant(1), h.grant(2)
	ea, na := productTestEdge(t, h, a, 10)
	eb, nb := productTestEdge(t, h, b, 20)
	h.bind(a, 1, 10, 100, 11)
	h.bind(b, 2, 20, 200, 11)
	routes := []Member{{ID: a.Member, Scope: 7, Epoch: 1, Active: true}, {ID: b.Member, Scope: 7, Epoch: 1, Active: true}}
	if code, _ := h.routesWithBudget(routes, nil, true); code != 200 {
		t.Fatal("initial WSS route")
	}
	confirm := func(edge *edgeClient, key uint32) {
		edge.mu.Lock()
		edge.native.Peers = []nativePeer{{Key: key, Confirmed: true}}
		edge.mu.Unlock()
	}
	waitUDP(t, 3, func() bool {
		confirm(ea, 200)
		confirm(eb, 100)
		ea.mu.RLock()
		aReady := ea.remote.wssBudget
		ea.mu.RUnlock()
		eb.mu.RLock()
		bReady := eb.remote.wssBudget
		eb.mu.RUnlock()
		return aReady && bReady
	})
	read := func() [3]int64 {
		reg := h.s.registry
		reg.mu.RLock()
		defer reg.mu.RUnlock()
		p := reg.byID[a.Member].report.Probe
		return [3]int64{p[64], p[512], p[8192]}
	}
	prev := read()
	var counts [3]int
	for start := time.Now(); time.Since(start) < 8500*time.Millisecond; {
		if code, _ := h.routesWithBudget(routes, nil, true); code != 200 {
			t.Fatal("WSS authority refresh")
		}
		nativeRoundTrip(t, ea, eb, na, nb, 38)
		nativeRoundTrip(t, eb, ea, nb, na, 8192)
		latest := read()
		for i := range latest {
			if latest[i] != prev[i] {
				counts[i]++
			}
		}
		prev = latest
		time.Sleep(350 * time.Millisecond)
	}
	t.Logf("8.5 seconds of fixed WSS: 64 B=%d, 512 B=%d, 8 KiB=%d", counts[0], counts[1], counts[2])
	if counts[0] < 5 || counts[0] != counts[1] || counts[2] < 1 || counts[2] > 3 {
		t.Fatalf("unexpected established WSS cadence: %v", counts)
	}
	before := prev[2]
	if code, _ := h.routesWithBudget(routes, []Member{{ID: a.Member, Scope: 8, Epoch: 2}}, true); code != 200 {
		t.Fatal("next party warmup")
	}
	waitUDP(t, 2, func() bool { return read()[2] > before })
	nativeRoundTrip(t, ea, eb, na, nb, 38)
}
