//go:build windows

package main

import (
	"os"
	"testing"
	"time"
)

func TestPartyStateStreamRosterWindows(t *testing.T) {
	exe := os.Getenv("NINETYUS_PARTY_PUSH_EXE")
	if exe == "" {
		t.Skip("requires explicit compiled Windows pilot executable")
	}
	for _, tc := range []struct {
		name    string
		enabled bool
		legacy  bool
	}{
		{"new", true, false}, {"previous_protocol", false, false}, {"mixed", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := os.Getenv("NINETYUS_PREVIOUS_PUSH_EXE")
			if tc.legacy && previous == "" {
				t.Skip("requires explicit previous executable")
			}
			fixture := newPilotProofServer(t)
			fixture.s.partyStateStream = tc.enabled
			close(fixture.allowSecond)
			var workers [4]*normalPilotWorker
			var members []Member
			for i := range workers {
				account := uint32(i + 1)
				grant := fixture.grant(account)
				fixture.bind(grant, account, account+100, account+10, 1)
				bin := exe
				old := tc.legacy && i == 0
				if old {
					bin = previous
				}
				workers[i] = spawnNormalPilotWorker(t, fixture, bin, grant, account+100, 11+account%4, true)
				members = append(members, Member{ID: grant.Member, Scope: 81, Active: true})
				if fixture.s.registry.lookup(grant.Member).partyStateStream.Load() != (tc.enabled && !old) {
					t.Fatalf("wrong negotiated profile on worker %d", i)
				}
			}
			var current []Member
			var next time.Time
			pump := func() bool {
				if !time.Now().Before(next) {
					if code, _ := fixture.routes(current, nil); code != 200 {
						t.Fatalf("roster rejected %d", code)
					}
					next = time.Now().Add(700 * time.Millisecond)
				}
				ok := true
				for i, w := range workers {
					w.exchange(t)
					count := len(current) - 1
					if i >= len(current) {
						count = 0
					}
					if len(w.ports) != count {
						ok = false
					}
					if i < len(current) {
						for j, m := range current {
							if i != j && w.ports[m.ID] == 0 {
								ok = false
							}
						}
					}
				}
				return ok
			}
			defer func() {
				if t.Failed() {
					t.Logf("roster=%d active streams=%d requests=%d polls=%d rows=%d/%d/%d/%d", len(current), len(fixture.s.stateStreams), fixture.stateSubscriptions.Load(), fixture.legacyStateReads.Load(), len(workers[0].ports), len(workers[1].ports), len(workers[2].ports), len(workers[3].ports))
				}
			}()
			for stage, n := range []int{2, 3, 4, 2} {
				current = members[:n]
				for i := range current {
					current[i].Epoch = uint64(7 + stage)
				}
				next = time.Time{}
				want := 4
				if n > 2 && !tc.enabled {
					want -= n
				}
				if n > 2 && tc.legacy {
					want--
				}
				waitUDP(t, 4, func() bool { return pump() && len(fixture.s.stateStreams) == want })
				t.Logf("players=%d streams=%d subscriptions=%d polls=%d", n, want, fixture.stateSubscriptions.Load(), fixture.legacyStateReads.Load())
				if n != 4 {
					continue
				}
				before := fixture.stateSubscriptions.Load()
				polls := fixture.legacyStateReads.Load()
				until := time.Now().Add(3300 * time.Millisecond)
				for time.Now().Before(until) {
					pump()
					time.Sleep(30 * time.Millisecond)
				}
				delta := fixture.legacyStateReads.Load() - polls
				retries := fixture.stateSubscriptions.Load() - before
				t.Logf("four players in 3.3s retries=%d polls=%d", retries, delta)
				if !tc.legacy && retries != 0 {
					t.Fatal("unnecessary stream retries")
				}
				if want == 4 && delta > 1 || want < 4 && delta == 0 {
					t.Fatal("unexpected polling behavior")
				}
			}
			polls := fixture.legacyStateReads.Load()
			close(fixture.stopStateStreams)
			waitUDP(t, 1, func() bool { return pump() && fixture.legacyStateReads.Load() >= polls+4 })
		})
	}
}
