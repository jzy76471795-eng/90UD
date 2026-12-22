package main

import (
	"net/http"
	"net/netip"
	"partyrelay/directparty"
	"strings"
	"testing"
	"time"
)

func TestAutoPairPolicy(t *testing.T) {
	// Non-local IP literals below are used only as values, no network calls.
	addr := netip.MustParseAddr
	c := directController{pilotAccounts: map[uint32]bool{1: true, 2: true}, autoPeer: true}
	a := &relaySession{autoPeer: true, directWAN: true, directWSS: true, directIngress: addr("9.9.9.9")}
	b := &relaySession{autoPeer: true, directWAN: true, directWSS: true, directIngress: addr("8.8.8.8")}
	a.grant.Member = 1
	b.grant.Member = 2
	h := http.Header{}
	h.Set(peerAutoHeader, b.directIngress.String())
	if ip, ok := c.autoAddress(h, a.directIngress, 1); !ok || ip.IsValid() {
		t.Fatal("cannot claim another listener")
	}
	if _, ok := c.autoAddress(h, b.directIngress, 3); ok {
		t.Fatal("missing consent")
	}
	if autoPublicListener(a, b) != nil {
		t.Fatal("two NATs cannot listen")
	}
	b.autoLocal, _ = c.autoAddress(h, b.directIngress, 2)
	if autoPublicListener(a, b) != b || autoPublicListener(b, a) != b {
		t.Fatal("higher listener")
	}
	p := directWSSAttempt{attempt: "unit-test"}
	if !p.bindPublic(a, b) || !p.bindPublic(b, a) {
		t.Fatal("pinned listener")
	}
	q := directSignalRequest{Revision: 2, WSS: &directWSSOffer{Attempt: p.attempt, Pin: strings.Repeat("a", 64), Endpoint: p.internet.Endpoint.String()}}
	v := directparty.View{Mode: directparty.ProbingWSS, Revision: 2, Pair: directparty.Pair{Low: 1, High: 2}, Expires: time.Now().Add(time.Second)}
	if p.register(q, 0, v) {
		t.Fatal("wrong sender")
	}
	approved := q.WSS.Endpoint
	q.WSS.Endpoint = netip.AddrPortFrom(b.directIngress, 12345).String()
	if p.register(q, 1, v) {
		t.Fatal("other port")
	}
	q.WSS.Endpoint = approved
	if !p.register(q, 1, v) {
		t.Fatal("right sender")
	}
	a.autoPeer = false
	if p.bindPublic(a, b) || autoPublicListener(a, b) != nil {
		t.Fatal("missing peer approval")
	}
}
