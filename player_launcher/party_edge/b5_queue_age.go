package main

import (
	"sync/atomic"
	"time"
)

// This ledger tracks direct native payloads, including a held lookahead.
// It never references a channel, route, packet body, grant or player.
const b5MaxWaiting = 32

type b5Waiters struct {
	capacity int
	mode     partyWireMode
	until    atomic.Pointer[time.Time]
	entries  [b5MaxWaiting]atomic.Pointer[b5WaitTicket]
	changing atomic.Int32
	sequence atomic.Uint64
	missed   atomic.Uint64
}
type b5WaitTicket struct {
	owner  *b5Waiters
	slot   *atomic.Pointer[b5WaitTicket]
	queued time.Time
	held   atomic.Bool
	status atomic.Uint32 // 0 reserved, 1 waiting, 2 removed
}
type b5PendingSnapshot struct {
	State    string `json:"state"`
	Held     int    `json:"held_lookahead,omitempty"`
	Pending  int    `json:"observed_pending"`
	OldestUS int64  `json:"oldest_pending_us"`
	Gaps     uint64 `json:"untracked_since_install,omitempty"`
}

func b5Retire(n *edgeRoute) {
	if n != nil && n.mediaLink != nil {
		n.mediaLink.waiters.Store(nil)
	}
}
func (k *peerMediaLink) b5Install(previous, next partyWireRoute) {
	if next.mode != partyWireDirectUDP && next.mode != partyWireDirectWSS {
		k.waiters.Store(nil)
		return
	}
	end := next.until
	b := k.waiters.Load()
	if b == nil || previous.revision != next.revision || b.mode != next.mode || previous.out != next.out {
		b = &b5Waiters{mode: next.mode, capacity: cap(next.out)}
		b.until.Store(&end)
		k.waiters.Store(b)
		return
	}
	b.until.Store(&end)
}

// Reserve before sending. A consumer can run before the producer resumes.
// A failed enqueue or an already-consumed item can never become visible later.
func (e *edgeClient) b5Prepare(r partyWireRoute, p *Packet) {
	if e.localMedia == nil || r.node == nil || r.node.mediaLink == nil {
		return
	}
	p.waiting = nil
	b := r.node.mediaLink.waiters.Load()
	if b == nil || r.out != r.node.partyWire.out || b.mode != r.mode || r.revision != r.node.partyWire.revision {
		return
	}
	t := &b5WaitTicket{owner: b}
	for i := range b.entries {
		slot := &b.entries[i]
		if slot.Load() != nil {
			continue
		}
		t.slot = slot
		if slot.CompareAndSwap(nil, t) {
			p.waiting = t
			return
		}
	}
}
func (e *edgeClient) b5Enqueued(r partyWireRoute, p Packet) {
	if e.localMedia == nil {
		return
	}
	t := p.waiting
	if t == nil {
		if r.node != nil && r.node.mediaLink != nil {
			if b := r.node.mediaLink.waiters.Load(); b != nil {
				b.missed.Add(1)
			}
		}
		return
	}
	b := t.owner
	b.changing.Add(1)
	t.queued = time.Now()
	t.status.CompareAndSwap(0, 1)
	b.sequence.Add(1)
	b.changing.Add(-1)
}
func (p Packet) b5Hold() {
	if t := p.waiting; t != nil {
		t.owner.changing.Add(1)
		t.held.Store(true)
		t.owner.sequence.Add(1)
		t.owner.changing.Add(-1)
	}
}
func (p Packet) b5Leave() {
	t := p.waiting
	if t == nil {
		return
	}
	b := t.owner
	b.changing.Add(1)
	t.status.Store(2)
	t.slot.CompareAndSwap(t, nil)
	b.sequence.Add(1)
	b.changing.Add(-1)
}

// The read is bounded. Refuse a mixed-generation or concurrent snapshot.
// The current time is taken at sampling, never at the previous dequeue.
func (k *peerMediaLink) b5Pending(mode partyWireMode) b5PendingSnapshot {
	if k == nil {
		return b5PendingSnapshot{State: "inactive"}
	}
	b := k.waiters.Load()
	if b == nil || b.mode != mode {
		return b5PendingSnapshot{State: "inactive"}
	}
	for n := 0; n < 3; n++ {
		seq := b.sequence.Load()
		if b.changing.Load() != 0 {
			continue
		}
		lease := b.until.Load()
		now := time.Now()
		if lease == nil || !now.Before(*lease) {
			return b5PendingSnapshot{State: "expired"}
		}
		s := b5PendingSnapshot{State: "current"}
		for i := range b.entries {
			t := b.entries[i].Load()
			if t == nil || t.status.Load() != 1 {
				continue
			}
			if t.held.Load() {
				s.Held++
			}
			s.Pending++
			s.OldestUS = max(s.OldestUS, now.Sub(t.queued).Microseconds())
		}
		// The channel can be refilled in the short interval after a receive
		// and before the writer enters the common media path.
		if s.Pending-s.Held > b.capacity || s.Held > 1 {
			continue
		}
		if s.Gaps = b.missed.Load(); s.Gaps != 0 {
			s.State = "partial"
		}
		if b.changing.Load() == 0 && seq == b.sequence.Load() && b.until.Load() == lease && k.waiters.Load() == b {
			return s
		}
	}
	return b5PendingSnapshot{State: "busy"}
}
