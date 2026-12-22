//go:build windows

package main

import (
	"bytes"
	"debug/pe"
	"net"
	"net/http"
	"os"
	"partyrelay/directparty"
	"testing"
	"time"
)

func TestCutWindowsFourCarriers(t *testing.T) {
	exe := os.Getenv("NINETYUS_DIRECT_SHADOW_EXE")
	if exe == "" {
		t.Skip("requires explicit compiled Windows shadow executable")
	}
	image, err := pe.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	x86 := image.Machine == pe.IMAGE_FILE_MACHINE_I386
	image.Close()
	if !x86 {
		t.Fatal("expected x86 sidecar")
	}
	for _, scenario := range []struct {
		name, profile string
		detached      bool
	}{
		{"wss-relay-to-player-udp", cutUDPProfile, false},
		{"wss-relay-to-player-wss", cutWSSProfile, false},
		{"udp-relay-to-player-udp", cutUDPProfile, true},
		{"udp-relay-to-player-wss", cutWSSProfile, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			profile := scenario.profile
			fixture := newPilotProofServer(t)
			fixture.s.directRecoveryShadow.Store(true)
			fixture.s.directCutEnabled = true
			fixture.loseCommitReply.Store(scenario.detached)
			if scenario.detached {
				udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				if err := fixture.s.attachUDP(udp, udp.LocalAddr().String()); err != nil {
					_ = udp.Close()
					t.Fatal(err)
				}
			}
			close(fixture.allowSecond)
			one, two := fixture.grant(1), fixture.grant(2)
			fixture.bind(one, 1, 101, 11, 1)
			fixture.bind(two, 2, 102, 12, 1)
			offered := profile
			if profile == cutUDPProfile {
				offered = cutAutoProfile
			}
			args := []string{"-direct-rediscovery-shadow", offered}
			if offered == cutWSSProfile || offered == cutAutoProfile {
				args = append(args, "-direct-wss-loopback-lab")
			}
			a := spawnPilotWorkerWithLANWSS(t, fixture, exe, one, 101, 12, true, false, args...)
			b := spawnPilotWorkerWithLANWSS(t, fixture, exe, two, 102, 11, true, false, args...)
			rows := []Member{{ID: one.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, Active: true},
				{ID: two.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, Active: true}}
			expire := time.Time{}
			pump := func() {
				t.Helper()
				if time.Now().After(expire) {
					if status, _ := fixture.routes(rows, nil); status != http.StatusOK {
						t.Fatal("signed test roster unavailable")
					}
					expire = time.Now().Add(time.Second)
				}
				a.exchange(t)
				b.exchange(t)
			}
			waitUDP(t, 4, func() bool {
				pump()
				return a.port != 0 && b.port != 0 && fixture.mode(one, two) == directparty.Direct
			})
			if scenario.detached {
				waitUDP(t, 3, func() bool {
					pump()
					for _, id := range []uint32{one.Member, two.Member} {
						session := fixture.s.registry.lookup(id)
						if session == nil || session.udp == nil ||
							session.udp.managedDestination(time.Now(), managedUDPSelection{}, 0) == nil {
							return false
						}
					}
					return true
				})
			}
			// Exercise the existing signed fallback transition. From here on,
			// both actual workers run all shadow calls on their own.
			fallback := func(revision uint64) directSignalReply {
				t.Helper()
				fixture.s.registry.mu.RLock()
				view := fixture.s.registry.view
				fixture.s.registry.mu.RUnlock()
				r := directSignedRequest(t, fixture.http.URL, directSignalPath, one, directSignalRequest{
					Peer: two.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, View: view, Context: a.context,
					Revision: revision, Action: "fallback"})
				return directExpectResponse(t, fixture.client, r, 1, http.StatusOK)
			}
			controller := fixture.s.directParty
			controller.mu.Lock()
			team := controller.teams[directparty.Team{Scope: wssFixtureScope, Epoch: wssFixtureEpoch}]
			decision, _ := team.coordinator.Current(directparty.Pair{Low: one.Member, High: two.Member}, time.Now())
			controller.mu.Unlock()
			relay := fallback(decision.Revision)
			if relay.Mode == "probing_wss" {
				relay = fallback(relay.Revision)
			}
			if relay.Mode != "relay" || relay.PairWire != managedRelayWireProfile {
				t.Fatal("managed WSS was not selected by the ordinary fallback")
			}
			expectedMode := directparty.Relay
			if scenario.detached {
				session := fixture.s.registry.lookup(one.Member)
				if session == nil || session.disconnect() != nil {
					t.Fatal("failed to close the actual relay WSS socket")
				}
				expectedMode = directparty.RelayUDP
			}
			waitUDP(t, 4, func() bool { pump(); return fixture.mode(one, two) == expectedMode })
			count := fixture.s.nativeForwarded.Load
			if scenario.detached {
				count = fixture.s.udp.nativeSent.Load
			}
			target := directparty.Direct
			if profile == cutWSSProfile {
				target = directparty.DirectWSS
			}
			for i := 0; i < 7; i++ {
				time.Sleep(65 * time.Millisecond)
				pump()
			}
			initial := count()
			for i := 0; i < 128; i++ {
				pump()
				data := bytes.Repeat([]byte{byte(i)}, []int{8, 31, 386, 8192}[i%4])
				transferPilotBytes(t, a, b, data)
				data[0] ^= 0x80
				transferPilotBytes(t, b, a, data)
				time.Sleep(24 * time.Millisecond)
			}
			switched := count()
			if fixture.s.directCutCount.Load() != 1 || fixture.mode(one, two) != target || switched == initial || switched-initial >= 256 {
				t.Fatalf("missing cut: trials=%d ready=%d commits=%d mode=%d forwarded=%d", fixture.s.directRetryStarted.Load(), fixture.s.directRetryReady.Load(), fixture.s.directCutCount.Load(), fixture.mode(one, two), switched-initial)
			}
			for i := 0; i < 36; i++ {
				pump()
				transferPilotBytes(t, a, b, bytes.Repeat([]byte{byte(i)}, 8192))
				transferPilotBytes(t, b, a, bytes.Repeat([]byte{byte(i + 1)}, 8))
				time.Sleep(65 * time.Millisecond)
			}
			if scenario.detached != fixture.missedCommitReply.Load() {
				t.Fatal("commit response fault did not fire")
			}
			if count() != switched || fixture.mode(one, two) != target {
				t.Fatal("direct lease did not survive renewals")
			}
			t.Logf("328 messages intact; %d managed before handoff; zero managed in final 72", switched-initial)
		})
	}
}
