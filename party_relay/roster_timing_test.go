package main

import (
	"partyrelay/directparty"
	"testing"
	"time"
)

// Offline characterization of the roster cache. No sockets or real player state.
func TestReviewRosterTiming(t *testing.T) {
	for _, n := range []int{3, 4, 6} {
		for _, gap := range []time.Duration{100 * time.Millisecond, 999 * time.Millisecond, time.Second} {
			lab := newDirectController(false)
			now := time.Unix(100, 0)
			sessions := map[uint32]*relaySession{}
			for i := 1; i <= n; i++ {
				sessions[uint32(i)] = &relaySession{directSource: directWSSLoopback, peerOnly: true, directWSS: true}
			}
			for i, count := range []int{2, 3, 2} {
				id := directparty.Team{Scope: 10, Epoch: uint64(i + 1)}
				rows := map[uint32]Member{}
				for j := 1; j <= count; j++ {
					k := uint32(j)
					rows[k] = Member{ID: k, Scope: id.Scope, Epoch: id.Epoch, Active: true}
				}
				_, err := lab.team(id, rows, sessions, now.Add(time.Duration(i)*gap))
				t.Logf("sessions=%d step=%d size=%d gap=%v records=%d result=%v", n, i+1, count, gap, len(lab.teams), err)
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestReviewUnaffectedTeam(t *testing.T) {
	lab := newDirectController(false)
	now := time.Unix(100, 0)
	sessions := map[uint32]*relaySession{}
	rows := map[uint32]Member{}
	a := directparty.Team{Scope: 1, Epoch: 1}
	b := directparty.Team{Scope: 2, Epoch: 1}
	for k := uint32(1); k <= 4; k++ {
		sessions[k] = &relaySession{directSource: directWSSLoopback, peerOnly: true, directWSS: true}
		scope := uint64(1)
		if k > 2 {
			scope = 2
		}
		rows[k] = Member{ID: k, Scope: scope, Epoch: 1, Active: true}
	}
	_, err := lab.team(a, rows, sessions, now)
	if err != nil {
		t.Fatal(err)
	}
	keep, err := lab.team(b, rows, sessions, now)
	if err != nil {
		t.Fatal(err)
	}
	next := a
	next.Epoch++
	for _, k := range []uint32{1, 2} {
		r := rows[k]
		r.Epoch = next.Epoch
		rows[k] = r
	}
	_, err = lab.team(next, rows, sessions, now.Add(50*time.Millisecond))
	if err != nil || lab.teams[b] != keep || lab.teams[a] != nil || len(lab.teams) != 2 {
		t.Fatalf("two-team check failed: %v", err)
	}
	delete(rows, 2)
	if _, err = lab.team(next, rows, sessions, now.Add(60*time.Millisecond)); err == nil {
		t.Fatal("changed roster accepted on same epoch")
	}
}
