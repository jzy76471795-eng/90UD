//go:build windows

package main

import (
	"bytes"
	"net"
	"os"
	"partyrelay/directparty"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPublicMappedWorkers(t *testing.T) {
	exe := os.Getenv("NINETYUS_SIMULATED_NAT_WORKER")
	if exe == "" {
		t.Skip("requires a loopback-only test build")
	}
	t.Setenv("NINETYUS_TEST_LAUNCHER_FLAGS", "1")
	for _, blocked := range []bool{false, true} {
		label := "translated"
		if blocked {
			label = "blocked"
		}
		t.Run(label, func(t *testing.T) {
			f := newPilotProofServer(t)
			close(f.allowSecond)
			f.s.directParty.publicUDP = true
			bind := func() *net.UDPConn {
				c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { c.Close() })
				return c
			}
			relay, inside := bind(), bind()
			external := [2]*net.UDPConn{bind(), bind()}
			var mu sync.Mutex
			var clients [2]*net.UDPAddr
			var count atomic.Int32
			// Simulate the two NATs: ordinary UDP has no connectivity, discovery is
			// translated to two distinct outside ports. Peer-to-peer datagrams arrive
			// at the game's socket from the other NAT's observed port.
			go func() {
				var b [2048]byte
				for {
					n, src, err := inside.ReadFromUDP(b[:])
					if err != nil {
						return
					}
					if n != udpChallengeSize || string(b[:4]) != "RUC1" || b[4] != 3 {
						continue
					}
					mu.Lock()
					idx := 0
					if clients[0] != nil && !sameUDP(clients[0], src) {
						idx = 1
					}
					if clients[idx] == nil {
						clients[idx] = src
					}
					mu.Unlock()
					external[idx].WriteToUDP(b[:n], relay.LocalAddr().(*net.UDPAddr))
				}
			}()
			for i := range external {
				go func() {
					var b [2048]byte
					for {
						n, src, err := external[i].ReadFromUDP(b[:])
						if err != nil {
							return
						}
						mu.Lock()
						dest, other := clients[i], clients[1-i]
						mu.Unlock()
						if dest == nil {
							continue
						}
						if sameUDP(src, relay.LocalAddr().(*net.UDPAddr)) {
							inside.WriteToUDP(b[:n], dest)
						} else if other != nil && sameUDP(src, other) {
							count.Add(1)
							if !blocked {
								external[1-i].WriteToUDP(b[:n], dest)
							}
						}
					}
				}()
			}
			if err := f.s.attachUDP(relay, inside.LocalAddr().String()); err != nil {
				t.Fatal(err)
			}
			one, two := f.grant(1), f.grant(2)
			f.bind(one, 1, 101, 11, 1)
			f.bind(two, 2, 102, 12, 1)
			a := spawnNormalPilotWorker(t, f, exe, one, 101, 12, true)
			b := spawnNormalPilotWorker(t, f, exe, two, 102, 11, true)
			members := []Member{{ID: one.Member, Scope: 81, Epoch: 7, Active: true}, {ID: two.Member, Scope: 81, Epoch: 7, Active: true}}
			renew := func() {
				if code, _ := f.routes(members, nil); code != 200 {
					t.Fatal(code)
				}
			}
			renew()
			var report time.Time
			defer func() {
				if t.Failed() {
					t.Log("mode", f.mode(one, two), "peer frames", count.Load(), "status 409", f.status[409].Load(), "udp rejects", f.s.udp.rejected.Load())
				}
			}()
			pump := func() {
				if time.Since(report) > time.Second {
					renew()
					report = time.Now()
				}
				a.exchange(t)
				b.exchange(t)
			}
			want := directparty.Direct
			if blocked {
				want = directparty.Relay
			}
			waitUDP(t, 10, func() bool { pump(); return f.mode(one, two) == want && a.port > 0 && b.port > 0 })
			if count.Load() == 0 {
				t.Fatal("missing peer probes")
			}
			for end := time.Now().Add(550 * time.Millisecond); time.Now().Before(end); {
				pump()
				time.Sleep(40 * time.Millisecond)
			}
			transferPilotBytes(t, a, b, bytes.Repeat([]byte{10}, 8))
			transferPilotBytes(t, b, a, bytes.Repeat([]byte{20}, 8192))
			if blocked {
				if f.s.nativeForwarded.Load() != 2 {
					t.Fatal("fallback did not relay exactly twice")
				}
			} else {
				for end := time.Now().Add(6 * time.Second); time.Now().Before(end); {
					pump()
					time.Sleep(40 * time.Millisecond)
				}
				transferPilotBytes(t, b, a, bytes.Repeat([]byte{11}, 8))
				transferPilotBytes(t, a, b, bytes.Repeat([]byte{22}, 8192))
				if f.mode(one, two) != directparty.Direct || f.s.nativeForwarded.Load() != 0 {
					t.Fatal("direct route interrupted")
				}
			}
			t.Log("observed peer frames", count.Load(), "game forwarded", f.s.nativeForwarded.Load())
		})
	}
}
