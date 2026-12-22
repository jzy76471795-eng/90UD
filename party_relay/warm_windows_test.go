//go:build windows

package main

import (
	"net"
	"os"
	"testing"
	"time"
)

func TestPrewarmWindowsEchoCadence(t *testing.T) {
	exe := os.Getenv("NINETYUS_DIRECT_PILOT_EXE")
	old := os.Getenv("NINETYUS_PREVIOUS_PUSH_EXE")
	if exe == "" || old == "" {
		t.Skip("need real workers")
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
	var clients []*normalPilotWorker
	var ids []uint32
	for i, path := range []string{old, exe} {
		id := uint32(i + 1)
		g := f.grant(id)
		f.bind(g, id, 100+id, 10+id, 1)
		ids = append(ids, g.Member)
		clients = append(clients, spawnNormalPilotWorker(t, f, path, g, 100+id, 13-id, true))
	}
	renew := func(pending []Member) {
		f.seq++
		snap := Snapshot{Boot: f.s.registry.boot, Version: f.seq, Issued: time.Now().UnixMilli(), Lease: 5000, Pending: pending}
		snap.sign(f.key)
		if code, _ := f.control("PUT", udpBudgetRoute, map[string]any{"snapshot": snap, "warm_probe_members": ids}); code != 200 {
			t.Fatal(code)
		}
	}
	renew(nil)
	last := make([]time.Time, 2)
	var count [2]int
	start := time.Now()
	next := start.Add(time.Second)
	for time.Since(start) < 8*time.Second {
		if time.Now().After(next) {
			renew(nil)
			next = next.Add(time.Second)
		}
		for i, w := range clients {
			w.exchange(t)
			s := f.s.registry.lookup(ids[i])
			s.udp.mu.Lock()
			stamp := s.udp.probes[udpLargeProbeSize]
			s.udp.mu.Unlock()
			if time.Since(start) >= 2*time.Second {
				if time.Since(stamp) >= udpLegacyProofAge {
					t.Fatalf("stale full-size echo for worker %d", i)
				}
				if stamp.After(last[i]) {
					count[i]++
				}
			}
			last[i] = stamp
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Logf("6s, prior/new UDP 8192 echoes = %v", count)
	if count[0] < 7 || count[1] < 5 || count[1] >= count[0] {
		t.Fatal("large probe cadence regression")
	}
	pending := []Member{{ID: ids[0], Scope: 99, Epoch: 8}, {ID: ids[1], Scope: 99, Epoch: 8}}
	renew(pending)
	if f.s.registry.authority.warmProbeAllowed(ids[1], time.Now()) {
		t.Fatal("pending inherited warm policy")
	}
	if f.s.registry.authority.traffic.total.udpGame.snapshot() != (byteSnapshot{}) {
		t.Fatal("probe misclassification")
	}
}
