//go:build windows

package main

import (
	"bytes"
	"net"
	"os"
	"testing"
	"time"
)

func TestFixedLegacyWSSProbeWindows(t *testing.T) {
	for _, tc := range []struct {
		label, env string
		pause      bool
	}{{"current", "NINETYUS_PREVIOUS_PUSH_EXE", false}, {"new", "NINETYUS_DIRECT_PILOT_EXE", true}} {
		t.Run(tc.label, func(t *testing.T) {
			exe := os.Getenv(tc.env)
			if exe == "" {
				t.Skip("requires x86 worker")
			}
			f := newPilotProofServer(t)
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			if err = f.s.attachUDP(conn, conn.LocalAddr().String()); err != nil {
				t.Fatal(err)
			}
			close(f.allowSecond)
			one, two := f.grant(1), f.grant(2)
			f.bind(one, 1, 101, 11, 1)
			f.bind(two, 2, 102, 12, 1)
			for _, g := range []sessionGrant{one, two} {
				if f.s.registry.lookup(g.Member).transport(81, 7, time.Now()).Mode != "wss" {
					t.Fatal("fixture")
				}
			}
			a := spawnNormalPilotWorker(t, f, exe, one, 101, 12, true)
			b := spawnNormalPilotWorker(t, f, exe, two, 102, 11, false)
			members := []Member{{ID: one.Member, Scope: 81, Epoch: 7, Active: true}, {ID: two.Member, Scope: 81, Epoch: 7, Active: true}}
			renew := func(pending []Member) {
				if code, _ := f.routesWithBudget(members, pending, true); code != 200 {
					t.Fatal(code)
				}
			}
			renew(nil)
			spin := func(d time.Duration) {
				for end := time.Now().Add(d); time.Now().Before(end); {
					a.exchange(t)
					b.exchange(t)
					time.Sleep(25 * time.Millisecond)
				}
			}
			spin(1500 * time.Millisecond)
			if !f.s.registry.lookup(one.Member).directWire || f.s.registry.lookup(two.Member).directWire {
				t.Fatal("wrong profile")
			}
			renew(nil)
			stats := &f.s.registry.authority.traffic.total
			before := stats.udpProbe.snapshot()
			transferPilotBytes(t, a, b, bytes.Repeat([]byte{17}, 8))
			spin(1400 * time.Millisecond)
			transferPilotBytes(t, b, a, bytes.Repeat([]byte{23}, 8192))
			after := stats.udpProbe.snapshot()
			t.Logf("fixed mixed WSS standby bytes in/out = %d/%d", after.In-before.In, after.Out-before.Out)
			if (after == before) != tc.pause || f.s.nativeForwarded.Load() != 2 {
				t.Fatal("unexpected probes or delivery")
			}
			if tc.pause {
				renew([]Member{{ID: one.Member, Scope: 82, Epoch: 8}, {ID: two.Member, Scope: 82, Epoch: 8}})
				spin(1300 * time.Millisecond)
				if stats.largeUDP.snapshot().In == 0 || stats.udpProbe.snapshot().In == after.In {
					t.Fatal("pending probe did not resume")
				}
				transferPilotBytes(t, a, b, bytes.Repeat([]byte{37}, 8))
			}
		})
	}
}
