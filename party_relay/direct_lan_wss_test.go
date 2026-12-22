package main

import (
	"net/netip"
	"strings"
	"testing"
)

func TestExactLANWSSOfferChecks(t *testing.T) {
	approved := netip.MustParseAddrPort("10.8.1.1:40125")
	offer := directWSSOffer{Attempt: "fixture", Pin: strings.Repeat("2", 64), Endpoint: approved.String()}
	if !offer.validFor("fixture", 0, approved) || offer.validFor("fixture", 1, approved) || offer.valid("fixture", 0) || offer.validFor("other", 0, approved) {
		t.Fatal("WSS roles, attempt or same-host isolation failed")
	}
	for _, other := range []string{"10.8.1.1:40126", "10.8.1.2:40125", "127.0.0.1:40125", "192.0.2.5:40125", "localhost:40125"} {
		offer.Endpoint = other
		if offer.validFor("fixture", 0, approved) {
			t.Fatal("unapproved WSS tuple accepted")
		}
	}
	offer.Endpoint = approved.String()
	offer.Pin = strings.Repeat("0", 64)
	if offer.validFor("fixture", 0, approved) {
		t.Fatal("missing peer pin accepted")
	}
}
