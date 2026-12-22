package main

import (
	"encoding/json"
	"net/http"
	"partyrelay/directparty"
	"testing"
)

func TestPeerHealthSignedSnapshot(t *testing.T) {
	f := newOnlyFixture(t, true, "v1", "", "duplicate", "no-wire")
	for _, b := range f.actors[1:] {
		checkOnlyTerminal(t, f.signal(t, f.actors[0], b, directSignalRequest{Action: "probe"}, http.StatusOK), "incompatible")
	}
	code, data := f.control("GET", "/v1/control/status", nil)
	var status map[string]json.RawMessage
	if code != 200 || json.Unmarshal(data, &status) != nil {
		t.Fatal("missing control status")
	}
	var snap map[string]json.RawMessage
	if json.Unmarshal(status["peer_health_v1"], &snap) != nil || len(snap) != 5 || string(snap["authority_fresh"]) != "true" {
		t.Fatal("wrong snapshot")
	}
	for _, key := range []string{"party_members", "sessions", "pair_stages", "events"} {
		var counts map[string]uint64
		if json.Unmarshal(snap[key], &counts) != nil {
			t.Fatal("non-numeric diagnostics")
		}
		switch key {
		case "events":
			if counts["peer_incompatible_requests"] != 3 {
				t.Fatal("old peer mismatch")
			}
		case "pair_stages":
			if counts["incompatible_peer_only"] != 6 {
				t.Fatal("expected six unique pairs")
			}
		default:
			if counts["eligible"] != 1 || counts["connected"] != 4 || counts["cross_device_offer_unknown"] != 4 || counts["peer_only_negotiated"] != 1 || counts["missing_peer_only_offer"] != 2 {
				t.Fatal("negotiated vs offered")
			}
		}
	}
	for _, q := range []map[string]any{{"member_ids": []uint32{}}, {"member_ids": []uint32{}, "traffic_v1": 0}} {
		code, data = f.control("POST", "/v1/control/status", q)
		var page map[string]json.RawMessage
		if code != 200 || json.Unmarshal(data, &page) != nil || page["peer_health_v1"] != nil {
			t.Fatal("existing page changed")
		}
	}
}

func TestPeerHealthOffersAndCommits(t *testing.T) {
	h := http.Header{}
	h.Set(publicHeader, publicProfile)
	h.Set(peerAutoHeader, "fixture-only")
	s := &relaySession{offers: summarizeOffers(h)}
	s.connected.Store(true)
	row := map[string]uint64{}
	healthMember(row, s, true)
	if row["auto_header_present"] != 1 || row["public_udp_offered"] != 1 || row["auto_negotiated"] != 0 || row["public_udp_negotiated"] != 0 || row["cross_device_offer_unknown"] != 0 {
		t.Fatal("offer must not imply approval")
	}
	var m peerHealth
	p := &peerRetry{awaitingCommit: true}
	m.advanced(directparty.Probing, directparty.Installing, true, p)
	m.advanced(directparty.Installing, directparty.Direct, true, p)
	if !p.awaitingCommit || m.snapshot()["upgrade_udp_committed"] != 0 {
		t.Fatal("staging is not live")
	}
	m.advanced(directparty.InstallingWSS, directparty.DirectWSS, false, p)
	m.advanced(directparty.DirectWSS, directparty.DirectWSS, false, p)
	if p.awaitingCommit || m.snapshot()["retry_wss_active_committed"] != 1 {
		t.Fatal("repeated poll inflated recovery")
	}
}

func TestPeerHealthRetryOnce(t *testing.T) {
	f := newPeerMonitorFixture(t, true, true, "v1", "v1")
	call := func(i int, q directSignalRequest) directSignalReply {
		return f.signal(t, f.actors[i], f.actors[1-i], q, http.StatusOK)
	}
	p := call(0, directSignalRequest{Action: "probe"})
	w := call(0, directSignalRequest{Action: "fallback", Revision: p.Revision})
	u := call(0, directSignalRequest{Action: "fallback", Revision: w.Revision})
	if u.Mode != "unavailable" {
		t.Fatal("missing terminal status")
	}
	request := directSignalRequest{Action: "retry", Revision: u.Revision}
	call(0, request)
	if f.s.peerMetrics.snapshot()["retry_started"] != 0 {
		t.Fatal("unilateral retry counted")
	}
	call(1, request)
	if exerciseSignedPeerICE(t, f.actors, call).Mode != "direct" {
		t.Fatal("missing restored route")
	}
	events := f.s.peerMetrics.snapshot()
	for _, key := range []string{"udp_probe_fallback", "wss_probe_fallback", "retry_started", "retry_udp_active_committed"} {
		if events[key] != 1 {
			t.Errorf("expected 1 %s, got %d", key, events[key])
		}
	}
}
