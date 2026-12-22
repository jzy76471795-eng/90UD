//go:build windows

package main

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"partyrelay/directparty"
)

func TestExactLANWSSWindowsWorkers(t *testing.T) {
	exe := os.Getenv("NINETYUS_EXACT_LAN_EDGE_EXE")
	if exe == "" {
		t.Skip("requires a local Windows x86 edge candidate")
	}
	auto := os.Getenv("NINETYUS_TEST_AUTO_LAN") == "1"
	for _, tc := range []struct {
		name                                          string
		relayEnabled, peerEnabled, blockUDP, blockTCP bool
		want                                          directparty.Mode
	}{
		{"udp-first", true, true, false, false, directparty.Direct},
		{"udp-busy-wss-direct", true, true, true, false, directparty.DirectWSS},
		{"udp-and-tcp-busy", true, true, true, true, directparty.Relay},
		{"dialer-tcp-busy", true, true, true, true, directparty.Relay},
		{"only-initiator-udp-busy", true, true, true, false, directparty.DirectWSS},
		{"only-one-opt-in", true, false, true, false, directparty.Relay},
		{"server-default-off", false, true, true, false, directparty.Relay},
	} {
		if auto && (!tc.peerEnabled || !tc.relayEnabled) {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			fixture := newExactLANProofServer(t)
			c := fixture.s.directParty
			c.allowLANWSS = tc.relayEnabled
			c.autoPeer = auto
			// Reserve both transports on this host only. TCP and UDP use
			// identical signed tuples. No remote device or public STUN.
			for i := uint32(1); i <= 2; i++ {
				addr := c.lanEndpoints[i]
				holder, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(addr))
				if err != nil {
					t.Fatal("test TCP tuple unavailable")
				}
				if tc.blockTCP && (tc.name != "dialer-tcp-busy" || i == 2) {
					defer holder.Close()
				} else {
					_ = holder.Close()
				}
				if tc.blockUDP && (tc.name != "only-initiator-udp-busy" || i == 1) {
					busy, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(addr))
					if err != nil {
						t.Fatal("test UDP tuple unavailable")
					}
					defer busy.Close()
				}
			}
			one, two := fixture.grant(1), fixture.grant(2)
			fixture.bind(one, 1, 101, 11, 1)
			fixture.bind(two, 2, 102, 12, 1)
			a := spawnPilotWorkerWithLANWSS(t, fixture, exe, one, 101, 12, true, true)
			b := spawnPilotWorkerWithLANWSS(t, fixture, exe, two, 102, 11, true, tc.peerEnabled)
			if auto {
				reg := fixture.s.registry
				reg.mu.RLock()
				l, r := reg.byID[one.Member], reg.byID[two.Member]
				_, ok := c.autoLANPair(l, r)
				reg.mu.RUnlock()
				if !ok {
					t.Fatal("exact LAN was not authorized automatically")
				}
			}
			members := []Member{{ID: one.Member, Scope: 81, Epoch: 7, Active: true}, {ID: two.Member, Scope: 81, Epoch: 7, Active: true}}
			publish := func() {
				if code, _ := fixture.routes(members, nil); code != http.StatusOK {
					t.Fatal("test authority unavailable")
				}
			}
			publish()
			next := time.Now().Add(time.Second)
			pump := func() {
				if !time.Now().Before(next) {
					publish()
					next = time.Now().Add(time.Second)
				}
				a.exchange(t)
				b.exchange(t)
			}
			defer func() {
				if t.Failed() {
					t.Logf("pair mode=%v, h2=%d, conflicts=%d, installs=%d, relay frames=%d", fixture.mode(one, two), fixture.directH2.Load(), fixture.status[409].Load(), fixture.installs.Load(), fixture.s.nativeForwarded.Load())
				}
			}()
			if tc.want != directparty.Relay {
				waitUDP(t, 5, func() bool {
					pump()
					select {
					case <-fixture.secondInstalled:
						return true
					default:
						return false
					}
				})
				if fixture.mode(one, two) == tc.want {
					t.Fatal("activated before both installation reports")
				}
			}
			close(fixture.allowSecond)
			waitUDP(t, 5, func() bool {
				pump()
				return fixture.mode(one, two) == tc.want && a.port != 0 && b.port != 0
			})
			for i := 0; i < 6; i++ {
				time.Sleep(75 * time.Millisecond)
				pump()
			}
			if fixture.directH2.Load() == 0 || fixture.directOther.Load() != 0 || fixture.wssOffers.Load() != 2 {
				t.Fatal("expected only authenticated H2 signaling")
			}
			transferPilotBytes(t, a, b, bytes.Repeat([]byte{0x42}, 8))
			transferPilotBytes(t, b, a, bytes.Repeat([]byte{0x23}, 8192))
			if tc.want == directparty.Relay {
				if fixture.s.nativeForwarded.Load() != 2 || fixture.installs.Load() != 0 {
					t.Fatal("unexpected relay fallback counters")
				}
				return
			}
			if tc.want == directparty.DirectWSS {
				for until := time.Now().Add(3550 * time.Millisecond); time.Now().Before(until); {
					time.Sleep(75 * time.Millisecond)
					pump()
				}
				if fixture.mode(one, two) != directparty.DirectWSS {
					t.Fatal("WSS route expired at first consent renewal")
				}
				transferPilotBytes(t, a, b, bytes.Repeat([]byte{0x13}, 8192))
				transferPilotBytes(t, b, a, bytes.Repeat([]byte{0x52}, 8))
			}
			if fixture.s.nativeForwarded.Load() != 0 {
				t.Fatal("direct traffic was forwarded by the relay")
			}
		})
	}
}
