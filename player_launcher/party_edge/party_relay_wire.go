package main

import "time"

func (e *edgeClient) canQueueManagedRelay(route partyWireRoute) bool {
	return !e.cfg.peerOnly && e.managedRelayWire && (route.mode == partyWireRelayWSS || route.mode == partyWireRelayUDP)
}

func (e *edgeClient) managedRelayModeLocked(h Header) (string, bool) {
	if e.cfg.peerOnly || !e.managedRelayWire || h.PairRevision == 0 {
		return "", false
	}
	peer := h.Source
	if peer == e.cfg.Grant.Member {
		peer = h.Target
	}
	n := e.nodes[peer]
	if n == nil || n.partyWire.revision != h.PairRevision ||
		!n.partyWire.matchesLocked(e, n, time.Now()) {
		return "", false
	}
	switch n.partyWire.mode {
	case partyWireRelayWSS:
		return "wss", !e.pilotWSSDown.Load()
	case partyWireRelayUDP:
		return "udp", !e.pilotWSSDown.Load() || e.pilotLeaseAlive(time.Now())
	default:
		return "", false
	}
}

func (e *edgeClient) receiverPartyWireLocked(h Header, udp bool) bool {
	if h.PairRevision == 0 {
		return e.legacyPartyWireLocked(h) && ((e.remote.Transport.Mode == "udp") == udp)
	}
	mode, ok := e.managedRelayModeLocked(h)
	return ok && ((mode == "udp") == udp)
}
