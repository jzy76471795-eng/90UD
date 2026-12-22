package main

import (
	"net/http"
	"testing"
)

// This records the current protocol dependency before introducing an
// independent authenticated control lease in the product protocol.
func TestCurrentRelayWSSCloseRevokesSignedControl(t *testing.T) {
	h, h2 := directTLSFixture(t)
	actors, view := directFixtureParty(t, h)
	owner := actors[0]
	s := h.s.registry.lookup(owner.grant.Member)
	if s == nil || !s.connected.Load() || s.disconnect == nil {
		t.Fatal("WSS fixture did not start an authenticated edge")
	}
	req := directSignalRequest{
		Peer: actors[1].grant.Member, Scope: 81, Epoch: 7,
		View: view, Context: owner.ctx, Action: "probe",
	}
	call := func(code int) {
		directExpectResponse(t, h2, directSignedRequest(t, h.http.URL, directSignalPath, owner.grant, req), 2, code)
	}
	call(http.StatusOK)
	if err := s.disconnect(); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { return !s.connected.Load() && s.closed.Load() })
	call(http.StatusUnauthorized)
}
