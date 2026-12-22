package main

import (
	"testing"
	"time"
)

func TestSteadyProofSafetyO(t *testing.T) {
	old := *steadyProofOpt
	*steadyProofOpt = true
	defer func() { *steadyProofOpt = old }()
	for _, mode := range []string{"steady", "slow", "gap", "loss", "epoch", "unstable", "queue"} {
		t.Run(mode, func(t *testing.T) {
			v := remoteView{Version: 1}
			v.Transport.Scope = 2
			v.Transport.Epoch = 3
			var c playerProbeClock
			var last time.Time
			var echo warmEcho
			start := time.Unix(4555, 0)
			n := 0
			for i := 0; i <= 41; i++ {
				if mode == "gap" && i == 31 {
					continue
				}
				now := start.Add(time.Duration(i) * edgePollTick)
				if i == 32 && mode == "epoch" {
					v.Transport.Epoch++
				}
				adapt, due := c.plan(v, last, now, echo, !(mode == "unstable" && i == 32))
				if i == 32 && mode == "epoch" {
					if adapt || !due || c.fastCount != 0 {
						t.Fatal("stale epoch")
					}
					return
				}
				if i == 32 && mode == "unstable" {
					if adapt || c.fastCount != 0 {
						t.Fatal("route degraded")
					}
					return
				}
				if due {
					n++
					if n == 2 && i != 19 {
						t.Fatal("postponed first proof", i)
					}
					if n == 3 {
						want := 39
						if mode == "gap" || mode == "slow" || mode == "queue" {
							want = 38
						}
						if i != want || now.Sub(last) > udpBudgetLargeAge-time.Second {
							t.Fatal("unexpected deadline", i)
						}
					}
					if n == 4 && (mode != "loss" || i != 40) {
						t.Fatal("bad retry", i)
					}
					last = now
					if mode == "loss" && n == 3 {
						continue
					}
					sent := now
					if mode == "queue" && n == 2 {
						sent = sent.Add(60 * time.Millisecond)
					}
					echo = warmEcho{sent, sent.Add(20 * time.Millisecond)}
					if mode == "slow" && n == 2 {
						echo.received = sent.Add(80 * time.Millisecond)
					}
				}
			}
			if n < 3 || mode == "loss" && n != 4 {
				t.Fatal("proof missing", n)
			}
		})
	}
}
