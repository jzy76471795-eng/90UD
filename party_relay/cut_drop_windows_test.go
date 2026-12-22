//go:build windows

package main

import (
	"bytes"
	"encoding/binary"
	"net"
	"net/http"
	"os"
	"partyrelay/directparty"
	"testing"
	"time"
)

// An isolated test overlay on the lower member closes the real ICE socket
// after it has delivered a game frame. No scripted server fallback is used.
func TestCutWindowsRealDrop(t *testing.T) {
	drop := os.Getenv("NINETYUS_DIRECT_DROP_TEST_EXE")
	edge := os.Getenv("NINETYUS_DIRECT_SHADOW_EXE")
	if drop == "" || edge == "" {
		t.Skip("requires separate disconnect and normal test workers")
	}
	for _, label := range []string{"real-recovery", "old-peer", "one-unresolved"} {
		mixed := label == "old-peer"
		gap := label == "one-unresolved"
		t.Run(label, func(t *testing.T) {
			t.Setenv("NINETYUS_TEST_LAUNCHER_FLAGS", "")
			h := newPilotProofServer(t)
			h.s.directRecoveryShadow.Store(true)
			h.s.directCutEnabled = true
			h.s.orderedReliable = true
			close(h.allowSecond)
			a, b := h.grant(1), h.grant(2)
			h.bind(a, 1, 101, 11, 1)
			h.bind(b, 2, 102, 12, 1)
			args := []string{"-direct-rediscovery-shadow", cutUDPProfile}
			one := spawnPilotWorkerWithLANWSS(t, h, drop, a, 101, 12, true, false, args...)
			other := edge
			if mixed {
				args = nil
				if legacy := os.Getenv("NINETYUS_DIRECT_LEGACY_EXE"); legacy != "" {
					other = legacy
				}
			}
			two := spawnPilotWorkerWithLANWSS(t, h, other, b, 102, 11, true, false, args...)
			members := []Member{{ID: a.Member, Scope: 81, Epoch: 7, Active: true}, {ID: b.Member, Scope: 81, Epoch: 7, Active: true}}
			next := time.Time{}
			pump := func() {
				if time.Now().After(next) {
					if code, _ := h.routes(members, nil); code != http.StatusOK {
						t.Fatal("test roster unavailable")
					}
					next = time.Now().Add(time.Second)
				}
				one.exchange(t)
				two.exchange(t)
			}
			waitUDP(t, 4, func() bool { pump(); return one.port > 0 && two.port > 0 && h.mode(a, b) == directparty.Direct })
			time.Sleep(200 * time.Millisecond)
			pump()
			transferPilotBytes(t, one, two, []byte("active-peer"))
			if h.s.nativeForwarded.Load() != 0 {
				t.Fatal("fixture never used a direct game path")
			}
			waitUDP(t, 4, func() bool { pump(); return h.mode(a, b) == directparty.Relay })
			for i := 0; i < 6; i++ {
				time.Sleep(70 * time.Millisecond)
				pump()
			}
			if gap {
				if _, err := one.native.WriteToUDP([]byte("fixture-one-unresolved"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(one.port)}); err != nil {
					t.Fatal(err)
				}
				time.Sleep(20 * time.Millisecond)
			}
			start := h.s.nativeForwarded.Load()
			for i := 0; i < 68; i++ {
				pump()
				payload := bytes.Repeat([]byte{byte(i)}, []int{8, 32, 386, 8192}[i%4])
				binary.LittleEndian.PutUint32(payload, uint32(i))
				transferPilotBytes(t, one, two, payload)
				payload[7] ^= 128
				transferPilotBytes(t, two, one, payload)
				if (mixed || gap) && h.mode(a, b) != directparty.Relay {
					t.Fatal("trial changed live routes")
				}
				time.Sleep(36 * time.Millisecond)
			}
			if !mixed && !gap {
				if h.s.directCutCount.Load() != 1 || h.mode(a, b) != directparty.Direct || h.s.nativeForwarded.Load()-start >= 136 {
					t.Fatal("actual disconnect did not return to direct UDP")
				}
			} else if h.s.directCutCount.Load() != 0 || h.s.nativeForwarded.Load()-start != 136 {
				t.Fatal("relay forwarded a duplicate or missed a test frame")
			}
			if mixed {
				if h.s.directRetryStarted.Load() != 0 || h.shadowH2.Load() != 0 || h.shadowReady.Load() {
					t.Fatal("old worker started a retry")
				}
			} else if !h.shadowReady.Load() || h.s.directRetryStarted.Load() != 1 || h.s.directRetryReady.Load() != 1 {
				t.Fatalf("expected exactly one verified candidate, got %d/%d", h.s.directRetryReady.Load(), h.s.directRetryStarted.Load())
			}
		})
	}
}
