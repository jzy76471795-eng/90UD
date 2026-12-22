//go:build windows

package main

import (
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"
)

// Test-only bounded timeline. Synthetic identifiers are used to select the
// affected link in memory; no private material or identifier is logged.
type signalEntry struct {
	at           time.Time
	from, to     uint32
	code         int
	action, mode string
	until        int64
	hasChallenge bool
}

type signalHistory struct {
	mu     sync.Mutex
	events [256]signalEntry
	count  int
}

func (h *signalHistory) record(from uint32, req directSignalRequest, code int, body []byte) {
	var reply directSignalReply
	_ = json.Unmarshal(body, &reply)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events[h.count%len(h.events)] = signalEntry{time.Now(), from, req.Peer, code, req.Action, reply.Mode, reply.ValidForMS, reply.Receipt != ""}
	h.count++
}

func (h *signalHistory) dump(t *testing.T, a, b uint32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for i := max(0, h.count-len(h.events)); i < h.count; i++ {
		e := h.events[i%len(h.events)]
		if e.from == a && e.to == b || e.from == b && e.to == a {
			t.Logf("link t=%dms sideA=%v %s %d %s left=%d challenge=%v", e.at.Sub(now).Milliseconds(), e.from == a, e.action, e.code, e.mode, e.until, e.hasChallenge)
		}
	}
}

func TestPeerMixedEarlyTrace(t *testing.T) {
	if os.Getenv("NINETYUS_PEER_ONLY_SOAK") != "1" {
		t.Skip("requires mixed mesh soak fixtures")
	}
	m := newPeerMesh(t, 4, -1)
	m.waitPairs(t, 6, 0, 0, 0)
	for _, p := range []meshLink{{0, 1}, {0, 2}, {1, 3}} {
		m.fallback(t, p, "probing_wss")
	}
	m.waitPairs(t, 3, 3, 0, 0)
	initial := m.stable(t)
	m.spin(t, time.Second)
	for k, v := range m.stable(t) {
		if initial[k].Mode != v.Mode || initial[k].Revision != v.Revision {
			t.Fatal("pair changed during initial second")
		}
	}
}

// Fail three different WSS circuits on a single mixed four-player mesh.
// Each loss must recover to UDP without touching the five live siblings.
func TestPeerMixedRepeatedRejoin(t *testing.T) {
	if os.Getenv("NINETYUS_PEER_ONLY_SOAK") != "1" {
		t.Skip("requires mixed mesh soak fixtures")
	}
	m := newRecoveryMesh(t, 4, -1, true)
	m.waitPairs(t, 6, 0, 0, 0)
	links := []meshLink{{0, 1}, {0, 2}, {1, 3}}
	for _, p := range links {
		m.fallback(t, p, "probing_wss")
	}
	m.waitPairs(t, 3, 3, 0, 0)
	sent := m.burst(t, 1)
	for i, p := range links {
		prior := m.stable(t)
		m.fallback(t, p, "unavailable")
		m.spin(t, 200*time.Millisecond)
		sent += m.burst(t, byte(2*i+2))
		m.waitPairs(t, 4+i, 2-i, 0, 0)
		delete(m.down, p)
		for k, v := range m.stable(t) {
			if k == p {
				if v.Revision <= prior[k].Revision {
					t.Fatal("lost pair did not acquire a new revision")
				}
			} else if v.Mode != prior[k].Mode || v.Revision != prior[k].Revision {
				t.Fatal("adjacent pair restarted during recovery")
			}
		}
		sent += m.burst(t, byte(2*i+3))
	}
	m.noRelay(t)
	checkWSSProofOnly(t, m)
	if m.status[401].Load() != 0 || m.status[429].Load() != 0 {
		t.Fatal("rejoin signaling rejected")
	}
	t.Logf("3 losses and recoveries; %d exact deliveries; no relay", sent)
}
