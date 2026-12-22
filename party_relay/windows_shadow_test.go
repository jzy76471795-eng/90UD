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

func TestWindowsEdgeShadowsBothPeerCarriersWhileManagedRelayKeepsGameData(t *testing.T) {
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
		{"wss-relay-to-player-udp", directRecoveryProfile, false},
		{"wss-relay-to-player-wss", directRecoveryWSSProfile, false},
		{"udp-relay-to-player-udp", directRecoveryProfile, true},
		{"udp-relay-to-player-wss", directRecoveryWSSProfile, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			profile := scenario.profile
			fixture := newPilotProofServer(t)
			fixture.s.directRecoveryShadow.Store(true)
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
			args := []string{"-direct-rediscovery-shadow", profile}
			if profile == directRecoveryWSSProfile {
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
			waitUDP(t, 5, func() bool {
				pump()
				return fixture.shadowReady.Load() && fixture.mode(one, two) == expectedMode
			})
			fixture.mu.Lock()
			both := fixture.shadowByMember[one.Member] && fixture.shadowByMember[two.Member] &&
				fixture.shadowReadyByMember[one.Member] && fixture.shadowReadyByMember[two.Member]
			fixture.mu.Unlock()
			if !both || fixture.shadowH2.Load() < 4 || fixture.shadowWrongProtocol.Load() != 0 ||
				fixture.shadowAccepted.Load() < 2 || fixture.mode(one, two) != expectedMode {
				t.Fatal("two actual sidecars did not reach the shadow receive-ready gate over signed H2")
			}
			count := fixture.s.nativeForwarded.Load
			if scenario.detached {
				count = fixture.s.udp.nativeSent.Load
			}
			fwd := count()
			for _, n := range []int{8, 8192} {
				pump()
				transferPilotBytes(t, a, b, bytes.Repeat([]byte{0x55}, n))
				transferPilotBytes(t, b, a, bytes.Repeat([]byte{0x77}, n))
			}
			if count() < fwd+4 || fixture.mode(one, two) != expectedMode {
				t.Fatal("game data stopped using the selected managed relay after shadow proof")
			}
		})
	}
}
