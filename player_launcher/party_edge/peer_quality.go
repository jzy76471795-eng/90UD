package main

import (
	"sync"
	"time"
)

// This cache belongs to one edge process. Peer numbers only order validation
// for already authorized teammates. Addresses, proof material and game
// payloads are never cached. Cache hits cannot authorize use of a route.
type peerQualityBook struct {
	mu      sync.Mutex
	entries map[uint32]peerHistory
}
type peerHistory struct {
	dual                 dualHistory
	last                 time.Time
	preferred            partyWireMode
	goodUntil, holdUntil time.Time
	rtt, jitter          time.Duration
	misses               uint32
	samples              int
}

const historyLife = 5 * time.Minute

func (b *peerQualityBook) put(peer uint32, now time.Time, edit func(*peerHistory)) {
	if peer == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = make(map[uint32]peerHistory)
	}
	h, found := b.entries[peer]
	if !found && len(b.entries) >= 32 {
		var oldest uint32
		for p, x := range b.entries {
			if oldest == 0 || x.last.Before(b.entries[oldest].last) {
				oldest = p
			}
		}
		delete(b.entries, oldest)
	}
	if now.Sub(h.last) > historyLife {
		h = peerHistory{}
	}
	h.last = now
	edit(&h)
	b.entries[peer] = h
}
func (b *peerQualityBook) read(peer uint32, now time.Time) peerHistory {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.entries[peer]
	if now.Sub(h.last) > historyLife {
		return peerHistory{}
	}
	return h
}
func (b *peerQualityBook) established(peer uint32, mode partyWireMode, now time.Time) {
	b.establishedOn(peer, mode, now, dualHistory{})
}

func (b *peerQualityBook) establishedOn(peer uint32, mode partyWireMode, now time.Time, dual dualHistory) {
	b.put(peer, now, func(h *peerHistory) {
		h.dual = dual
		// A newly committed UDP candidate has a different measurement window.
		// Retain the cooldown, but never charge the old route's jitter or misses.
		if mode == partyWireDirectUDP {
			h.rtt, h.jitter, h.samples, h.misses = 0, 0, 0, 0
		}
		h.preferred = mode
		h.goodUntil = now.Add(historyLife)
	})
}

// Existing challenge echoes give a round-trip estimate that includes local
// scheduling. An unanswered interval is not a measured game packet loss.
func (b *peerQualityBook) echo(peer uint32, now time.Time, rtt time.Duration, miss bool) {
	b.put(peer, now, func(h *peerHistory) {
		increment := uint32(0)
		if miss {
			increment = 1000
		} else {
			rtt = max(time.Microsecond, min(2*time.Second, rtt))
			if h.rtt == 0 {
				h.rtt = rtt
			} else {
				delta := rtt - h.rtt
				h.rtt += delta / 4
				if delta < 0 {
					delta = -delta
				}
				h.jitter += (delta - h.jitter) / 4
			}
		}
		h.misses = (h.misses*7 + increment) / 8
		h.samples = min(h.samples+1, 64)
		if h.samples >= 5 {
			score := h.rtt + 2*h.jitter + time.Duration(h.misses)*time.Millisecond
			if score > 320*time.Millisecond {
				h.holdUntil = now.Add(35 * time.Second)
			}
			if score < 170*time.Millisecond && h.misses < 70 {
				h.holdUntil = time.Time{}
			}
		}
	})
}

// Only delay voluntary WSS -> UDP trials. Initial setup, hard failure,
// revocation and recovery of an unavailable pair never wait for this hint.
func (b *peerQualityBook) trialAllowed(peer uint32, now time.Time) bool {
	return !now.Before(b.read(peer, now).holdUntil)
}
func (b *peerQualityBook) order(current map[uint32]pilotFence, workersPresent func(uint32) bool, now time.Time) []uint32 {
	var out []uint32
	for p := range current {
		if !workersPresent(p) {
			out = append(out, p)
		}
	}
	if len(out) < 2 {
		return out
	}
	score := func(p uint32) int {
		h := b.read(p, now)
		if !now.Before(h.goodUntil) {
			return 0
		}
		if h.preferred == partyWireDirectUDP && !now.Before(h.holdUntil) {
			return 2
		}
		return 1
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			l, r := out[j-1], out[j]
			a, b := score(l), score(r)
			if a > b || a == b && l < r {
				break
			}
			out[j], out[j-1] = l, r
		}
	}
	return out
}
