package main

import (
	"bytes"
	"testing"
	"time"
)

func TestScopedSelectionTelemetryPinsFailedAttemptAndLateRenewal(t *testing.T) {
	now := time.Now()
	started := now.Add(-3 * time.Second)
	service := newService(bytes.Repeat([]byte{0x31}, 32), 4)
	service.udp = &relayUDP{}
	grant, err := service.registry.issue(sessionRequest{Account: 1, Login: randomHex(16), Request: randomHex(16), MTU: 512}, now)
	if err != nil {
		t.Fatal(err)
	}

	s := service.registry.lookup(grant.Member)
	s.udp = selectedUDP(started, 19001)
	s.udp.extendedSelection = true
	const scope, epoch = 90, 3
	initial := s.transport(scope, epoch, started)
	if initial.Mode != "udp" || initial.Failed {
		t.Fatal("healthy UDP route required")
	}
	lease, armed := service.scopedAudit.start(100, grant.Member, scope, epoch, 25*time.Second, started)
	if !armed {
		t.Fatal("unable to open synthetic scoped diagnostic window")
	}
	s.udp.lastReceive = now.Add(-20 * time.Millisecond)
	s.udp.probes = map[int]time.Time{64: now, 512: now, udpLargeProbeSize: now}
	failAt := started.Add(udpSelectionGrace)
	failed := s.transport(scope, epoch, failAt)
	if !failed.Failed || service.scopedAudit.active(grant.Member, now) != lease {
		t.Fatal("expected existing-UDP grace expiration and scoped match")
	}

	packet := Packet{H: Header{Kind: 1, Source: 100, Target: grant.Member, Scope: scope, Epoch: epoch}, At: now}
	for i := 0; i < 3; i++ {
		if err = service.writeFrames(nil, s, packet); err != errAttemptPath {
			t.Fatal("latched path should drop", err)
		}
	}
	if !service.selectUDP(s, now, s.udp.generation, true, false) {
		t.Fatal("valid late renewal was refused")
	}
	if service.selectUDP(s, now, "outdated-test-generation", true, false) {
		t.Fatal("stale generation accepted")
	}

	values := lease.report(time.Now())["udp_selection_timing"].(map[string]scopedSelectionSnapshot)
	first, second := values["first"], values["second"]
	if first.FirstFailureMS != nil || len(first.Current) != 0 {
		t.Fatal("unconnected synthetic peer received timing data")
	}
	if second.FirstFailureMS == nil || *second.FirstFailureMS != udpSelectionGrace.Milliseconds() {
		t.Fatal("diagnostic did not record original path transition time")
	}
	if len(second.Current) != 2 || second.Current[0].Result != "renewed" || second.Current[1].Result != "endpoint_unavailable" ||
		second.Current[0].RequestMS > second.Current[0].DecisionMS || second.Current[0].LastUDPProofMS > 100 {
		t.Fatalf("unexpected late and stale renewal summaries: %+v", second.Current)
	}
	if service.nativeDropReason[dropUDPSelectionExpired].Load() != 3 || !s.transport(scope, epoch, time.Now()).Failed {
		t.Fatal("diagnostic altered failed-attempt behavior")
	}

	outsider := uint32(200)
	if service.scopedAudit.active(outsider, time.Now()) != nil {
		t.Fatal("a non-enrolled member could collect timing")
	}
}
