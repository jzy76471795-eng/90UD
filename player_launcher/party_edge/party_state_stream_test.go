package main

import (
	"testing"
	"time"
)

func TestPartyStateStreamRosterAndExpiry(t *testing.T) {
	now := time.Now()
	for _, supported := range []bool{false, true} {
		e := &edgeClient{partyStateStream: supported, deadline: now.Add(time.Second)}
		e.remote.Active = true
		for _, n := range []int{1, 2, 3, 4, 1} {
			e.remote.Peers = make([]localRoute, n)
			if e.streamRosterFits(now) != (n <= 1 || (supported && n <= 3)) {
				t.Fatalf("party profile=%t peers=%d", supported, n)
			}
			if !e.streamRosterFits(e.deadline) {
				t.Fatal("stale view prevented a new subscription")
			}
		}
	}
}
