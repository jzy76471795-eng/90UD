package main

import (
	"testing"
	"time"
)

func TestStandalonePartyStreamOnlyDuringFreshParty(t *testing.T) {
	now := time.Now()
	e := &edgeClient{standaloneStream: true, partyStateStream: true, deadline: now.Add(time.Second)}
	for _, active := range []bool{true, false} {
		e.remote.Active = active
		for n := 0; n <= 4; n++ {
			e.remote.Peers = make([]localRoute, n)
			if e.streamRosterFits(now) != (active && n >= 1 && n <= 3) || e.streamRosterFits(e.deadline) {
				t.Fatalf("unexpected stream with active=%t peers=%d", active, n)
			}
		}
	}
}
