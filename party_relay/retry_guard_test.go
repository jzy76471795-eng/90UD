package main

import (
	"net/netip"
	"testing"
)

func TestRetryScopeBilateralLocalOnly(t *testing.T) {
	v := &service{}
	makePeer := func() *relaySession {
		return &relaySession{directRecovery: directRecoveryProfile, directWire: true, directIngress: netip.MustParseAddr("192.0.2.1"), directSource: directWSSLoopback}
	}
	if v.sameHostRetry(makePeer(), makePeer()) {
		t.Fatal("service did not opt in")
	}
	v.directRecoveryShadow.Store(true)
	if !v.sameHostRetry(makePeer(), makePeer()) {
		t.Fatal("local pair not eligible")
	}
	for label, mutate := range map[string]func(*relaySession){
		"legacy":         func(b *relaySession) { b.directRecovery = "" },
		"otherProfile":   func(b *relaySession) { b.directRecovery = directRecoveryWSSProfile },
		"noWire":         func(b *relaySession) { b.directWire = false },
		"wan":            func(b *relaySession) { b.directWAN = true },
		"lan":            func(b *relaySession) { b.directLAN = true },
		"otherSource":    func(b *relaySession) { b.directSource = netip.MustParseAddr("10.0.0.2") },
		"otherIngress":   func(b *relaySession) { b.directIngress = netip.MustParseAddr("192.0.2.2") },
		"unknownIngress": func(b *relaySession) { b.directIngress = netip.Addr{} },
	} {
		a, b := makePeer(), makePeer()
		mutate(b)
		if v.sameHostRetry(a, b) || v.sameHostRetry(b, a) {
			t.Errorf("ineligible pair: %s", label)
		}
	}
	a, b := makePeer(), makePeer()
	a.directWAN, b.directWAN = true, true
	if v.sameHostRetry(a, b) {
		t.Fatal("WAN pair behind same NAT accepted as local")
	}
}
