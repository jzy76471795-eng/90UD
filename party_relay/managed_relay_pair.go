package main

import (
	"partyrelay/directparty"
	"sync"
	"time"
)

type managedRelayPair struct {
	recoveryShadow *directRecoveryState
	mu             sync.RWMutex
	observed       uint8
	owned          bool
	selection      [2]managedUDPSelection
}

// Called inside the authorized signaling transaction, with the controller
// lock held. The per-pair lock orders transitions against media writes.
func (t *directTeam) signalWirePair(pair directparty.Pair, from, to *relaySession) *managedRelayPair {
	if !from.directWire || !to.directWire {
		return nil
	}
	p := t.wire[pair]
	if p == nil {
		p = &managedRelayPair{}
		t.wire[pair] = p
	}
	p.mu.Lock()
	return p
}

// The caller holds this pair's write lock. Both workers must explicitly
// enter the signed pair before the server replaces its legacy carrier.
func (p *managedRelayPair) publish(view directparty.View, member uint32, probe bool) string {
	if p == nil {
		return ""
	}
	if probe {
		if member == view.Pair.Low {
			p.observed |= 1
		} else {
			p.observed |= 2
		}
	}
	if p.observed != 3 {
		return ""
	}
	switch view.Mode {
	case directparty.Direct, directparty.DirectWSS, directparty.Relay, directparty.RelayUDP:
		p.owned = true
	}
	return managedRelayWireProfile
}

// The coordinator owns the mode and revision. This pair record tracks only
// opt-in and holds a read fence during the bounded carrier write.
func (c *directController) managedPair(id directparty.Team, pair directparty.Pair) (*directTeam, *managedRelayPair) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if team := c.teams[id]; team != nil {
		return team, team.wire[pair]
	}
	return nil, nil
}

func (v *service) fenceManagedRelayWire(s *relaySession, h Header, udp bool, now time.Time) (func(), bool) {
	_, release, allowed := v.lockManagedRelayWire(s, h, udp, now)
	return release, allowed
}

func (v *service) lockManagedRelayWire(s *relaySession, h Header, udp bool, now time.Time) (*managedRelayPair, func(), bool) {
	if v.peerOnly {
		return nil, nil, false
	}
	lab := v.directParty
	if lab == nil || !s.directWire {
		return nil, nil, h.PairRevision == 0
	}
	teamID := directparty.Team{Scope: h.Scope, Epoch: h.Epoch}
	pair := directparty.Pair{Low: min(h.Source, h.Target), High: max(h.Source, h.Target)}
	team, state := lab.managedPair(teamID, pair)
	if state == nil {
		return nil, nil, h.PairRevision == 0
	}
	state.mu.RLock()
	allowed := h.PairRevision == 0 && !state.owned
	if state.owned {
		mode := directparty.Relay
		if udp {
			mode = directparty.RelayUDP
		}
		view, known := team.coordinator.Current(pair, now)
		allowed = known && view.Mode == mode && h.PairRevision != 0 && h.PairRevision == view.Revision
	}
	if !allowed {
		state.mu.RUnlock()
		return nil, nil, false
	}
	return state, state.mu.RUnlock, true
}

func (v *service) permitsManagedRelayWire(s *relaySession, h Header, udp bool, now time.Time) bool {
	release, allowed := v.fenceManagedRelayWire(s, h, udp, now)
	if release != nil {
		release()
	}
	return allowed
}
