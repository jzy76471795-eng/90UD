package main

import (
	"net/http"
	"testing"
	"time"
)

func TestDetachedWSSKeepsOnlyAuthorizedControlAlive(t *testing.T) {
	h, h2 := directTLSFixtureWithLease(t, true)
	actors, view := directFixtureParty(t, h)
	local := actors[0]
	s := h.s.registry.lookup(local.grant.Member)
	if s == nil || !s.httpsLease.active(time.Now()) {
		t.Fatal("signed control lifetime was not negotiated")
	}
	if err := s.disconnect(); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return !s.connected.Load() })
	if s.closed.Load() {
		t.Fatal("WSS data loss invalidated an opted-in signed control session")
	}
	probe := directSignalRequest{
		Peer: actors[1].grant.Member, Scope: 81, Epoch: 7,
		View: view, Context: local.ctx, Action: "probe",
	}
	probeRequest := func(code int) {
		directExpectResponse(t, h2, directSignedRequest(t, h.http.URL, directSignalPath, local.grant, probe), 2, code)
	}
	probeRequest(http.StatusOK)
	keep := directSignedRequest(t, h.http.URL, independentControlKeepPath, local.grant, nil)
	keep.Header.Set(independentControlHeader, independentControlProfile)
	directExpectResponse(t, h2, keep, 2, http.StatusOK)

	h.s.registry.mutation.Lock()
	h.s.registry.revoke(local.grant.Member)
	h.s.registry.mutation.Unlock()
	probeRequest(http.StatusUnauthorized)
}

func TestDetachedControlLeaseCannotBeRevived(t *testing.T) {
	var lease edgeControlLease
	now := time.Now()
	if lease.keep(now, true) {
		t.Fatal("legacy WSS armed the separate control lease")
	}
	lease.open(now)
	if !lease.keep(now.Add(independentControlWindow/2), false) {
		t.Fatal("authorized detached lease failed to renew")
	}
	expired := now.Add(2 * independentControlWindow)
	if lease.active(expired) || !lease.expired(expired) || lease.keep(expired, false) {
		t.Fatal("expired detached control authorization revived")
	}
}
