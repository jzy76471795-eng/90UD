package main

import (
	"sync"
	"testing"
	"time"
)

func TestNativeQueueOfferDistinguishesLimitsAndExpiry(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name        string
		limitCount  int
		limitBytes  int
		budgetBytes int64
		prefill     bool
		closed      bool
		age         time.Duration
		want        queueOffer
	}{
		{name: "closed", budgetBytes: 8, closed: true, want: queueClosed},
		{name: "count limit", budgetBytes: 8, limitCount: 1, prefill: true, want: queueCountLimit},
		{name: "byte limit", budgetBytes: 8, limitBytes: 2, want: queueByteLimit},
		{name: "shared budget", budgetBytes: 2, want: queueSharedBudgetLimit},
		{name: "age", budgetBytes: 8, age: time.Second, want: queueOfferExpired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			budget := &Budget{limit: tc.budgetBytes}
			q := newBudgetQueue(budget)
			q.limitCount, q.limitBytes = tc.limitCount, tc.limitBytes
			if tc.prefill && !q.put(Packet{Data: []byte{1}}) {
				t.Fatal("prefill failed")
			}
			if tc.closed {
				q.fail()
			}
			if got := q.offer(Packet{Data: []byte{1, 2, 3}, At: now.Add(-tc.age)}, false); got != tc.want {
				t.Fatalf("offer failure=%d, want %d", got, tc.want)
			}
			if !q.failed() || budget.bytes.Load() != 0 {
				t.Fatal("terminal native admission no longer closes and drains the queue")
			}
		})
	}
}

func TestNativeIngressCountsAuthenticatedReasons(t *testing.T) {
	h := harness(t)
	a, b := h.grant(1), h.grant(2)
	h.bind(a, 1, 101, 71, 10)
	h.bind(b, 2, 102, 72, 10)
	sender, receiver := h.s.registry.lookup(a.Member), h.s.registry.lookup(b.Member)
	sender.connected.Store(true)
	receiver.connected.Store(true)
	if code, _ := h.routes([]Member{
		{ID: a.Member, Scope: 71, Epoch: 1, Active: true},
		{ID: b.Member, Scope: 71, Epoch: 1, Active: true},
	}, nil); code != 200 {
		t.Fatalf("install authorized route: %d", code)
	}
	encoder := newCodec(sender.up.secret, sender.up.label, sender.up.session, sender.up.keyEpoch, sender.up.mtu,
		&Budget{limit: 512 * 1024})
	frame := func(epoch uint64) []byte {
		frames, err := encoder.encode(a.Member, b.Member, 71, epoch, []byte{1, 2, 3})
		if err != nil || len(frames) != 1 {
			t.Fatalf("encode native fixture: %v", err)
		}
		return frames[0]
	}
	if h.s.inputFrame(sender, frame(2), false) || h.s.inputFrame(sender, frame(1), true) {
		t.Fatal("unauthorized scope or wrong carrier was accepted")
	}
	corrupt := frame(1)
	corrupt[len(corrupt)-1] ^= 1
	if h.s.inputFrame(sender, corrupt, false) {
		t.Fatal("corrupt frame accepted")
	}
	receiver.connected.Store(false)
	if h.s.inputFrame(sender, frame(1), false) {
		t.Fatal("disconnected recipient accepted")
	}
	receiver.connected.Store(true)
	receiver.q.limitCount = 1
	if !h.s.inputFrame(sender, frame(1), false) || h.s.inputFrame(sender, frame(1), false) {
		t.Fatal("native queue capacity handling changed")
	}
	path := sender.transport(71, 1, time.Now())
	if !sender.failTransport(path) {
		t.Fatal("failed to retire test path")
	}
	const readers = 24
	var workers sync.WaitGroup
	for i := 0; i < readers; i++ {
		raw := frame(1)
		workers.Go(func() {
			if h.s.inputFrame(sender, raw, false) {
				t.Error("failed route accepted")
			}
			_ = h.s.nativeIngressSummary()
			_ = h.s.nativeQueueSummary()
		})
	}
	workers.Wait()
	control := h.s.statusFor([]uint32{})
	ingress := control["native_ingress_detail"].(map[string]uint64)
	if ingress["authority_rejected_frames"] != 1 || ingress["wrong_carrier_frames"] != 1 ||
		ingress["recipient_unavailable_datagrams"] != 1 || ingress["fixed_attempt_failed_frames"] != readers ||
		ingress["session_unavailable_frames"] != 0 || ingress["udp_source_rate_frames"] != 0 {
		t.Fatalf("unexpected ingress reasons: %v", ingress)
	}
	queue := control["native_queue_detail"].(map[string]uint64)
	if queue["queue_full_packets"] != 1 || queue["expired_before_write"] != 0 ||
		h.s.congested.Load() != 1 || h.s.nativeDropped.Load() != 0 ||
		!receiver.closed.Load() || h.s.registry.queueBudget.bytes.Load() != 0 {
		t.Fatalf("unexpected native queue accounting: %v", queue)
	}
}

func TestNativeQueueWriterExpiryKeepsSeparateReason(t *testing.T) {
	h := harness(t)
	g := h.grant(1)
	s := h.s.registry.lookup(g.Member)
	if !s.q.put(Packet{H: Header{Kind: 1}, Data: []byte{1}}) {
		t.Fatal("prefill failed")
	}
	s.q.mu.Lock()
	s.q.items[0].At = time.Now().Add(-time.Second)
	s.q.mu.Unlock()
	h.edge(g)
	await(t, func() bool {
		return h.s.nativeQueueReason[queueWriteExpired].Load() == 1
	})
	if h.s.congested.Load() != 1 || h.s.nativeQueueReason[queueOfferExpired].Load() != 0 ||
		h.s.nativeDropped.Load() != 0 {
		t.Fatal("writer expiry incorrectly counted as an offer, proof or write failure")
	}
}
