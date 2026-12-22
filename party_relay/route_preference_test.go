package main

import (
	"net/netip"
	"testing"
)

// Fixtures are in-memory candidate values. No network access.
func TestPublicWSSRetryRoles(t *testing.T) {
	a := &relaySession{autoPeer: true, peerRecovery: true, peerOnly: true, directWAN: true, directWSS: true, directIngress: netip.MustParseAddr("9.9.9.9")}
	b := &relaySession{autoPeer: true, peerRecovery: true, peerOnly: true, directWAN: true, directWSS: true, directIngress: netip.MustParseAddr("8.8.8.8")}
	a.grant.Member, b.grant.Member = 1, 2
	a.autoLocal, b.autoLocal = a.directIngress, b.directIngress
	for n, want := range []uint32{1, 2, 1, 2} {
		retry := &peerRetry{restoredAttempts: n}
		p := new(directWSSAttempt)
		if !p.bindPublicRetry(b, a, retry) || p.internet.Listener != want {
			t.Fatalf("attempt %d", n)
		}
		pinned := *p.internet
		retry.restoredAttempts++
		if !p.bindPublicRetry(a, b, retry) || *p.internet != pinned {
			t.Fatal("live role changed")
		}
		b.autoPeer = false
		if p.bindPublicRetry(a, b, retry) {
			t.Fatal("withdrawal ignored")
		}
		b.autoPeer = true
	}
	retry := &peerRetry{restoredAttempts: 1}
	b.autoLocal = netip.Addr{}
	p := new(directWSSAttempt)
	if !p.bindPublicRetry(a, b, retry) || p.internet.Listener != 1 {
		t.Fatal("dial-only participant selected as listener")
	}
	a.autoLocal = netip.Addr{}
	if new(directWSSAttempt).bindPublicRetry(b, a, retry) {
		t.Fatal("no public listener")
	}
	a.autoLocal, b.autoLocal = a.directIngress, b.directIngress
	b.peerRecovery = false
	p = new(directWSSAttempt)
	if !p.bindPublicRetry(a, b, retry) || p.internet.Listener != 1 {
		t.Fatal("unnegotiated retry rotation")
	}
}
