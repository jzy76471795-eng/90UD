package main

import (
	"slices"
	"testing"
	"time"
)

func syntheticWarmWSS(now time.Time) *edgeClient {
	e := queuedProbeEdge()
	e.cfg.peerOnly = true
	e.peerRecovery = true
	e.managedRelayWire = true
	e.native = nativeReport{Actor: 5, Context: 1, Port: 3, Socket: 4}
	e.remote = remoteView{Boot: "fixture", Member: 1, Binding: binding{Actor: 5}, warmProbe: true, extendedUDP: true, Version: 1}
	e.nativeAt = now
	e.deadline = now.Add(time.Second)
	return e
}

func TestWarmWSSCadence(t *testing.T) {
	for _, rtt := range []time.Duration{30 * time.Millisecond, 125 * time.Millisecond, 220 * time.Millisecond} {
		var s warmWSSSchedule
		now := time.Now()
		e := syntheticWarmWSS(now)
		count := map[int]int{}
		for tick := 0; tick < 240; tick++ {
			at := now.Add(time.Duration(tick) * edgePollTick)
			e.nativeAt = at
			e.deadline = at.Add(750 * time.Millisecond)
			sizes, ok, exit := s.plan(e, e.remote, true, at)
			if !ok || exit {
				t.Fatal("lost warm mode")
			}
			for _, size := range sizes {
				count[size]++
				e.noteWarmEcho(size, at, at.Add(rtt))
			}
		}
		want := 60
		if rtt < edgePollTick/2 {
			want = 48
		}
		if count[64] != 60 || count[512] != 60 || count[8192] != want {
			t.Fatal("probe count", rtt, count)
		}
		t.Logf("60 s simulated RTT=%s: 64=%d 512=%d 8192=%d", rtt, count[64], count[512], count[8192])
	}
}

func TestWarmWSSMissingAck(t *testing.T) {
	for _, miss := range warmSizes {
		var s warmWSSSchedule
		now := time.Now()
		e := syntheticWarmWSS(now)
		var first, retries int
		for i := 0; i <= 8; i++ {
			at := now.Add(time.Duration(i) * edgePollTick)
			e.nativeAt = at
			e.deadline = at.Add(time.Second)
			sizes, ok, _ := s.plan(e, e.remote, true, at)
			if !ok {
				t.Fatal("lost warm mode")
			}
			for _, size := range sizes {
				if size == miss && i > 0 {
					if first == 0 {
						first = i
					} else {
						if i != first+1 {
							t.Fatal("wrong retry timing", miss, i)
						}
						retries++
					}
					// A delayed echo of the original challenge must not count.
					e.noteWarmEcho(size, now, at.Add(10*time.Millisecond))
					continue
				}
				e.noteWarmEcho(size, at, at.Add(20*time.Millisecond))
			}
		}
		if retries != 1 {
			t.Fatal("expected one early retry", miss, retries)
		}
	}
}

func TestWarmWSSStatusChange(t *testing.T) {
	for _, change := range []func(*edgeClient){
		func(e *edgeClient) { e.cfg.peerOnly = false }, func(e *edgeClient) { e.managedRelayWire = false },
		func(e *edgeClient) { e.peerRecovery = false }, func(e *edgeClient) { e.remote.warmProbe = false },
		func(e *edgeClient) { e.remote.idleProbe = true }, func(e *edgeClient) { e.remote.Active = true },
		func(e *edgeClient) { e.remote.Transport.Epoch = 1 }, func(e *edgeClient) { e.remote.Transport.Scope = 2 },
		func(e *edgeClient) { e.remote.extendedUDP = false }, func(e *edgeClient) { e.pilotWSSDown.Store(true) },
		func(e *edgeClient) { e.pathFailed = true }, func(e *edgeClient) { e.deadline = e.nativeAt },
		func(e *edgeClient) { e.remote.Peers = []localRoute{{}} }, func(e *edgeClient) { e.nativeAt = time.Time{} },
	} {
		now := time.Now()
		e := syntheticWarmWSS(now)
		var s warmWSSSchedule
		s.plan(e, e.remote, true, now)
		change(e)
		if _, ok, exit := s.plan(e, e.remote, true, now.Add(edgePollTick)); ok || !exit {
			t.Fatal("incorrect warm after transition")
		}
		if _, _, exit := s.plan(e, e.remote, true, now.Add(edgePollTick*2)); exit {
			t.Fatal("repeated exit")
		}
	}
	for _, change := range []func(*edgeClient){func(e *edgeClient) { e.native.Context++ }, func(e *edgeClient) { e.native.Socket++ }, func(e *edgeClient) { e.remote.Binding.Key++ }, func(e *edgeClient) { e.remote.Version++ }} {
		now := time.Now()
		e := syntheticWarmWSS(now)
		var s warmWSSSchedule
		s.plan(e, e.remote, true, now)
		change(e)
		if sizes, ok, _ := s.plan(e, e.remote, true, now.Add(edgePollTick)); !ok || !slices.Equal(sizes, warmSizes[:]) {
			t.Fatal("did not re-prove new binding")
		}
	}
}

func TestWarmWSSReadAuthenticatedEchoes(t *testing.T) {
	now := time.Now()
	e := syntheticWarmWSS(now)
	e.down = newCodec(make([]byte, 32), "warm-proof", 7, 1, 1200, &Budget{limit: 512 * 1024})
	source := newCodec(make([]byte, 32), "warm-proof", 7, 1, 1200, &Budget{limit: 512 * 1024})
	if err := e.probeSizes(false, warmSizes[:]); err != nil {
		t.Fatal(err)
	}
	if e.warmEchoes != ([3]warmEcho{}) {
		t.Fatal("sending became evidence")
	}
	for i := 0; i < 3; i++ {
		packet, ok := e.control.pop()
		if !ok {
			t.Fatal("missing probe")
		}
		frames, err := source.encodeTransport(1, 1, ^uint64(0), 1, packet.Data, 2, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range frames {
			if err := e.acceptFrame(frame, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, echo := range e.warmEchoes {
		if echo.sent.Before(now) || echo.received.Before(echo.sent) {
			t.Fatal("missing accepted echo")
		}
	}
}
