package main

import (
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"
)

func TestUDPRejectionControlAccounting(t *testing.T) {
	h := udpHarness(t)
	a, b := h.grant(1), h.grant(2)
	h.bind(a, 1, 101, 71, 10)
	h.bind(b, 2, 102, 72, 10)
	client := h.edge(a)
	h.edge(b)
	peer := prepareManagedUDP(t, h, h.client, directFixtureActor{grant: a}, client)
	makeFrame := func(scope, epoch uint64) []byte {
		t.Helper()
		frames, err := client.up.encodeKind(a.Member, b.Member, scope, epoch, []byte("test"), 1)
		if err != nil || len(frames) != 1 {
			t.Fatal("fixture frame")
		}
		return frames[0]
	}
	route := func(scope, epoch uint64) {
		t.Helper()
		status, _ := h.routes([]Member{{ID: a.Member, Scope: scope, Epoch: epoch, Active: true}, {ID: b.Member, Scope: scope, Epoch: epoch, Active: true}}, nil)
		if status != 200 {
			t.Fatal("fixture route")
		}
	}
	u := h.s.udp
	if u.rejected.Load() != 0 || u.received.Load() == 0 {
		t.Fatal("valid setup or probes misclassified")
	}
	send := func(c *net.UDPConn, frame []byte, reason udpRejectReason) {
		t.Helper()
		total, counts := u.rejectionSummary()
		if _, err := c.Write(frame); err != nil {
			t.Fatal("fixture write")
		}
		waitUDP(t, 2, func() bool { return u.rejected.Load() > total })
		after, updated := u.rejectionSummary()
		if after != total+1 || updated[udpRejectLabels[reason]] != counts[udpRejectLabels[reason]]+1 {
			t.Fatalf("wanted %s, got %v", udpRejectLabels[reason], updated)
		}
	}
	route(11, 2)
	old := makeFrame(11, 2)
	route(12, 3)
	send(peer.conn, old, udpRejectRetiredEpoch)
	send(peer.conn, makeFrame(11, 3), udpRejectUnauthorized)
	other, err := net.DialUDP("udp4", nil, u.conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal("fixture socket")
	}
	defer other.Close()
	send(other, old, udpRejectEndpoint)
	send(other, []byte("bad"), udpRejectMalformedHeader)
	// Simulate the controller lease deadline without sleeping through it.
	auth := h.s.registry.authority
	auth.mu.Lock()
	auth.expires = time.Now().Add(-time.Millisecond)
	auth.mu.Unlock()
	send(peer.conn, makeFrame(12, 3), udpRejectAuthorityExpired)
	if h.s.nativeIngressReason[ingressAuthorityRejected].Load() != 3 || u.limited.Load() != 0 {
		t.Fatal("pre-existing counters changed")
	}
	code, raw := h.control("GET", "/v1/control/status", nil)
	var summary struct {
		Rejected uint64            `json:"udp_rejected"`
		Detail   map[string]uint64 `json:"udp_rejected_detail"`
	}
	if code != 200 || json.Unmarshal(raw, &summary) != nil || summary.Rejected != 5 || len(summary.Detail) != int(udpRejectCount) {
		t.Fatal("signed aggregate missing")
	}
	var sum uint64
	for _, label := range udpRejectLabels {
		n, ok := summary.Detail[label]
		if label == "" || !ok {
			t.Fatal("missing or duplicate fixed label")
		}
		sum += n
	}
	if sum != summary.Rejected {
		t.Fatal("reasons differ from total")
	}
	code, raw = h.control("POST", "/v1/control/status", map[string]any{"member_ids": []uint32{}})
	var page map[string]json.RawMessage
	if code != 200 || json.Unmarshal(raw, &page) != nil || page["udp_rejected_detail"] != nil || page["udp_rejected"] == nil {
		t.Fatal("bounded installation page changed")
	}
}

func TestUDPRejectionAuthorityBoundaries(t *testing.T) {
	now := time.Now()
	a := newAuthority("", nil, nil, nil)
	h := Header{Source: 1, Target: 2, Epoch: 4, Scope: 7}
	check := func(want udpRejectReason) {
		t.Helper()
		a.mu.RLock()
		defer a.mu.RUnlock()
		if a.permitsLocked(h, now) || a.deniedUDPRouteLocked(h, now) != want {
			t.Fatal(udpRejectLabels[want])
		}
	}
	check(udpRejectUnauthorized)
	a.version = 1
	a.expires = now.Add(time.Second)
	a.heartbeat = now.Add(-3 * time.Second)
	check(udpRejectAuthorityExpired)
	a.heartbeat = now
	a.pending = map[uint32]Member{1: {ID: 1, Scope: 7, Epoch: 4}, 2: {ID: 2, Scope: 7, Epoch: 4}}
	check(udpRejectPending)
	a.pending = nil
	a.members[1] = Member{ID: 1, Scope: 7, Epoch: 5, Active: true}
	check(udpRejectStaleEpoch)
	a.tombstones[2] = 4
	check(udpRejectRetiredEpoch)
	h.Epoch = 5
	check(udpRejectUnauthorized)
}

func TestUDPRejectionAtomicSnapshot(t *testing.T) {
	u := new(relayUDP)
	var writers sync.WaitGroup
	for i := range 4 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for range 2000 {
				u.reject(udpRejectSession + udpRejectReason(i))
			}
		}()
	}
	for range 250 {
		total, reasons := u.rejectionSummary()
		var sum uint64
		for _, n := range reasons {
			sum += n
		}
		if sum != total {
			t.Fatal("not coherent under concurrent reads")
		}
	}
	writers.Wait()
	if u.rejected.Load() != 8000 {
		t.Fatal("lost UDP reject events")
	}
}
