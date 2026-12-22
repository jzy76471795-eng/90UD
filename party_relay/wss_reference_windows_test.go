//go:build windows

package main

import (
	"bytes"
	"net/http"
	"os"
	"partyrelay/directparty"
	"testing"
	"time"
)

// Two real edge processes and one authorized TLS loopback relay. Negotiate
// independently on the two WSS hops. The older hop sees record-v1 only.
func TestWSSReferenceWindowsMixed(t *testing.T) {
	newWorker, oldWorker := os.Getenv("NINETYUS_REF_WORKER"), os.Getenv("NINETYUS_REF_LEGACY")
	if newWorker == "" || oldWorker == "" {
		t.Skip("requires the current and previous x86 workers")
	}
	for _, mixed := range []bool{false, true} {
		second, label := newWorker, "both-current"
		if mixed {
			second, label = oldWorker, "previous-second"
		}
		t.Run(label, func(t *testing.T) {
			t.Setenv("NINETYUS_TEST_LAUNCHER_FLAGS", "")
			f := newPilotProofServer(t)
			f.s.orderedReliable = true
			close(f.allowSecond)
			one, two := f.grant(1), f.grant(2)
			f.bind(one, 1, 101, 11, 1)
			f.bind(two, 2, 102, 12, 1)
			a := spawnPilotWorkerWithLANWSS(t, f, newWorker, one, 101, 12, true, false)
			b := spawnPilotWorkerWithLANWSS(t, f, second, two, 102, 11, true, false)
			rows := []Member{{ID: one.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, Active: true}, {ID: two.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, Active: true}}
			next := time.Time{}
			pump := func() {
				if time.Now().After(next) {
					if code, _ := f.routes(rows, nil); code != http.StatusOK {
						t.Fatal("roster")
					}
					next = time.Now().Add(time.Second)
				}
				a.exchange(t)
				b.exchange(t)
			}
			waitUDP(t, 5, func() bool { pump(); return a.port != 0 && b.port != 0 && f.mode(one, two) == directparty.Direct })
			f.s.registry.mu.RLock()
			view := f.s.registry.view
			f.s.registry.mu.RUnlock()
			lab := f.s.directParty
			lab.mu.Lock()
			team := lab.teams[directparty.Team{Scope: wssFixtureScope, Epoch: wssFixtureEpoch}]
			state, _ := team.coordinator.Current(directparty.Pair{Low: one.Member, High: two.Member}, time.Now())
			lab.mu.Unlock()
			req := directSignedRequest(t, f.http.URL, directSignalPath, one, directSignalRequest{Peer: two.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, View: view, Context: a.context, Revision: state.Revision, Action: "fallback"})
			current := directExpectResponse(t, f.client, req, 1, http.StatusOK)
			// OrderedReliable is only published on the next regular probe.
			if current.Mode != "relay" || current.PairWire != managedRelayWireProfile {
				t.Fatal("managed WSS fallback not selected")
			}
			for i := 0; i < 8; i++ {
				time.Sleep(70 * time.Millisecond)
				pump()
			}
			first := f.s.registry.lookup(one.Member).wssRepetition
			last := f.s.registry.lookup(two.Member).wssRepetition
			if first == nil || last == nil || !first.referenceDeflate || last.referenceDeflate == mixed {
				t.Fatal("negotiation")
			}
			for i := 0; i < 2; i++ {
				from, to := a, b
				if i == 1 {
					from, to = b, a
				}
				base := syntheticEventPacket(12, 8)
				ack := []byte{0, 2, 42, 0, 0, 0, 0, 0}
				transferPilotBytes(t, from, to, base)
				// Let both independent dictionary receipts return on the TLS sockets.
				time.Sleep(80 * time.Millisecond)
				pump()
				mix := bytes.Join([][]byte{base, ack, ack, syntheticEventPacket(13, 80)}, nil)
				for j := 0; j < 3; j++ {
					transferPilotBytes(t, from, to, mix)
					transferPilotBytes(t, from, to, ack)
				}
			}
			if first.packedRefReceived.Load() != 3 || first.packedRefSent.Load() != 3 ||
				(mixed && (last.packedRefReceived.Load() != 0 || last.packedRefSent.Load() != 0)) ||
				(!mixed && (last.packedRefReceived.Load() != 3 || last.packedRefSent.Load() != 3)) ||
				f.s.nativeForwarded.Load() != 14 || f.mode(one, two) != directparty.Relay {
				t.Fatalf("unexpected references in/out first=%d/%d second=%d/%d forwarded=%d", first.packedRefReceived.Load(), first.packedRefSent.Load(), last.packedRefReceived.Load(), last.packedRefSent.Load(), f.s.nativeForwarded.Load())
			}
		})
	}
}
