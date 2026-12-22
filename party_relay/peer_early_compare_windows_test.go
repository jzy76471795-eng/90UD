//go:build windows

package main

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"testing"
	"time"
)

func TestPeerOnlyWindowsWarmControl(t *testing.T) {
	for _, d := range []int{180, 650} {
		t.Run(fmt.Sprint(d), func(t *testing.T) { runWarmControl(t, time.Duration(d)*time.Millisecond) })
	}
}
func runWarmControl(t *testing.T, delay time.Duration) {
	exe := os.Getenv("NINETYUS_PEER_ONLY_EXE")
	if exe == "" {
		t.Skip("requires local x86 candidate")
	}
	for _, n := range []int{4} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			f := newPilotProofServer(t)
			close(f.allowSecond)
			f.s.directParty.pilotAccounts = nil
			f.s.enablePeerOnly(true, true, true, true)
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal("no local UDP listener")
			}
			if err = f.s.attachUDP(conn, conn.LocalAddr().String()); err != nil {
				conn.Close()
				t.Fatal("discovery setup failed")
			}
			var ids []uint32
			var workers []*normalPilotWorker
			var members []Member
			for i := 0; i < n; i++ {
				id := uint32(i + 1)
				grant := f.grant(id)
				f.bind(grant, id, id+100, id+10, 1)
				ids = append(ids, grant.Member)
				workers = append(workers, spawnPilotWorkerWithLANWSS(t, f, exe, grant, id+100, 11+id%uint32(n), false, false, "-direct-auto", "-peer-only"))
				members = append(members, Member{ID: grant.Member, Scope: 81, Epoch: 7, Active: true})
			}
			if n == 2 {
				members = driveStockController(t, f.serviceHarness, ids, func() {
					for _, worker := range workers {
						worker.exchange(t)
					}
				})
			}
			renew := func() {
				if code, _ := f.routesWithBudget(members, nil, true); code != 200 {
					t.Fatalf("authority rejected %d", code)
				}
			}
			renew()
			nextHeartbeat := time.Now().Add(800 * time.Millisecond)
			pairs := n * (n - 1) / 2
			waitUDP(t, 7, func() bool {
				if time.Now().After(nextHeartbeat) {
					renew()
					nextHeartbeat = time.Now().Add(800 * time.Millisecond)
				}
				for _, w := range workers {
					w.exchange(t)
				}
				rows := f.s.trafficPage(0)["teams"].([]teamSample)
				return len(rows) == 1 && rows[0].Pairs["peer_udp"] == pairs && rows[0].Eligible == n
			})
			// Comparator only. The original 180ms case is unchanged.
			until := time.Now().Add(delay)
			for time.Now().Before(until) {
				if time.Now().After(nextHeartbeat) {
					renew()
					nextHeartbeat = time.Now().Add(800 * time.Millisecond)
				}
				for _, w := range workers {
					w.exchange(t)
				}
				time.Sleep(10 * time.Millisecond)
			}
			for _, w := range workers {
				w.exchange(t)
			}
			for i, source := range workers {
				for j, target := range workers {
					if i == j {
						continue
					}
					source.port = source.ports[ids[j]]
					if source.port == 0 {
						t.Fatal("missing direct port")
					}
					for _, size := range []int{8, 8192} {
						transferPilotBytes(t, source, target, bytes.Repeat([]byte{byte(i*10 + j)}, size))
					}
				}
			}
			total := &f.s.registry.authority.traffic.total
			if f.s.nativeForwarded.Load() != 0 || total.udpGame.snapshot() != (byteSnapshot{}) || total.wssGame.snapshot() != (byteSnapshot{}) {
				t.Fatal("game via relay")
			}
			for _, count := range f.s.peerOnlyStatus() {
				if count != 0 {
					t.Fatal("edge attempted managed native data")
				}
			}
			t.Logf("%d players, %d UDP pairs, %d directed payloads, relay game 0", n, pairs, pairs*4)
		})
	}
}
