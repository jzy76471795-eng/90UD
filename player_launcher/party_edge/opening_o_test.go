package main

import (
	partywss "90us.local/direct-party-wss"
	"context"
	"testing"
	"time"
)

func TestOOpeningGrades(t *testing.T) {
	for _, tc := range []struct {
		rtt     time.Duration
		samples int
		udp     bool
	}{{time.Millisecond, 4, true}, {100 * time.Millisecond, 4, false}, {100 * time.Millisecond, 2, true}} {
		r := &openingRace{grade: make(chan partywss.Heartbeat, 1)}
		r.grade <- partywss.Heartbeat{Last: time.Now(), Samples: tc.samples, RTT: 10 * time.Millisecond}
		q := &trialSamples{used: 4, answers: 4, rtt: [4]time.Duration{tc.rtt, tc.rtt, tc.rtt, tc.rtt}}
		if r.useUDP(context.Background(), q) != tc.udp || r.measured != (tc.samples == 4) {
			t.Fatal("grade")
		}
	}
}
