package main

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func rosterFixture() *edgeClient {
	e := &edgeClient{nodes: make(map[uint32]*edgeRoute)}
	e.cfg.peerOnly = true
	e.remote.Active = true
	e.remote.Version = 1
	e.native.Context, e.native.Socket = 4, 5
	e.deadline = time.Now().Add(10 * time.Second)
	for _, id := range []uint32{2, 3} {
		e.nodes[id] = &edgeRoute{Route: localRoute{Member: id}, Context: 4}
	}
	return e
}

func TestRosterInitialWaitLocalOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := rosterFixture()
		f := e.pilotSnapshots()[2]
		start := time.Now()
		go func() {
			time.Sleep(25 * time.Millisecond)
			e.mu.Lock()
			e.published = 1
			e.mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			e.mu.Lock()
			e.native.Installed = 1
			e.mu.Unlock()
		}()
		if err := e.waitRosterInstall(t.Context(), f); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d != 40*time.Millisecond || !e.peerNext.IsZero() {
			t.Fatalf("unexpected delay or signaling budget use: %v", d)
		}
		if err := e.waitRosterInstall(t.Context(), f); err != nil || time.Since(start) != 40*time.Millisecond {
			t.Fatal("already installed binding must not sleep")
		}
	})
}

func TestRosterNeverPromotesInvalidBinding(t *testing.T) {
	for name, change := range map[string]func(*edgeClient){
		"view":       func(e *edgeClient) { e.remote.Version++ },
		"scope":      func(e *edgeClient) { e.remote.Transport.Scope++ },
		"epoch":      func(e *edgeClient) { e.remote.Transport.Epoch++ },
		"socket":     func(e *edgeClient) { e.native.Socket++ },
		"context":    func(e *edgeClient) { e.native.Context++ },
		"removed":    func(e *edgeClient) { delete(e.nodes, 2) },
		"other_left": func(e *edgeClient) { delete(e.nodes, 3) },
		"replaced":   func(e *edgeClient) { e.nodes[2] = &edgeRoute{Route: localRoute{Member: 2}, Context: 4} },
	} {
		t.Run(name, func(t *testing.T) {
			e := rosterFixture()
			e.quality.established(2, partyWireDirectUDP, time.Now())
			f := e.pilotSnapshots()[2]
			e.published, e.native.Installed = 1, 1
			change(e)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if !errors.Is(e.waitRosterInstall(ctx, f), errPilotPrior) || !e.peerNext.IsZero() {
				t.Fatal("stale roster accepted or attempted signaling")
			}
		})
	}
}

func TestRosterPendingDoesNotSpendPeerSignal(t *testing.T) {
	for name, change := range map[string]func(*edgeClient){
		"native":           func(e *edgeClient) { e.native.Installed = 0 },
		"unpublished":      func(e *edgeClient) { e.published = 0 },
		"expired":          func(e *edgeClient) { e.deadline = time.Now() },
		"inactive":         func(e *edgeClient) { e.remote.Active = false },
		"failed_transport": func(e *edgeClient) { e.remote.Transport.Failed = true },
		"failed_path":      func(e *edgeClient) { e.pathFailed = true },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := rosterFixture()
				e.directPilot = true
				e.published, e.native.Installed = 1, 1
				f := e.pilotSnapshots()[2]
				change(e)
				ctx, cancel := context.WithTimeout(t.Context(), 650*time.Millisecond)
				defer cancel()
				start := time.Now()
				e.runDirectOnce(ctx, f)
				if time.Since(start) != 650*time.Millisecond || !e.peerNext.IsZero() {
					t.Fatal("ignored timeout or spent a signaling slot on an invalid lease")
				}
			})
		})
	}
}

func TestRosterChangeRevalidatesWithoutExtraTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := rosterFixture()
		e.quality.established(2, partyWireDirectWSS, time.Now())
		ticks := make(chan time.Time)
		started := make(chan pilotFence, 12)
		unblock := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		defer func() {
			select {
			case <-unblock:
			default:
				close(unblock)
			}
		}()
		go e.supervisePilotWorkers(ctx, ticks, func(ctx context.Context, f pilotFence) {
			started <- f
			<-ctx.Done()
			if f.view == 1 {
				<-unblock
			}
		})
		tick := func() { ticks <- time.Now(); synctest.Wait() }
		expect := func(view uint64, ids ...uint32) {
			t.Helper()
			if len(started) != len(ids) {
				t.Fatalf("view %d: got %d starts, want %d", view, len(started), len(ids))
			}
			seen := map[uint32]bool{}
			for range ids {
				f := <-started
				if f.view != view || f != e.pilotSnapshots()[f.node.Route.Member] || seen[f.node.Route.Member] {
					t.Fatal("stale or duplicate worker")
				}
				seen[f.node.Route.Member] = true
			}
			for _, id := range ids {
				if !seen[id] {
					t.Fatalf("missing worker %d", id)
				}
			}
		}
		tick()
		expect(1, 2, 3)
		e.mu.Lock()
		e.remote.Version = 2
		e.nodes[4] = &edgeRoute{Route: localRoute{Member: 4}, Context: 4}
		e.mu.Unlock()
		tick()
		expect(2, 4) // peers 2 and 3 are still cleaning up
		e.mu.Lock()
		e.remote.Version = 3
		delete(e.nodes, 3)
		e.mu.Unlock()
		close(unblock)
		synctest.Wait()
		expect(3, 2, 4) // no timer tick; never restart the removed member
		tick()
		expect(3)
		e.mu.Lock()
		e.remote.Version = 4
		delete(e.nodes, 4)
		e.mu.Unlock()
		tick()
		expect(4, 2)
	})
}
