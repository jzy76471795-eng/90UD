package main

import (
	"net/http"
	"testing"
	"time"

	"partyrelay/directparty"
)

func TestMediaGateLifetime(t *testing.T) {
	now := time.Now()
	p := directparty.Pair{Low: 1, High: 2}
	a := &Authority{town: map[uint32]bool{1: true, 2: true}, expires: now.Add(5 * time.Second)}
	s := Snapshot{Version: 1, Issued: now.UnixMilli(), town: a.town}
	s.setMediaGate([]peerRoomMember{}, []uint32{1, 2})
	a.installMediaGate(s, now)
	for _, step := range []time.Duration{0, 750 * time.Millisecond, 751 * time.Millisecond, 1249 * time.Millisecond, 1250 * time.Millisecond} {
		phase, town, batch := a.mediaPhase(p, now.Add(step))
		if phase != 0 || town != (step < 1250*time.Millisecond) || batch != (step <= 750*time.Millisecond) {
			t.Fatal("wrong town gate lifetime", step)
		}
	}
	first := a.mediaGate.continuity
	s.Version++
	s.Issued = now.Add(time.Second).UnixMilli()
	a.installMediaGate(s, now.Add(time.Second))
	if a.mediaGate.continuity != first {
		t.Fatal("normal renewal retired trial")
	}
	s.Version++
	s.Issued = now.Add(2300 * time.Millisecond).UnixMilli()
	a.installMediaGate(s, now.Add(2500*time.Millisecond))
	if a.mediaGate.continuity == first || a.mediaGate.until.Sub(now) != 3550*time.Millisecond {
		t.Fatal("snapshot pause or age ignored")
	}
	if s.setMediaGate([]peerRoomMember{{1, 1}, {1, 2}}, []uint32{1, 2}) || s.town[1] || s.mediaGate.rooms[1] != 0 || s.mediaGate.batch[1] {
		t.Fatal("ambiguous evidence accepted")
	}
	s.town = map[uint32]bool{1: true, 2: true}
	if s.setMediaGate(nil, []uint32{1, 2}) || len(s.town) != 0 || len(s.mediaGate.batch) != 0 {
		t.Fatal("partial I snapshot granted batching")
	}
}

func TestRoomTrialIsolation(t *testing.T) {
	for _, other := range []string{"room", "room-duplicate", "bundle"} {
		t.Run(other, func(t *testing.T) {
			f := newPeerMonitorFixture(t, true, true, "room", other)
			a, b := f.actors[0], f.actors[1]
			ids := []uint32{a.grant.Member, b.grant.Member}
			roster := []Member{{ID: ids[0], Scope: 81, Epoch: 7, Active: true}, {ID: ids[1], Scope: 81, Epoch: 7, Active: true}}
			room := func(x, y uint64) []peerRoomMember { return []peerRoomMember{{ids[0], x}, {ids[1], y}} }
			set := func(town []uint32, rs []peerRoomMember, batch []uint32) {
				t.Helper()
				code, status := f.routesWithGate(roster, nil, true, town, rs, batch)
				if code != 200 || status["peer_media_gate_v1"] != true {
					t.Fatal("gate snapshot rejected")
				}
				f.s.registry.mu.RLock()
				defer f.s.registry.mu.RUnlock()
				if f.view != f.s.registry.view {
					t.Fatal("media gate reset live routes")
				}
			}
			call := func(src, dst directFixtureActor, q directSignalRequest, code int) directSignalReply {
				t.Helper()
				time.Sleep(85 * time.Millisecond)
				f.refresh(t, src)
				f.refresh(t, dst)
				r := f.signal(t, src, dst, q, code)
				if r.PeerCompact != (other == "room" && (r.Mode == "direct" || r.Mode == "direct_wss")) {
					t.Fatal("codec negotiation")
				}
				return r
			}
			poll := directSignalRequest{Action: "probe"}
			init := call(a, b, poll, http.StatusOK)
			w := call(a, b, directSignalRequest{Action: "fallback", Revision: init.Revision}, 200)
			stable := exerciseSignedPeerWSS(t, a, b, call, w, nil)
			if stable.Mode != "direct_wss" {
				t.Fatal("missing WSS route")
			}
			lab := f.s.directParty
			pair := directparty.Pair{Low: min(ids[0], ids[1]), High: max(ids[0], ids[1])}
			// Gate-only unit test. The real-time x86 run above exercises the
			// actual 15 second timer and real UDP commit.
			openCooldown := func() {
				lab.mu.Lock()
				defer lab.mu.Unlock()
				live := lab.teams[directparty.Team{Scope: 81, Epoch: 7}]
				v, _ := live.coordinator.Inspect(pair)
				live.retryFor(v, time.Now()).next = time.Time{}
			}
			openCooldown()
			check := func(wantReady bool, phase uint64, batch bool) {
				t.Helper()
				r := call(a, b, poll, 200)
				if r.Revision != stable.Revision || r.Mode != stable.Mode || r.TownReady != wantReady || r.RoomPhase != phase || r.PeerBatch != batch {
					t.Fatal("unexpected phase, batch or carrier")
				}
			}
			set(ids, []peerRoomMember{}, ids[:1])
			check(true, 0, false)
			set(ids, []peerRoomMember{}, ids)
			check(true, 0, true)
			set(nil, room(31, 32), ids)
			check(false, 0, false)
			if f.s.peerMetrics.snapshot()["upgrade_room_mismatch_responses"] == 0 {
				t.Fatal("missing phase mismatch counter")
			}
			set(nil, room(32, 32), ids)
			trial := directSignalRequest{Action: "probe", TrialOf: stable.Revision, RoomPhase: 32}
			if other != "room" {
				check(false, 0, false)
				call(a, b, trial, 409)
				if f.s.peerMetrics.snapshot()["upgrade_room_unsupported"] == 0 {
					t.Fatal("missing compatibility metric")
				}
				return
			}
			check(true, 32, false)
			if f.s.peerMetrics.snapshot()["upgrade_room_ready_responses"] == 0 {
				t.Fatal("missing eligibility counter")
			}
			stale := trial
			stale.RoomPhase = 31
			call(a, b, stale, 409)
			r := call(a, b, trial, 200)
			if r.Mode != "probing" || r.PeerBatch || r.PeerCompact {
				t.Fatal("trial exposed active capabilities")
			}
			set(nil, room(33, 33), ids)
			call(b, a, trial, 409)
			openCooldown()
			trial.RoomPhase = 33
			next := call(a, b, trial, 200)
			if next.Mode != "probing" || next.Revision <= r.Revision {
				t.Fatal("stale trial still pending")
			}
			set(nil, []peerRoomMember{}, []uint32{})
			call(b, a, trial, 409)
			check(false, 0, false)
			events := f.s.peerMetrics.snapshot()
			if events["upgrade_phase_changed"] != 1 || events["upgrade_gate_revoked"] != 1 || events["upgrade_room_started"] != 2 || events["upgrade_room_committed"] != 0 || events["upgrade_phase_stale"] < 2 || f.s.nativeForwarded.Load() != 0 {
				t.Fatal("unexpected recovery counters", events)
			}
		})
	}
}
