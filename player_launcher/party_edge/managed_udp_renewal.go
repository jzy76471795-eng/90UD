package main

import (
	"context"
	"net"
	"sync"
	"time"
)

const managedUDPSelectionWindow = time.Second

type managedUDPLease struct {
	revision   uint64
	generation string
	conn       *net.UDPConn
	until      time.Time
}

func (lease managedUDPLease) usableLocked(u *edgeUDP, revision uint64, now time.Time) bool {
	return lease.revision == revision && lease.conn != nil && lease.conn == u.conn &&
		lease.generation == u.generation && now.Before(lease.until) && u.selected && !u.paused &&
		u.proofsFresh(now, udpLegacyProofAge, udpLegacyProofAge, udpLegacyProofAge)
}

// Caller holds e.mu. A pair renewal never lends its selection to some other
// destination, or advances the ordinary edge-to-relay UDP selection.
func (e *edgeClient) managedUDPDestinationLocked(peer uint32, revision uint64, now time.Time) *net.UDPConn {
	u, n := e.udp, e.nodes[peer]
	if u == nil || n == nil || n.partyWire.mode != partyWireRelayUDP || n.partyWire.revision != revision {
		return nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !n.managedUDPLease.usableLocked(u, revision, now) {
		return nil
	}
	return u.conn
}

func (e *edgeClient) mayRenewSharedSelection(view remoteView) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	hasScoped := false
	now := time.Now()
	for id, n := range e.nodes {
		if n.partyWire.revision == 0 && view.Transport.Mode == "udp" {
			return true
		}
		if n.partyWire.mode == partyWireRelayUDP {
			if !n.partyWire.matchesLocked(e, n, now) ||
				e.managedUDPDestinationLocked(id, n.partyWire.revision, now) == nil {
				return true
			}
			hasScoped = true
		}
	}
	return !hasScoped
}

type managedUDPRenewal struct {
	node              *edgeRoute
	revision, version uint64
	generation        string
	nativeGeneration  uint64
	conn              *net.UDPConn
	deadline          time.Time
}

func (renew managedUDPRenewal) routeValidLocked(e *edgeClient, now time.Time) bool {
	n := renew.node
	return n != nil && e.managedRelayWire && e.remote.guardedUDPRenew &&
		e.remote.Active && e.remote.Version == renew.version && e.published == renew.version &&
		e.native.Installed == renew.version && e.nativeGeneration == renew.nativeGeneration &&
		e.failed.Load() == 0 && !e.pathFailed && !e.remote.Transport.Failed &&
		now.Before(e.deadline) && now.Before(renew.deadline) && now.Sub(e.nativeAt) < time.Second &&
		e.nodes[n.Route.Member] == n && n.partyWire.mode == partyWireRelayUDP &&
		n.partyWire.revision == renew.revision && n.partyWire.matchesLocked(e, n, now)
}

func (renew managedUDPRenewal) endpointValidLocked(u *edgeUDP, now time.Time) bool {
	return renew.conn != nil && u.conn == renew.conn && renew.generation != "" &&
		u.generation == renew.generation && u.selected && !u.paused &&
		u.proofsFresh(now, udpLegacyProofAge, udpLegacyProofAge, udpLegacyProofAge)
}

func (e *edgeClient) managedUDPRenewals(now time.Time) []managedUDPRenewal {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.managedRelayWire || !e.remote.guardedUDPRenew || e.udp == nil {
		return nil
	}
	u := e.udp
	u.mu.Lock()
	defer u.mu.Unlock()
	var due []managedUDPRenewal
	for _, node := range e.nodes {
		renew := managedUDPRenewal{
			node: node, revision: node.partyWire.revision, version: e.remote.Version,
			generation: u.generation, conn: u.conn, nativeGeneration: e.nativeGeneration,
			deadline: e.deadline,
		}
		if !renew.routeValidLocked(e, now) || !renew.endpointValidLocked(u, now) {
			continue
		}
		lease := node.managedUDPLease
		if !lease.usableLocked(u, renew.revision, now) {
			if now.Sub(u.selectedAt) < 500*time.Millisecond {
				continue
			}
		} else if lease.until.Sub(now) > 400*time.Millisecond {
			continue
		}
		due = append(due, renew)
	}
	return due
}

func (e *edgeClient) runManagedUDPRenewal(ctx context.Context) {
	ticker := time.NewTicker(edgePollTick / 2)
	defer ticker.Stop()
	var workers sync.WaitGroup
	defer workers.Wait()
	busy := map[uint32]bool{}
	completed := make(chan uint32, 3)
	for {
		select {
		case <-ctx.Done():
			return
		case peer := <-completed:
			delete(busy, peer)
		case <-ticker.C:
			for _, renewal := range e.managedUDPRenewals(time.Now()) {
				peer := renewal.node.Route.Member
				if busy[peer] || len(busy) >= 3 {
					continue
				}
				busy[peer] = true
				workers.Go(func() {
					e.renewManagedUDP(ctx, renewal)
					completed <- peer
				})
			}
		}
	}
}

func (e *edgeClient) renewManagedUDP(ctx context.Context, renew managedUDPRenewal) {
	if ctx.Err() != nil || time.Until(renew.deadline) <= 0 {
		return
	}
	e.mu.RLock()
	e.udp.mu.Lock()
	start := time.Now()
	valid := renew.routeValidLocked(e, start) && renew.endpointValidLocked(e.udp, start)
	e.udp.mu.Unlock()
	e.mu.RUnlock()
	if !valid {
		return
	}
	requestCtx, cancel := context.WithDeadline(ctx, renew.deadline)
	defer cancel()
	req := udpGuardedRenewal{
		Generation: renew.generation, Scope: renew.node.Route.Scope, Epoch: renew.node.Route.Epoch,
		View: renew.version, Peer: renew.node.Route.Member, PairRevision: renew.revision,
	}
	var reply struct {
		Selected bool `json:"selected"`
	}
	if e.rpc(requestCtx, "POST", udpGuardedRenewPath, req, &reply) != nil || !reply.Selected {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.udp.mu.Lock()
	defer e.udp.mu.Unlock()
	now := time.Now()
	if renew.routeValidLocked(e, now) && renew.endpointValidLocked(e.udp, now) {
		renew.node.managedUDPLease = managedUDPLease{
			revision: renew.revision, generation: renew.generation, conn: renew.conn,
			until: start.Add(managedUDPSelectionWindow),
		}
	}
}
