package main

import "time"

// The surviving WSS socket keeps its small probes. Stop its large probes only
// after every game pair has a current managed UDP selection. A mixed or changed
// roster immediately returns WSS to its original full-sized proof schedule.
func (e *edgeClient) allGamePairsUseManagedUDP(view remoteView) bool {
	now := time.Now()
	if !e.pilotLeaseAlive(now) {
		return false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.managedRelayWire || !view.Active || !view.guardedUDPRenew || view.Transport.Failed ||
		e.remote.Version != view.Version || e.remote.Transport != view.Transport ||
		e.pathFailed || e.published != view.Version || e.native.Installed != view.Version || !now.Before(e.deadline) || len(e.nodes) == 0 || len(e.nodes) != len(view.Peers) {
		return false
	}
	for peer, node := range e.nodes {
		decision := node.partyWire
		if decision.mode != partyWireRelayUDP || !decision.matchesLocked(e, node, now) ||
			e.managedUDPDestinationLocked(peer, decision.revision, now) == nil {
			return false
		}
	}
	return true
}
