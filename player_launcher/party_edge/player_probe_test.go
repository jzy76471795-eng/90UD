package main

import (
	"context"
	"testing"
	"time"
)

func TestPlayerProbeBudget(t *testing.T) {
	v := remoteView{Version: 1}
	v.Transport.Scope = 2
	v.Transport.Epoch = 3
	var c playerProbeClock
	var last time.Time
	var echo warmEcho
	n := 0
	start := time.Unix(12345, 0)
	for d := time.Duration(0); d < 120*time.Second; d += edgePollTick {
		now := start.Add(d)
		adaptive, force := c.plan(v, last, now, echo, true)
		if !adaptive && !force {
			t.Fatal("lost budget while stable")
		}
		if force {
			if n > 0 && now.Sub(last) > udpBudgetLargeAge-time.Second {
				t.Fatal("too late")
			}
			n++
			last = now
			echo = warmEcho{now, now.Add(40 * time.Millisecond)}
		}
	}
	if n != 26 {
		t.Fatalf("proof count %d", n)
	}
	now := last.Add(4750 * time.Millisecond)
	if _, due := c.plan(v, last, now, echo, true); !due {
		t.Fatal("expected proof")
	}
	if _, due := c.plan(v, now, now.Add(edgePollTick), echo, true); !due {
		t.Fatal("missed retry")
	}
	if _, due := c.plan(v, now.Add(edgePollTick), now.Add(edgePollTick+time.Second), echo, true); !due {
		t.Fatal("missed recovery")
	}
	v.Transport.Epoch++
	if adaptive, due := c.plan(v, last, now, echo, true); adaptive || !due {
		t.Fatal("reused stale proof")
	}
	if adaptive, _ := c.plan(v, last, now, echo, false); adaptive {
		t.Fatal("unstable route used budget")
	}
}
func TestPlayerPhaseBinding(t *testing.T) {
	j := upgradeJob{phase: 15, revision: 20}
	ctx := j.trialContext(context.Background())
	j.phase++
	if ctx.Value(roomPhaseKey{}) != uint64(15) || ctx.Value(udpTrialKey{}) != j.revision {
		t.Fatal("phase not frozen")
	}
	j.phase = 0
	if j.trialContext(context.Background()).Value(roomPhaseKey{}) != nil {
		t.Fatal("town changed")
	}
}
