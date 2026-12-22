package main

import (
	"partyrelay/directparty"
	"time"
)

// Never populate the room-upgrade or town maps from combat evidence.
// A conflicting hint turns off optional work, without touching the roster.
func (s *Snapshot) combatBatch(rows []peerRoomMember) bool {
	g := &s.mediaGate
	if len(rows) == 0 {
		return true
	}
	good := g.explicit && len(rows) <= 512
	seen := make(map[uint32]uint64)
	active := make(map[uint32]bool)
	for _, m := range s.Members {
		active[m.ID] = m.Active && m.Scope != 0 && m.Epoch != 0
	}
	if good {
		for _, r := range rows {
			if r.Member == 0 || !active[r.Member] || r.Phase <= 1<<63 || seen[r.Member] != 0 || s.town[r.Member] || g.rooms[r.Member] != 0 || g.batch[r.Member] {
				good = false
				break
			}
			seen[r.Member] = r.Phase
		}
	}
	if !good {
		s.town = nil
		g.rooms = nil
		g.batch = nil
		g.combat = nil
		return false
	}
	g.combat = seen
	return true
}
func (g peerMediaGate) combatPhase(pair directparty.Pair, now time.Time) uint64 {
	if g.explicit && g.until.Sub(now) >= peerBatchWindow {
		if p := g.combat[pair.Low]; p > 1<<63 && p == g.combat[pair.High] {
			return p
		}
	}
	return 0
}
