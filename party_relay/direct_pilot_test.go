package main

import (
	"net/http"
	"net/netip"
	"testing"
)

func TestPilotOnlyAllowsExplicitInternalAccountsAndLoopbackICE(t *testing.T) {
	for _, invalid := range []string{
		`{"accounts":[1,1]}`, `{"accounts":[0,2]}`, `{"accounts":[2]}`,
		`{"accounts":[1,2],"extra":true}`,
	} {
		if _, err := directPilotAccountList([]byte(invalid)); err == nil {
			t.Fatal("malformed or overly broad pilot account list was accepted")
		}
	}
	accounts, err := directPilotAccountList([]byte(`{"accounts":[1,2]}`))
	if err != nil {
		t.Fatal(err)
	}
	h, h2 := directTLSFixturePolicy(t, true, accounts)
	actors, view := directFixtureParty(t, h)
	tx := func(i, j, status int) directSignalReply {
		t.Helper()
		me, peer := actors[i], actors[j]
		q := directSignalRequest{Action: "probe", Scope: 81, Epoch: 7, View: view, Context: me.ctx, Peer: peer.grant.Member}
		r := directSignedRequest(t, h.http.URL, directSignalPath, me.grant, q)
		return directExpectResponse(t, h2, r, 2, status)
	}
	if pair := tx(0, 1, http.StatusOK); pair.Mode != "probing" || pair.Attempt == "" {
		t.Fatal("both approved accounts did not get a pilot attempt")
	}
	if pair := tx(0, 2, http.StatusOK); pair.Mode != "legacy" || pair.Attempt != "" || pair.Key != "" {
		t.Fatal("approved-to-normal pair changed the existing relay or disclosed pilot material")
	}
	tx(2, 0, http.StatusNotFound)
	if source, ok := h.s.directParty.candidateSource(1, "192.0.2.5:29001"); !ok || source != netip.MustParseAddr("127.0.0.1") {
		t.Fatal("pilot WSS behind a public entry did not constrain ICE to loopback")
	}
	if _, ok := h.s.directParty.candidateSource(3, "127.0.0.1:1"); ok {
		t.Fatal("non-pilot already on loopback was admitted")
	}
}
