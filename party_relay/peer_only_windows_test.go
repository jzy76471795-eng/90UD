//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"
)

// Exercise real enrollment, probe selection, route installation and native UDP ingress.
// A pair additionally uses 1.5.38's Python controller to publish the signed snapshots.
func TestPeerOnlyWindows(t *testing.T) {
	exe := os.Getenv("NINETYUS_PEER_ONLY_EXE")
	if exe == "" {
		t.Skip("requires local x86 candidate")
	}
	for _, n := range []int{2, 3, 4} {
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
			time.Sleep(180 * time.Millisecond)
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

func TestPeerOnlyWindowsSwitch(t *testing.T) {
	exe := os.Getenv("NINETYUS_PEER_ONLY_EXE")
	if exe == "" {
		t.Skip("requires local x86 candidate")
	}
	f := newPilotProofServer(t)
	close(f.allowSecond)
	f.s.directParty.pilotAccounts = nil
	f.s.enablePeerOnly(true, true, true, true)
	var workers []*normalPilotWorker
	var members []Member
	for id := uint32(1); id <= 2; id++ {
		grant := f.grant(id)
		f.bind(grant, id, id+100, id+10, 1)
		workers = append(workers, spawnPilotWorkerWithLANWSS(t, f, exe, grant, id+100, 13-id, false, false, "-direct-auto", "-peer-only"))
		members = append(members, Member{ID: grant.Member, Scope: 81, Epoch: 7, Active: true})
	}
	next := time.Time{}
	tick := func() {
		if time.Now().After(next) {
			if code, _ := f.routes(members, nil); code != 200 {
				t.Fatalf("publish status %d", code)
			}
			next = time.Now().Add(time.Second)
		}
		for _, w := range workers {
			w.exchange(t)
		}
	}
	waitMode := func(mode string) {
		waitUDP(t, 6, func() bool {
			tick()
			teams := f.s.trafficPage(0)["teams"].([]teamSample)
			return len(teams) == 1 && teams[0].Pairs[mode] == 1
		})
		time.Sleep(200 * time.Millisecond)
		tick()
		t.Log("pair", mode)
	}
	// Inject the same transition as an authorized endpoint's fallback report on a fixture.
	// Leave both x86 clients unmodified. They must detect the change through signaled state.
	retire := func() directSignalReply {
		reg := f.s.registry
		reg.mu.RLock()
		session := reg.byID[members[0].ID]
		q := directSignalRequest{Action: "probe", Peer: members[1].ID, Scope: 81, Epoch: 7, Context: session.report.Native.Context, View: reg.view}
		reg.mu.RUnlock()
		current, err := f.s.exchangeDirectSignal(session, q, time.Now())
		if err != nil {
			t.Fatal("fixture current route unavailable")
		}
		q.Action = "fallback"
		q.Revision = current.Revision
		result, err := f.s.exchangeDirectSignal(session, q, time.Now())
		if err != nil {
			t.Fatal("fixture transition rejected")
		}
		return result
	}
	waitMode("peer_udp")
	transferPilotBytes(t, workers[0], workers[1], bytes.Repeat([]byte{8}, 8))
	if retire().Mode != "probing_wss" {
		t.Fatal("missing player WSS trial")
	}
	waitMode("peer_wss")
	transferPilotBytes(t, workers[0], workers[1], bytes.Repeat([]byte{2}, 8192))
	transferPilotBytes(t, workers[1], workers[0], bytes.Repeat([]byte{3}, 8))
	checkOnlyTerminal(t, retire(), "unavailable")
	waitMode("unavailable")
	for i := 0; i < 35; i++ {
		tick()
		time.Sleep(30 * time.Millisecond)
	}
	for i, w := range workers {
		if w.port == 0 {
			continue
		}
		_, err := w.native.WriteToUDP([]byte("disabled"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(w.port)})
		if err != nil {
			t.Fatal("fixture send failed")
		}
		target := workers[1-i].native
		_ = target.SetReadDeadline(time.Now().Add(180 * time.Millisecond))
		n, _, err := target.ReadFromUDP(make([]byte, 128))
		if n != 0 || err == nil {
			t.Fatal("data after path ended")
		}
	}
	if f.s.nativeForwarded.Load() != 0 {
		t.Fatal("relay after peer loss")
	}
	for _, count := range f.s.peerOnlyStatus() {
		if count != 0 {
			t.Fatal("unexpected relay attempt")
		}
	}
}

func TestPeerOnlyStockPublish(t *testing.T) {
	if os.Getenv("NINETYUS_PEER_ONLY_PYTHON") == "" {
		t.Skip("needs local 1538 fixture")
	}
	f := newOnlyFixture(t, true, "v1", "v1")
	if code, _ := f.routes(nil, nil); code != 200 {
		t.Fatal("initial authority")
	}
	ids := []uint32{f.actors[0].grant.Member, f.actors[1].grant.Member}
	driveStockController(t, f.serviceHarness, ids, func() {
		f.s.registry.mu.RLock()
		view := f.s.registry.view
		f.s.registry.mu.RUnlock()
		for i, a := range f.actors {
			report := nativeReport{Actor: a.actor, Socket: 19, Port: 32000, Context: a.ctx, Installed: view,
				Verified: map[int]int64{64: 1, 512: 1, 8192: 1}, Peers: []nativePeer{{Key: 12 - uint32(i), Confirmed: true}}}
			directExpectResponse(t, f.h2, directSignedRequest(t, f.http.URL, "/v1/edge/report", a.grant, report), 2, http.StatusOK)
		}
	})
}

func driveStockController(t *testing.T, f *serviceHarness, ids []uint32, tick func()) []Member {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Getenv("NINETYUS_PEER_ONLY_PYTHON"), "-B", "-X", "utf8", "verify_game1538.py", "--pipe")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal("missing game input")
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal("missing game output")
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal("game harness failed to start")
	}
	defer func() { _ = input.Close(); cancel(); _ = cmd.Wait() }()
	in, out := json.NewEncoder(input), json.NewDecoder(output)
	report := func() {
		tick()
		if in.Encode(f.s.statusFor(ids)) != nil {
			t.Fatal("game status delivery failed")
		}
	}
	report()
	var roster []Member
	state := ""
	for {
		var q struct {
			Action, State    string
			Members, Pending []Member
			Warm             []uint32
			Budget           bool
			Version          uint64
		}
		if err := out.Decode(&q); err != nil {
			t.Fatalf("game harness exited in %q", state)
		}
		switch q.Action {
		case "next":
			if state != q.State {
				state = q.State
				t.Logf("game phase %q", state)
			}
			time.Sleep(30 * time.Millisecond)
			report()
		case "publish":
			f.seq++
			if f.seq != q.Version {
				t.Fatal("authority sequence")
			}
			snap := Snapshot{Boot: f.s.registry.boot, Version: f.seq, Issued: time.Now().UnixMilli(), Lease: 5000, Members: q.Members, Pending: q.Pending}
			snap.sign(f.key)
			route := idleProbeRoute
			if q.Budget {
				route = udpBudgetRoute
			}
			code, body := f.control("PUT", route, map[string]any{"snapshot": snap, "warm_probe_members": q.Warm})
			if code != 200 {
				t.Fatalf("stock publish rejected %d", code)
			}
			if in.Encode(json.RawMessage(body)) != nil {
				t.Fatal("game acknowledgement failed")
			}
			roster = q.Members
		case "done":
			if len(roster) != 2 || q.State != "CONNECTED" {
				t.Fatal("incomplete game evidence")
			}
			t.Log("stock-1538 published, WSS proven, two-way game evidence verified")
			return roster
		default:
			t.Fatal("game controller did not authorize")
		}
	}
}
