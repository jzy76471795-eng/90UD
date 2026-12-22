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

func TestExactLANRealWindowsLauncherWorkers(t *testing.T) {
	exe := os.Getenv("NINETYUS_EXACT_LAN_EDGE_EXE")
	if exe == "" {
		t.Skip("requires explicit scratch Windows x86 launcher edge executable")
	}
	file, err := pe.Open(exe)
	if err != nil {
		t.Fatal("no Windows edge fixture")
	}
	isX86 := file.Machine == pe.IMAGE_FILE_MACHINE_I386
	file.Close()
	if !isX86 {
		t.Fatal("expected actual Windows x86 edge")
	}
	fixture := newExactLANProofServer(t)
	one, two := fixture.grant(1), fixture.grant(2)
	fixture.bind(one, 1, 101, 11, 1)
	fixture.bind(two, 2, 102, 12, 1)
	a := spawnNormalPilotWorker(t, fixture, exe, one, 101, 12, true)
	b := spawnNormalPilotWorker(t, fixture, exe, two, 102, 11, true)
	members := []Member{
		{ID: one.Member, Scope: 81, Epoch: 7, Active: true}, {ID: two.Member, Scope: 81, Epoch: 7, Active: true},
	}
	publish := func() {
		if code, _ := fixture.routes(members, nil); code != http.StatusOK {
			t.Fatal("test authority unavailable")
		}
	}
	publish()
	pump := func() { a.exchange(t); b.exchange(t) }
	waitUDP(t, 4, func() bool {
		pump()
		select {
		case <-fixture.secondInstalled:
			return true
		default:
			return false
		}
	})
	if fixture.mode(one, two) == directparty.Direct {
		t.Fatal("one installed peer activated LAN")
	}
	close(fixture.allowSecond)
	waitUDP(t, 2, func() bool {
		pump()
		return fixture.mode(one, two) == directparty.Direct && a.port != 0 && b.port != 0
	})
	time.Sleep(200 * time.Millisecond)
	pump()
	if fixture.directH2.Load() == 0 || fixture.directOther.Load() != 0 || fixture.wssOffers.Load() != 2 {
		t.Fatal("exact LAN capability or authenticated H2 signaling unavailable")
	}
	transferPilotBytes(t, a, b, bytes.Repeat([]byte{0x37}, 8))
	transferPilotBytes(t, b, a, bytes.Repeat([]byte{0x5c}, 8192))
	until := time.Now().Add(3650 * time.Millisecond)
	heartbeat := time.Now().Add(time.Second)
	for time.Now().Before(until) {
		time.Sleep(80 * time.Millisecond)
		if !time.Now().Before(heartbeat) {
			publish()
			heartbeat = time.Now().Add(time.Second)
		}
		pump()
	}
	if fixture.mode(one, two) != directparty.Direct {
		t.Fatal("direct LAN did not renew after the first lease")
	}
	transferPilotBytes(t, a, b, bytes.Repeat([]byte{0x63}, 8192))
	transferPilotBytes(t, b, a, bytes.Repeat([]byte{0x46}, 8))
	if fixture.s.nativeForwarded.Load() != 0 {
		t.Fatal("game traffic was relayed after LAN activation")
	}
	t.Log("two Windows x86 edge processes on one private NIC, two-sided real ICE/HMAC and renewal beyond 3 seconds; both game UDP boundaries exercised")
}

func TestExactLANRealWindowsPortBusyFallsBack(t *testing.T) {
	exe := os.Getenv("NINETYUS_EXACT_LAN_EDGE_EXE")
	if exe == "" {
		t.Skip("requires explicit scratch Windows x86 launcher edge executable")
	}
	fixture := newExactLANProofServer(t)
	busy, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(fixture.s.directParty.lanEndpoints[1]))
	if err != nil {
		t.Fatal("could not reserve test port")
	}
	defer busy.Close()
	one, two := fixture.grant(1), fixture.grant(2)
	fixture.bind(one, 1, 101, 11, 1)
	fixture.bind(two, 2, 102, 12, 1)
	a := spawnNormalPilotWorker(t, fixture, exe, one, 101, 12, true)
	b := spawnNormalPilotWorker(t, fixture, exe, two, 102, 11, true)
	members := []Member{
		{ID: one.Member, Scope: 81, Epoch: 7, Active: true}, {ID: two.Member, Scope: 81, Epoch: 7, Active: true},
	}
	if code, _ := fixture.routes(members, nil); code != http.StatusOK {
		t.Fatal("test authority unavailable")
	}
	waitUDP(t, 4, func() bool {
		a.exchange(t)
		b.exchange(t)
		return fixture.mode(one, two) == directparty.Relay && a.port != 0 && b.port != 0
	})
	time.Sleep(420 * time.Millisecond)
	a.exchange(t)
	b.exchange(t)
	if fixture.installs.Load() != 0 || fixture.directH2.Load() == 0 {
		t.Fatal("no real fallback")
	}
	transferPilotBytes(t, a, b, bytes.Repeat([]byte{0x37}, 8))
	transferPilotBytes(t, b, a, bytes.Repeat([]byte{0x5c}, 8192))
	if fixture.s.nativeForwarded.Load() != 2 {
		t.Fatal("expected only two frames to reach the relay")
	}
}

func TestExactLANRealWindowsOneLegacyPeer(t *testing.T) {
	exe := os.Getenv("NINETYUS_EXACT_LAN_EDGE_EXE")
	if exe == "" {
		t.Skip("requires explicit scratch Windows x86 launcher edge executable")
	}
	fixture := newExactLANProofServer(t)
	one, two := fixture.grant(1), fixture.grant(2)
	fixture.bind(one, 1, 101, 11, 1)
	fixture.bind(two, 2, 102, 12, 1)
	a := spawnNormalPilotWorker(t, fixture, exe, one, 101, 12, true)
	b := spawnNormalPilotWorker(t, fixture, exe, two, 102, 11, false)
	members := []Member{
		{ID: one.Member, Scope: 81, Epoch: 7, Active: true}, {ID: two.Member, Scope: 81, Epoch: 7, Active: true},
	}
	if code, _ := fixture.routes(members, nil); code != http.StatusOK {
		t.Fatal("test authority unavailable")
	}
	waitUDP(t, 4, func() bool {
		a.exchange(t)
		b.exchange(t)
		fixture.s.registry.mu.RLock()
		defer fixture.s.registry.mu.RUnlock()
		reg := fixture.s.registry
		now := time.Now()
		return fixture.directH2.Load() > 0 && a.port != 0 && b.port != 0 &&
			directNativePresented(reg.byID[one.Member], reg.view, now) && directNativePresented(reg.byID[two.Member], reg.view, now)
	})
	if fixture.mode(one, two) != directparty.LegacyRelay || fixture.installs.Load() != 0 ||
		fixture.wssOffers.Load() != 1 {
		t.Fatal("mixed versions activated a LAN pair")
	}
	transferPilotBytes(t, a, b, bytes.Repeat([]byte{0x37}, 8))
	transferPilotBytes(t, b, a, bytes.Repeat([]byte{0x5c}, 8192))
	if fixture.s.nativeForwarded.Load() != 2 {
		t.Fatal("mixed relay did not pass both frames exactly once")
	}
}
