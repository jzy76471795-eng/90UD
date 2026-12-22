package main

import (
	"bytes"
	"errors"
	"net"
	"testing"
	"time"
)

func TestNativePayloadAuditCountsRepeatsAndFanoutSeparately(t *testing.T) {
	a := &payloadAudit{}
	start := time.Now()
	observe := func(target uint32, offset time.Duration, value string) {
		a.observe(Packet{H: Header{Kind: 1, Source: 7, Target: target, Scope: 42, Epoch: 1},
			Data: []byte(value), At: start.Add(offset)})
	}
	observe(8, 0, "A")
	observe(9, 5*time.Millisecond, "A")
	observe(8, 10*time.Millisecond, "A")
	observe(8, 100*time.Millisecond, "A")
	observe(8, 110*time.Millisecond, "B")
	observe(8, 500*time.Millisecond, "A")
	got := a.summary()
	if got["datagrams"] != 6 || got["payload_bytes"] != 6 || got["same_target_50ms"] != 1 ||
		got["same_target_50_to_250ms"] != 1 || got["other_target_50ms"] != 1 {
		t.Fatalf("payload accounting: %v", got)
	}
}

type acceptedNativeWrites struct{ count int }

func (*acceptedNativeWrites) SetWriteDeadline(time.Time) error { return nil }
func (w *acceptedNativeWrites) WriteToUDP(data []byte, _ *net.UDPAddr) (int, error) {
	w.count++
	return len(data), nil
}

func TestExpiredReceiverUDPSelectionAccountsForEveryNativeDrop(t *testing.T) {
	h := udpHarness(t)
	a, b := h.grant(1), h.grant(2)
	h.bind(a, 1, 101, 71, 10)
	h.bind(b, 2, 102, 72, 10)
	sender, receiver := h.s.registry.lookup(a.Member), h.s.registry.lookup(b.Member)
	for index, s := range []*relaySession{sender, receiver} {
		s.connected.Store(true)
		s.udp = selectedUDP(time.Now(), 10001+index)
	}
	input := newCodec(sender.up.secret, sender.up.label, sender.up.session, sender.up.keyEpoch, sender.up.mtu,
		&Budget{limit: 512 * 1024})
	output := &acceptedNativeWrites{}
	h.s.udp.output = output
	h.s.payloadAudit = &payloadAudit{}
	if code, _ := h.routes([]Member{{ID: a.Member, Scope: 71, Epoch: 1, Active: true},
		{ID: b.Member, Scope: 71, Epoch: 1, Active: true}}, nil); code != 200 {
		t.Fatalf("install authorized route: %d", code)
	}
	for i := 0; i < 26; i++ {
		if i == 5 {
			receiver.udp.mu.Lock()
			receiver.udp.selectedAt = time.Now().Add(-1100 * time.Millisecond)
			receiver.udp.mu.Unlock()
		}
		frames, err := input.encode(a.Member, b.Member, 71, 1, []byte{byte(i), 1, 2})
		if err != nil || !h.s.inputFrame(sender, frames[0], true) {
			t.Fatalf("ingress rejected packet %d: %v", i, err)
		}
		p, ok := receiver.q.pop()
		if !ok {
			t.Fatalf("recipient queue had no packet %d", i)
		}
		err = h.s.writeFrames(nil, receiver, p)
		if i < 5 && err != nil || i >= 5 && !errors.Is(err, errAttemptPath) {
			t.Fatalf("unexpected receiver result for packet %d: %v", i, err)
		}
	}
	control := h.s.statusFor([]uint32{})
	counts := control["native_drop_detail"].(map[string]uint64)
	audit := control["udp_payload_audit"].(map[string]uint64)
	if counts["udp_selection_expired"] != 21 || h.s.nativeDropped.Load() != 21 || output.count != 5 ||
		h.s.udp.nativeSent.Load() != 5 || h.s.udp.nativeReceived.Load() != 26 || h.s.nativePartial.Load() != 0 ||
		h.s.congested.Load() != 0 || audit["datagrams"] != 26 || audit["same_target_50ms"] != 0 {
		t.Fatalf("unexpected forwarding accounting: drop reasons=%v, audit=%v, transmitted=%d", counts, audit, output.count)
	}
	t.Log("26 native UDP datagrams accepted, 5 forwarded, 21 dropped because receiver UDP selection expired, 0 queue congestion")
}

func TestNativeUDPForwardingOnlyUsesTheAddressedRecipient(t *testing.T) {
	h := udpHarness(t)
	h.s.payloadAudit = &payloadAudit{}
	a, b, c := h.grant(1), h.grant(2), h.grant(3)
	h.bind(a, 1, 101, 71, 10)
	h.bind(b, 2, 102, 72, 10)
	h.bind(c, 3, 103, 73, 10)
	ea, na := productTestEdge(t, h, a, 101)
	eb, nb := productTestEdge(t, h, b, 102)
	ec, nc := productTestEdge(t, h, c, 103)
	waitUDP(t, 6, func() bool {
		return ea.udpDestination(false) != nil && eb.udpDestination(false) != nil && ec.udpDestination(false) != nil
	})
	if code, _ := h.routes([]Member{{ID: a.Member, Scope: 72, Epoch: 1, Active: true},
		{ID: b.Member, Scope: 72, Epoch: 1, Active: true}, {ID: c.Member, Scope: 72, Epoch: 1, Active: true}}, nil); code != 200 {
		t.Fatalf("install three-peer route: %d", code)
	}
	waitUDP(t, 3, func() bool {
		return ea.permits(Header{Kind: 1, Source: a.Member, Target: b.Member, Scope: 72, Epoch: 1}) &&
			eb.permits(Header{Kind: 1, Source: a.Member, Target: b.Member, Scope: 72, Epoch: 1}) &&
			ec.permits(Header{Kind: 1, Source: a.Member, Target: c.Member, Scope: 72, Epoch: 1})
	})
	nativeRoundTrip(t, ea, eb, na, nb, 38)
	if err := nc.SetReadDeadline(time.Now().Add(75 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 512)
	if _, _, err := nc.ReadFromUDP(buf); err == nil {
		t.Fatal("received a copy of a packet addressed to a different player")
	} else if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Fatal(err)
	}
	nativeRoundTrip(t, ea, ec, na, nc, 38)
	nativeRoundTrip(t, ea, ec, na, nc, 38)
	waitUDP(t, 2, func() bool { return h.s.payloadAudit.summary()["datagrams"] == 3 })
	got := h.s.payloadAudit.summary()
	if h.s.udp.nativeReceived.Load() != 3 || h.s.udp.nativeSent.Load() != 3 || got["payload_bytes"] != 114 ||
		got["same_target_50ms"]+got["same_target_50_to_250ms"] != 1 {
		t.Fatalf("unexpected accounted UDP forwarding: %v, ingress=%d, egress=%d", got,
			h.s.udp.nativeReceived.Load(), h.s.udp.nativeSent.Load())
	}
	t.Log("three UDP players, three packets in and three out; packet addressed to B was not copied to C")
}

func TestNativeRoutePurgePreservesFreshPacketFragmentsAndProbes(t *testing.T) {
	h := udpHarness(t)
	a, b := h.grant(1), h.grant(2)
	h.bind(a, 1, 101, 71, 10)
	h.bind(b, 2, 102, 72, 10)
	sender, receiver := h.s.registry.lookup(a.Member), h.s.registry.lookup(b.Member)
	for index, s := range []*relaySession{sender, receiver} {
		s.connected.Store(true)
		s.udp = selectedUDP(time.Now(), 10001+index)
	}
	input := newCodec(sender.up.secret, sender.up.label, sender.up.session, sender.up.keyEpoch, sender.up.mtu,
		&Budget{limit: 512 * 1024})
	if code, _ := h.routes([]Member{{ID: a.Member, Scope: 73, Epoch: 1, Active: true},
		{ID: b.Member, Scope: 73, Epoch: 1, Active: true}}, nil); code != 200 {
		t.Fatalf("install initial route: %d", code)
	}
	push := func(scope, epoch uint64) bool {
		frames, err := input.encode(a.Member, b.Member, scope, epoch, []byte{5, 6, 7})
		return err == nil && h.s.inputFrame(sender, frames[0], true)
	}
	if !push(73, 1) {
		t.Fatal("old route data did not enter recipient queue")
	}
	large := bytes.Repeat([]byte{9}, 8192)
	oldFrames, err := input.encode(a.Member, b.Member, 73, 1, large)
	if err != nil || !h.s.inputFrame(sender, oldFrames[0], true) {
		t.Fatalf("start old reassembly: %v", err)
	}
	authority := h.s.registry.authority
	actualPurge := authority.purge
	started, proceed := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-proceed:
		default:
			close(proceed)
		}
	}()
	authority.purge = func(ids []uint32) {
		close(started)
		<-proceed
		actualPurge(ids)
	}
	updated := make(chan error, 1)
	go func() {
		now := time.Now()
		updated <- authority.apply(snapshot(authority, 2, now, Member{a.Member, 74, 2, true},
			Member{b.Member, 74, 2, true}), now)
	}()
	select {
	case <-started:
	case err := <-updated:
		t.Fatalf("route did not reach its old queue cleanup: %v", err)
	case <-time.After(time.Second):
		t.Fatal("route transition did not reach purge")
	}
	if !push(74, 2) {
		t.Fatal("new route was not visible during deferred cleanup of old queue")
	}
	newFrames, err := input.encode(a.Member, b.Member, 74, 2, large)
	if err != nil || !h.s.inputFrame(sender, newFrames[0], true) {
		t.Fatalf("start new reassembly: %v", err)
	}
	probe := Packet{H: Header{Kind: 2, Source: b.Member, Target: b.Member, Scope: ^uint64(0), Epoch: 1},
		Data: make([]byte, 64), At: time.Now(), UDP: true}
	if !receiver.probes.putProbe(probe) {
		t.Fatal("queue endpoint probe")
	}
	close(proceed)
	if err := <-updated; err != nil {
		t.Fatal(err)
	}
	first, ok := receiver.q.pop()
	if !ok || first.H.Scope != 74 || first.H.Epoch != 2 || h.s.registry.purgedNative.Load() != 1 || h.s.nativeDropped.Load() != 0 {
		t.Fatal("queue cleanup lost or retained the wrong route")
	}
	if _, ok := receiver.probes.pop(); !ok {
		t.Fatal("route cleanup interrupted independent endpoint proof")
	}
	if h.s.registry.assemblyBudget.bytes.Load() != int64(len(large)) {
		t.Fatal("cleanup did not retain only the new-route reassembly")
	}
	if h.s.inputFrame(sender, oldFrames[1], true) {
		t.Fatal("retired generation fragment was accepted")
	}
	for i, frame := range newFrames[1:] {
		if !h.s.inputFrame(sender, frame, true) {
			t.Fatalf("new route reassembly failed at fragment %d", i+1)
		}
	}
	packet, ok := receiver.q.pop()
	if !ok || packet.H.Scope != 74 || !bytes.Equal(packet.Data, large) || h.s.registry.assemblyBudget.bytes.Load() != 0 ||
		h.s.registry.queueBudget.bytes.Load() != 0 {
		t.Fatal("new route lost payload or retained memory")
	}
	t.Log("retired packet and fragments removed; new queued packet, 8192-byte reassembly and endpoint probe preserved")
}
