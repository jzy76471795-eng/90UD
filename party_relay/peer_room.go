package main

import (
	"time"

	"partyrelay/directparty"
)

type peerRoomMember struct {
	Member uint32 `json:"member"`
	Phase  uint64 `json:"phase"`
}

type peerMediaGate struct {
	sourceOK   bool
	explicit   bool
	continuity uint64
	until      time.Time
	combat     map[uint32]uint64
	rooms      map[uint32]uint64
	batch      map[uint32]bool
}

const mediaGateLifetime = 1250 * time.Millisecond
const peerBatchWindow = 500 * time.Millisecond

// A pause, expired snapshot or rollout boundary invalidates staged work,
// even if both subsequent reports happen to describe the same room.
func (a *Authority) installMediaGate(s Snapshot, now time.Time) {
	g := s.mediaGate
	if g.explicit {
		g.until = now.Add(min(mediaGateLifetime, time.Duration(s.Issued-now.UnixMilli())*time.Millisecond+mediaGateLifetime, a.expires.Sub(now)))
		g.continuity = s.Version
		if a.mediaGate.explicit && now.Before(a.mediaGate.until) {
			g.continuity = a.mediaGate.continuity
		}
	}
	a.mediaGate = g
}

// The optional lists are in the authenticated control envelope, only
// restricting optimizations. Nothing here can create a route or renew it.
func (s *Snapshot) setMediaGate(rooms []peerRoomMember, batch []uint32) bool {
	s.mediaGate = peerMediaGate{explicit: true}
	if rooms == nil || batch == nil || len(rooms) > 512 || len(batch) > 512 {
		// Only a request without either field uses the old town defaults.
		s.town = nil
		return false
	}
	g := peerMediaGate{explicit: true, rooms: make(map[uint32]uint64, len(rooms)), batch: make(map[uint32]bool, len(batch))}
	conflicts := make(map[uint32]bool)
	for _, r := range rooms {
		if r.Member == 0 || r.Phase == 0 || r.Phase > 1<<63 || g.rooms[r.Member] != 0 || s.town[r.Member] {
			conflicts[r.Member] = true
			delete(s.town, r.Member)
			continue
		}
		g.rooms[r.Member] = r.Phase
	}
	for id := range conflicts {
		delete(g.rooms, id)
	}
	for _, id := range batch {
		// Snapshot delivery alone cannot prove a per-packet room boundary.
		if id != 0 && s.town[id] {
			g.batch[id] = true
		}
	}
	s.mediaGate = g
	return len(conflicts) == 0
}

// Only call after the existing authority and team checks. Zero identifies
// the original town trial. A room trial always has a positive generation.
func (a *Authority) mediaPhase(p directparty.Pair, now time.Time) (phase uint64, town, batch bool) {
	g := a.mediaGate
	if g.explicit && !now.Before(g.until) {
		return 0, false, false
	}
	if a.town[p.Low] && a.town[p.High] {
		return 0, true, !g.explicit || g.batch[p.Low] && g.batch[p.High] && g.until.Sub(now) >= peerBatchWindow
	}
	if x := a.mediaGate.rooms[p.Low]; x != 0 && x == a.mediaGate.rooms[p.High] {
		return x, false, false
	}
	return 0, false, false
}

// Count decisions, not players or loss. The control client deliberately
// withholds uncertain observations, so no evidence does not mean loading.
func (g peerMediaGate) decision(p directparty.Pair, now time.Time, both, allowed bool, reply directSignalReply) string {
	switch {
	case !both:
		return "upgrade_pair_ineligible_responses"
	case g.explicit && !now.Before(g.until):
		return "upgrade_gate_expired_responses"
	case reply.TownReady && reply.RoomPhase != 0:
		return "upgrade_room_ready_responses"
	case reply.TownReady:
		return "upgrade_town_ready_responses"
	case allowed:
		return "upgrade_cooldown_responses"
	case g.rooms[p.Low] != 0 && g.rooms[p.High] != 0:
		if g.rooms[p.Low] != g.rooms[p.High] {
			return "upgrade_room_mismatch_responses"
		}
		return "upgrade_room_unsupported_responses"
	default:
		return "upgrade_no_pair_evidence_responses"
	}
}

func (v *service) cancelPeerTrial(p *peerRetry, phase uint64, eligible bool, g peerMediaGate, now time.Time) {
	if p == nil || p.shadow == nil || eligible && p.shadowPhase == phase && p.shadowGate == g.continuity {
		return
	}
	if p.shadowGate != g.continuity || g.explicit && !now.Before(g.until) {
		v.peerMetrics.add("upgrade_gate_expired_or_replaced")
	} else if !eligible {
		v.peerMetrics.add("upgrade_gate_revoked")
	} else {
		v.peerMetrics.add("upgrade_phase_changed")
	}
	// Do not alter the committed coordinator, its consent, revision or
	// backoff. A retired trial revision can never be committed again.
	p.shadow = nil
	p.shadowPhase = 0
	p.shadowGate = 0
	p.trialUntil = time.Time{}
}

// Drop incomplete candidates before ACK, including a brief intervening
// settlement with no edge poll. Signals also recheck the gate under the same
// authority lock at the actual commit. Keep registry → authority → lab order.
func (v *service) cancelChangedPeerTrials() {
	lab := v.directParty
	if !v.peerOnly || !v.peerRecovery || lab == nil {
		return
	}
	a := v.registry.authority
	a.mu.RLock()
	defer a.mu.RUnlock()
	lab.mu.Lock()
	defer lab.mu.Unlock()
	now := time.Now()
	for key, team := range lab.teams {
		for pair, rec := range team.pairs {
			if rec != nil && rec.source.phase != 0 {
				rec.source.observe(a.mediaGate, pair, now)
			}
		}
		for pair, p := range team.recovery {
			if p == nil || p.shadow == nil {
				continue
			}
			phase, town, _ := a.mediaPhase(pair, now)
			ok := (town || phase != 0) && a.permitsLocked(Header{Source: pair.Low, Target: pair.High, Scope: key.Scope, Epoch: key.Epoch}, now)
			v.cancelPeerTrial(p, phase, ok, a.mediaGate, now)
		}
	}
}
