package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"golang.org/x/sys/windows"
	"sync"
	"syscall"
	"time"
)

// Parallel opt-in pipe, never multiplexed into an existing RIPC v1 stream.
// Fixed little-endian size and no arbitrary addresses or process handles.
type nativeEventFrame struct {
	Magic, Op                                           uint32
	Serial                                              uint64
	PID, Peer                                           uint32
	Birth                                               uint64
	Context, Status                                     uint32
	Scope, Epoch, Revision, Room, Ticket, First, Second uint64
	Data                                                [40]byte
	Size, Socket                                        uint32
}

const eventMagic = 0x3256454e // NEV2
const eventSize = 144

type nativeEventGrant struct {
	proof  *nativeRoomProof
	cookie uint64
}
type nativeEventACK struct {
	batch   *nativeReceiptBatch
	route   partyWireRoute
	receipt nativeACKReceipt
	when    time.Time
	data    [40]byte
	size    uint32
	id      uint64
	offered bool
}
type nativeEventSession struct {
	visits  map[uint32]nativeVisit
	grants  map[uint32]nativeEventGrant
	pending []nativeEventACK
	serial  uint64
}
type nativeVisit struct {
	node                       *edgeRoute
	revision, id, prior, bound uint64
	entered                    time.Time
}
type nativeEventHub struct {
	mu     sync.Mutex
	active *nativeEventSession
}

func (h *nativeEventHub) post(r partyWireRoute, t nativeACKReceipt, raw []byte, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.active
	if s == nil || t.audit == nil || len(raw) > 40 {
		return
	}
	s.prune(at)
	if len(s.pending) >= 64 {
		t.audit.noteConsumerOverflow()
		return
	}
	s.serial++
	item := nativeEventACK{route: r, receipt: t, when: at, id: s.serial, size: uint32(len(raw))}
	copy(item.data[:], raw)
	s.pending = append(s.pending, item)
}

func (s *nativeEventSession) prune(now time.Time) {
	n := 0
	for _, a := range s.pending {
		if now.Sub(a.when) < 2*time.Second {
			s.pending[n] = a
			n++
		}
	}
	clear(s.pending[n:])
	s.pending = s.pending[:n]
}

func (e *edgeClient) serveNativeEvents(ctx context.Context, p *pipeBridge) error {
	return p.serveBound(ctx, nil, e.nativeEventConnection)
}

func (e *edgeClient) nativeEventConnection(ctx context.Context, h syscall.Handle, game gameIdentity) {
	var seed [8]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return
	}
	s := &nativeEventSession{grants: make(map[uint32]nativeEventGrant), serial: binary.LittleEndian.Uint64(seed[:]) >> 1}
	hub := &e.eventsV2
	hub.mu.Lock()
	if hub.active != nil {
		hub.mu.Unlock()
		return
	}
	hub.active = s
	hub.mu.Unlock()
	defer func() { hub.mu.Lock(); hub.active = nil; clear(s.pending); hub.mu.Unlock() }()
	var raw [eventSize]byte
	for serial := uint64(1); serial != 0 && ctx.Err() == nil; serial++ {
		if pipeIOLimit(ctx, h, raw[:], false, 10*time.Second) != nil {
			return
		}
		var req nativeEventFrame
		n, err := binary.Decode(raw[:], binary.LittleEndian, &req)
		if err != nil || n != eventSize || req.Magic != eventMagic || req.Serial != serial || req.PID != game.PID || req.Birth != game.Created || req.Status != 0 ||
			req.Op < 1 || req.Op > 8 || req.Size > 40 {
			return
		}
		reply := e.nativeEvent(s, req)
		if _, err = binary.Encode(raw[:], binary.LittleEndian, &reply); err != nil || pipeIO(ctx, h, raw[:], true) != nil {
			return
		}
	}
}

// Use the same FILETIME clock as the C++ producer at cross-process
// fences. A normal Go wall-clock sample can lag a previous FILETIME.
var hasNativeClock = windows.LoadGetSystemTimePreciseAsFileTime() == nil

func nativeClock() time.Time {
	if !hasNativeClock {
		return time.Now()
	}
	var ft windows.Filetime
	windows.GetSystemTimePreciseAsFileTime(&ft)
	return eventTime(uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime))
}
func eventTime(t uint64) time.Time {
	const base = 116444736000000000
	if t <= base || t-base > 1<<56 {
		return time.Time{}
	}
	return time.Unix(0, int64(t-base)*100)
}

func (e *edgeClient) nativeEvent(s *nativeEventSession, q nativeEventFrame) nativeEventFrame {
	a := q
	a.Data = [40]byte{}
	a.Size, a.Status = 0, 0
	e.mu.Lock()
	defer e.mu.Unlock()
	n := e.nodes[q.Peer]
	now := nativeClock()
	h := Header{Kind: 1, Source: e.cfg.Grant.Member, Target: q.Peer, Scope: q.Scope, Epoch: q.Epoch}
	if !e.cfg.ParentIPC || !e.cfg.peerOnly || q.Context != e.native.Context || q.Socket != e.native.Socket || q.Socket == 0 ||
		n == nil || !e.permitsLocked(h) || !n.partyWire.matchesLocked(e, n, now) {
		return a
	}
	r := n.partyWire
	if r.mode != partyWireDirectUDP && r.mode != partyWireDirectWSS {
		return a
	}
	if q.Op == 6 {
		delete(s.grants, q.Peer)
		delete(s.visits, q.Peer)
		n.roomV2 = nil
		a.Status = 1
		return a
	}
	if q.Op == 5 {
		entered := eventTime(q.First)
		if !e.roomV2 || r.mode != partyWireDirectUDP || q.Room == 0 || q.Size != 0 || q.Ticket != 0 || q.Room <= s.visits[q.Peer].id || entered.After(now) || now.Sub(entered) > 100*time.Millisecond {
			return a
		}
		if s.visits == nil {
			s.visits = make(map[uint32]nativeVisit)
		}
		if len(s.visits) > 16 {
			return a
		}
		delete(s.grants, q.Peer)
		s.visits[q.Peer] = nativeVisit{node: n, revision: r.revision, id: q.Room, prior: n.lastRoomPhase, entered: now}
		a.Status = 1
		return a
	}
	if q.Op == 1 || q.Op == 2 {
		proof := n.roomV2
		if q.Op == 1 && q.Room == 0 {
			v := s.visits[q.Peer]
			if proof == nil || v.id == 0 || v.id != q.First || v.node != n || v.revision != r.revision || v.prior == proof.generation || !proof.committed.After(v.entered) ||
				v.bound != 0 && v.bound != proof.generation {
				return a
			}
			v.bound = proof.generation
			s.visits[q.Peer] = v
			q.Room = proof.generation
			a.Room = q.Room
		}
		if !e.roomV2 || !proof.live(r, now) || !proof.dynamic || q.Room != proof.generation || !now.Before(n.batchUntil) || n.batchPhase != proof.generation ||
			n.handoff != nil || n.cutGate != nil {
			return a
		}
		g := s.grants[q.Peer]
		if q.Op == 1 {
			if q.Size != 0 || q.Ticket != 0 || q.Revision != 0 {
				return a
			}
			if g.proof != proof {
				var stamp [8]byte
				if _, err := rand.Read(stamp[:]); err != nil {
					return a
				}
				g = nativeEventGrant{proof, binary.LittleEndian.Uint64(stamp[:])}
				if g.cookie == 0 {
					return a
				}
				if len(s.grants) > 16 {
					clear(s.grants)
				}
				s.grants[q.Peer] = g
			}
			a.Ticket, a.Revision, a.Status = g.cookie, r.revision, 1
			return a
		}
		if g.proof != proof || g.cookie != q.Ticket || q.Revision != r.revision || q.Size != 8 && q.Size != 16 {
			return a
		}
		if cap(r.out)-len(r.out) < int(q.Size/8) {
			if e.localMedia != nil {
				e.localMedia.transport(r, true, peerTraffic{offered: int(q.Size / 8), offeredBytes: int(q.Size), full: true, pending: len(r.out)})
			}
			return a
		}
		at := [2]time.Time{eventTime(q.First), eventTime(q.Second)}
		var packets [2]Packet
		for i := 0; i < int(q.Size/8); i++ {
			if at[i].After(now) || now.Sub(at[i]) >= 100*time.Millisecond || at[i].Before(proof.committed) || i > 0 && at[i].Before(at[i-1]) {
				return a
			}
			p, ok := proof.created(r, h, q.Data[i*8:i*8+8], at[i])
			if !ok {
				return a
			}
			packets[i] = p
		}
		// The edge write lock excludes native enqueue. No partial success
		// reported as a retryable refusal, even if a writer wakes mid-batch.
		for i := 0; i < int(q.Size/8); i++ {
			e.b5Prepare(r, &packets[i])
			select {
			case r.out <- packets[i]:
				e.b5Enqueued(r, packets[i])
				if e.localMedia != nil {
					e.localMedia.transport(r, true, peerTraffic{offered: 1, offeredBytes: 8, pending: len(r.out)})
				}
				a.Status = 1
			default:
				packets[i].b5Leave()
				if e.localMedia != nil {
					remain := int(q.Size/8) - i
					e.localMedia.transport(r, true, peerTraffic{offered: remain, offeredBytes: remain * 8, full: true, pending: len(r.out)})
				}
				if i != 0 {
					a.Status = 2
				}
				return a
			}
		}
		return a
	}
	if q.Op != 3 && q.Op != 4 && q.Op != 7 && q.Op != 8 {
		return a
	}
	hub := &e.eventsV2
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if hub.active != s {
		return a
	}
	s.prune(now)
	for i := range s.pending {
		v := &s.pending[i]
		if v.route.node != n || !v.route.matchesLocked(e, n, now) || v.receipt.audit != e.ackDiagnostic.Load() || !v.receipt.audit.matchesLocked(e, n) {
			continue
		}
		if q.Op == 3 || q.Op == 7 {
			if v.offered || q.Size != v.size || q.Data != v.data || q.Ticket != 0 {
				continue
			}
			if q.Op == 7 {
				if q.Second > maxNativeRetirements || q.Revision != 0 || q.Room < 1 || q.Room > 10 || q.First == 0 {
					return a
				}
				read := eventTime(q.First)
				if !v.receipt.uniqueAtClaim(read, now) {
					s.removePending(i)
					return a
				}
				v.batch = &nativeReceiptBatch{slot: byte(q.Room - 1), read: read, total: int(q.Second)}
				if q.Second == 0 {
					if v.receipt.commitNative(v.batch, now) {
						a.Status = 1
					}
					s.removePending(i)
					return a
				}
			}
			v.offered = true
			a.Data, a.Size, a.Revision, a.Ticket, a.Status = v.data, v.size, r.revision, v.id, 1
			return a
		}
		if !v.offered || q.Ticket != v.id || q.Revision != r.revision {
			continue
		}
		if q.Op == 8 {
			if v.batch == nil || !v.batch.appendFrame(q, now) {
				s.removePending(i)
				return a
			}
			if len(v.batch.items) < v.batch.total {
				a.Status = 1
				return a
			}
			if v.receipt.commitNative(v.batch, now) {
				a.Status = 1
			}
			s.removePending(i)
			return a
		}
		if q.Size != 4 || v.batch != nil {
			return a
		}
		if v.receipt.retired(binary.LittleEndian.Uint32(q.Data[:]), eventTime(q.First), eventTime(q.Second), now) {
			a.Status = 1
		}
		s.removePending(i)
		return a
	}
	return a
}
