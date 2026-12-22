package main

import (
	"testing"
	"time"
)

func TestPaceWindow1540(t *testing.T) {
	now := time.Now()
	for _, dt := range []int{-1, 0, 1, 25, 100, 199, 200, 209, 210, 211, 350} {
		for _, life := range []int{999, 1000, 1001, 1600} {
			for _, age := range []int{-1, 0, 399, 440, 450, 451, 900} {
				c := newPartyUDPConsent(partyUDPChallenge{})
				c.confirmed, c.peerReceipt, c.peerSeen = true, [16]byte{2}, now.Add(-time.Duration(age)*time.Millisecond)
				next := now.Add(time.Duration(dt) * time.Millisecond)
				until := next.Add(time.Duration(life+200) * time.Millisecond)
				want := time.Duration(0)
				if dt > 0 && dt <= 210 && life > 1000 && age >= 0 && age+dt+200 <= 850 {
					want = time.Duration(dt+50) * time.Millisecond
				}
				if got := c.pollHold(now, next, until); got != want {
					t.Fatalf("delta=%d life=%d age=%d got=%v want=%v", dt, life, age, got, want)
				}
			}
		}
	}
}
