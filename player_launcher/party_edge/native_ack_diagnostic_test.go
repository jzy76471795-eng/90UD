package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"net"
	"net/url"
	"testing"
	"time"
)

// The test can arm an isolated edge. This method is absent from normal builds
// and does not accept the native parent/grant path used by the launcher.
func armSyntheticACKAudit(t *testing.T, e *edgeClient, peer uint32, slots [2]ackDiagnosticSlots, duration time.Duration) *edgeACKDiagnostic {
	t.Helper()
	endpoint, err := url.Parse(e.cfg.Relay)
	if err != nil || !net.ParseIP(endpoint.Hostname()).IsLoopback() || e.cfg.ParentIPC ||
		duration <= 0 || duration > ackDiagnosticMaxDuration {
		t.Fatal("ACK diagnostic requires an isolated synthetic edge and a short window")
	}
	e.mu.RLock()
	d := &edgeACKDiagnostic{node: e.nodes[peer], path: e.remote.Transport, view: e.remote.Version,
		nativeSocket: e.native.Socket, slots: slots, start: time.Now()}
	e.mu.RUnlock()
	if d.node == nil || d.path.Scope == 0 || d.path.Epoch == 0 || d.path.Failed {
		t.Fatal("established synthetic route missing")
	}
	d.until = d.start.Add(duration)
	_, _ = rand.Read(d.key[:])
	if !e.ackDiagnostic.CompareAndSwap(nil, d) {
		t.Fatal("ACK sample already installed")
	}
	timer := time.AfterFunc(duration, func() { e.ackDiagnostic.CompareAndSwap(d, nil) })
	t.Cleanup(func() {
		timer.Stop()
		e.ackDiagnostic.CompareAndSwap(d, nil)
		d.mu.Lock()
		clear(d.records)
		d.records = nil
		d.closed = true
		d.mu.Unlock()
	})
	return d
}

func diagACK(slot byte, base uint32, bits byte, bitmap []byte) []byte {
	packet := make([]byte, 8+int(bits)/8)
	packet[1], packet[6] = slot, bits
	binary.LittleEndian.PutUint32(packet[2:6], base)
	copy(packet[7:], bitmap)
	return packet
}

func diagReliable(slot byte, sequence uint32) []byte {
	packet := progressGame(4, true)
	packet[7] = slot
	binary.LittleEndian.PutUint32(packet[1:5], sequence)
	return packet
}

func TestNativeACKDiagnosticFrameRules(t *testing.T) {
	first := diagACK(3, 100, 8, []byte{0x81, 0xff})
	packet := append(first, diagReliable(4, 101)...)
	var buffer [4]ackDiagnosticRecord
	rows, ok := parseACKDiagnosticDatagram(packet, &[32]byte{}, buffer[:0])
	if !ok || len(rows) != 2 || rows[0].slot != 3 || rows[1].slot != 4 ||
		!rows[0].confirms(99) || !rows[0].confirms(100) || !rows[0].confirms(107) ||
		rows[0].confirms(101) || rows[0].confirms(108) {
		t.Fatal("ACK base, bitmap, padding or reliable framing was interpreted incorrectly")
	}
	zeroBitACK, ok := parseACKDiagnosticDatagram(diagACK(3, 100, 0, []byte{0xff}), &[32]byte{}, buffer[:0])
	if !ok || !zeroBitACK[0].confirms(99) || zeroBitACK[0].confirms(100) {
		t.Fatal("zero-bit ACK did not stop at the exclusive cumulative base")
	}
	for _, invalid := range [][]byte{packet[:len(packet)-1], append(packet, 42), diagACK(3, 0xffffffff, 1, []byte{0x80})} {
		if _, ok := parseACKDiagnosticDatagram(invalid, &[32]byte{}, buffer[:0]); ok {
			t.Fatal("malformed native frame or ambiguous sequence wrap was accepted")
		}
	}
}

func TestNativeACKDiagnosticWindowAndCapacity(t *testing.T) {
	start := time.Now()
	d := &edgeACKDiagnostic{start: start, until: start.Add(time.Second), slots: [2]ackDiagnosticSlots{{2, 5}, {4, 6}}}
	d.observe(start.Add(-time.Nanosecond), true, diagReliable(2, 50))
	d.observe(start.Add(time.Second), true, diagReliable(2, 50))
	for sequence := range uint32(ackDiagnosticMaxRecords) {
		d.observe(start, true, diagReliable(2, sequence))
	}
	d.observe(start, false, diagACK(5, 100, 0, nil))
	result := d.finish()
	if result.DFOToEdge.ReliableRecords != ackDiagnosticMaxRecords || result.IgnoredAfterCapacity != 1 ||
		result.DFOToEdge.CumulativeACKMatches != 0 || d.records != nil {
		t.Fatal("bounded sample accepted out-of-window frames, exceeded capacity, or retained trace")
	}
}

func TestNativeACKDiagnosticStateAndViewBoundaries(t *testing.T) {
	start := time.Now()
	d := &edgeACKDiagnostic{start: start, until: start.Add(time.Second)}
	offset := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	if d.stateRPCStarted(offset(-1)) != -1 || d.stateRPCStarted(offset(1000)) != -1 {
		t.Fatal("state RPC start outside the diagnostic window was accepted")
	}
	first := d.stateRPCStarted(offset(12))
	pending := d.stateRPCStarted(offset(15))
	d.noteViewInvalidation(offset(70))
	d.noteViewInvalidation(offset(80))
	d.stateRPCFinished(first, offset(81), false)
	d.stateRPCFinished(pending, offset(1000), true)
	d.observe(offset(92), true, diagReliable(2, 50))
	if d.stateRPCStarted(offset(90)) != -1 ||
		d.viewInvalidatedMS == nil || *d.viewInvalidatedMS != 70 {
		t.Fatal("the first fixed-view invalidation was not retained")
	}
	if len(d.records) != 0 {
		t.Fatal("native data was accepted after its route view changed")
	}
	_ = d.finish()
	d.stateRPCFinished(pending, offset(99), true)
	if event := d.stateRPC[first]; event.StartMS != 12 || event.ResultMS == nil ||
		*event.ResultMS != 81 || event.Success == nil || *event.Success {
		t.Fatal("the failure of a state RPC registered before invalidation was lost")
	}
	if d.stateRPC[pending].ResultMS != nil {
		t.Fatal("an incomplete RPC or invalidated native data crossed the diagnostic boundary")
	}
}

func TestNativeACKDiagnosticDoesNotInferOrderFromTiedSocketTimes(t *testing.T) {
	start := time.Now()
	d := &edgeACKDiagnostic{start: start, until: start.Add(time.Second), slots: [2]ackDiagnosticSlots{{2, 5}, {4, 6}}}
	d.observe(start, true, diagReliable(2, 8))
	d.observe(start.Add(time.Millisecond), true, diagReliable(2, 8))
	d.observe(start.Add(time.Millisecond), false, diagACK(5, 9, 0, nil))
	got := d.finish().DFOToEdge
	if got.CumulativeACKMatches != 1 || got.TiedObservationOrder != 1 ||
		got.RetryBeforeObservedACK != 0 || got.RetryAfterObservedACK != 0 {
		t.Fatalf("tied clock readings were treated as sequence ordering: %+v", got)
	}
}

func transferSyntheticNative(t *testing.T, from, to *edgeClient, source, target *net.UDPConn, payload []byte) {
	t.Helper()
	from.mu.RLock()
	port := from.nodes[to.cfg.Grant.Member].Route.Local
	from.mu.RUnlock()
	n, err := source.WriteToUDP(payload, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)})
	if err != nil || n != len(payload) {
		t.Fatalf("synthetic DFO write: %v", err)
	}
	_ = target.SetReadDeadline(time.Now().Add(2 * time.Second))
	buffer := make([]byte, maxNative)
	n, _, err = target.ReadFromUDP(buffer)
	if err != nil || !bytes.Equal(buffer[:n], payload) {
		t.Fatalf("diagnostic changed synthetic DFO delivery: %v", err)
	}
}

func TestNativeACKDiagnosticAtBothEdgeSocketBoundaries(t *testing.T) {
	h := udpHarness(t)
	a, b := h.grant(1), h.grant(2)
	h.bind(a, 1, 101, 71, 10)
	h.bind(b, 2, 102, 72, 10)
	edgeA, dfoA := productTestEdge(t, h, a, 101)
	edgeB, dfoB := productTestEdge(t, h, b, 102)
	waitUDP(t, 6, func() bool { return edgeA.udpDestination(false) != nil && edgeB.udpDestination(false) != nil })
	if code, _ := h.routes([]Member{
		{ID: a.Member, Scope: 91, Epoch: 1, Active: true},
		{ID: b.Member, Scope: 91, Epoch: 1, Active: true},
	}, nil); code != 200 {
		t.Fatalf("publish synthetic group: %d", code)
	}
	waitUDP(t, 3, func() bool {
		hdr := Header{Kind: 1, Source: a.Member, Target: b.Member, Scope: 91, Epoch: 1}
		return edgeA.permits(hdr) && edgeB.permits(hdr)
	})
	if edgeA.ackDiagnostic.Load() != nil || edgeB.ackDiagnostic.Load() != nil {
		t.Fatal("an ordinary edge cannot enable diagnostics on login")
	}
	diagnosticA := armSyntheticACKAudit(t, edgeA, b.Member, [2]ackDiagnosticSlots{{2, 5}, {8, 4}}, 5*time.Second)
	diagnosticB := armSyntheticACKAudit(t, edgeB, a.Member, [2]ackDiagnosticSlots{{8, 4}, {2, 5}}, 5*time.Second)
	payload := diagReliable(2, 100)
	transferSyntheticNative(t, edgeA, edgeB, dfoA, dfoB, payload)
	time.Sleep(3 * time.Millisecond)
	transferSyntheticNative(t, edgeA, edgeB, dfoA, dfoB, payload) // Exercise a retry before reverse ACK.
	time.Sleep(3 * time.Millisecond)
	transferSyntheticNative(t, edgeB, edgeA, dfoB, dfoA, diagACK(5, 101, 0, nil))
	time.Sleep(3 * time.Millisecond)
	transferSyntheticNative(t, edgeA, edgeB, dfoA, dfoB, payload) // Artificial fixture retry after ACK.
	transferSyntheticNative(t, edgeB, edgeA, dfoB, dfoA, diagReliable(8, 43))
	transferSyntheticNative(t, edgeA, edgeB, dfoA, dfoB, diagACK(4, 43, 1, []byte{0x80}))
	waitUDP(t, 1, func() bool {
		diagnosticA.mu.Lock()
		aCount := len(diagnosticA.records)
		diagnosticA.mu.Unlock()
		diagnosticB.mu.Lock()
		bCount := len(diagnosticB.records)
		diagnosticB.mu.Unlock()
		return aCount == 6 && bCount == 6
	})
	for _, pair := range []struct {
		edge   *edgeClient
		sample *edgeACKDiagnostic
		a      bool
	}{{edgeA, diagnosticA, true}, {edgeB, diagnosticB, false}} {
		pair.edge.ackDiagnostic.CompareAndSwap(pair.sample, nil)
		got := pair.sample.finish()
		data, reverse := got.DFOToEdge, got.EdgeToDFO
		if !pair.a {
			data, reverse = reverse, data
		}
		if data.ReliableRecords != 3 || data.SameBodyRetries != 2 || data.CumulativeACKMatches != 1 ||
			data.RetryBeforeObservedACK != 1 || data.RetryAfterObservedACK != 1 ||
			data.FirstObservedACKAfterRepeat != 1 || reverse.ReliableRecords != 1 || reverse.SelectiveACKMatches != 1 ||
			got.UnparsedOrOversized != 0 || got.IgnoredAfterCapacity != 0 {
			t.Fatalf("unexpected aggregate on synthetic edge: %+v", got)
		}
	}
}
