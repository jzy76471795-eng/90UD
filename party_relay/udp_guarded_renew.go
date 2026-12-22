package main

import (
	"encoding/hex"
	"net"
	"net/http"
	"time"

	"partyrelay/directparty"
)

const udpGuardedRenewPath = "/v1/edge/udp/renew"
const udpGuardedRenewHeader = "X-Relay-UDP-Guarded-Renew"
const udpGuardedRenewPolicy = "bound-v1"

type udpGuardedRenewRequest struct {
	Generation   string `json:"generation"`
	Scope        uint64 `json:"scope"`
	Epoch        uint64 `json:"epoch"`
	Revision     uint64 `json:"revision,omitempty"`
	View         uint64 `json:"view"`
	Peer         uint32 `json:"peer,omitempty"`
	PairRevision uint64 `json:"pair_revision,omitempty"`
}

func (q udpGuardedRenewRequest) valid() bool {
	generation, err := hex.DecodeString(q.Generation)
	if err != nil || len(generation) != 16 || hex.EncodeToString(generation) != q.Generation ||
		q.Scope == 0 || q.Epoch == 0 || q.View == 0 {
		return false
	}
	if q.Peer != 0 {
		return q.PairRevision != 0 && q.Revision == 0
	}
	return q.Revision != 0 && q.PairRevision == 0
}

func (v *service) guardedUDPRenewHTTP(w http.ResponseWriter, req *http.Request, s *relaySession, body []byte) {
	var renewal udpGuardedRenewRequest
	if req.Method != http.MethodPost || req.URL.ForceQuery ||
		req.Header.Get(udpGuardedRenewHeader) != udpGuardedRenewPolicy ||
		strictJSON(body, &renewal) != nil || !renewal.valid() {
		response(w, http.StatusBadRequest, map[string]any{"error": "invalid bounded UDP renewal"})
		return
	}
	if renewal.Peer == 0 && (req.Header.Get(steadyUDPProbeHeader) != steadyUDPProbePolicy ||
		req.Header.Get(udpBudgetHeader) != udpBudgetPolicy) {
		response(w, http.StatusBadRequest, map[string]any{"error": "invalid bounded UDP renewal"})
		return
	}
	if !v.guardedUDPRenew(s, renewal, time.Now()) {
		response(w, http.StatusConflict, map[string]any{"error": "UDP path or proof changed"})
		return
	}
	w.Header().Set(udpGuardedRenewHeader, udpGuardedRenewPolicy)
	response(w, http.StatusOK, map[string]any{"selected": true})
}

func (v *service) guardedUDPRenew(s *relaySession, request udpGuardedRenewRequest, received time.Time) bool {
	reg := v.registry
	// Route publication updates signed authority and the advertised view in
	// one mutation transaction. Do not authorize against a mixed snapshot.
	// The GET /state response and its delivery do not hold this lock.
	reg.mutation.Lock()
	defer reg.mutation.Unlock()
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	if v.udp == nil || s.udp == nil || reg.view != request.View || reg.byID[s.grant.Member] != s ||
		!s.edgeControlAlive(time.Now()) {
		return false
	}
	if request.Peer != 0 {
		return v.renewManagedUDPSelection(s, request)
	}
	return v.updateUDPSelection(s, received, request.Generation, true, true, true, &request)
}

// The registry, authority, existing fixed path and endpoint locks are held.
// This request only refreshes the already proven, unexpired UDP selection.
func currentGuardedUDPPath(a *Authority, s *relaySession, request udpGuardedRenewRequest, now time.Time) bool {
	path, udp := &s.path, s.udp
	member := a.members[s.grant.Member]
	return !s.closed.Load() && s.connected.Load() && a.establishedUDPBudget &&
		s.extendedUDPCapable.Load() && member.Active &&
		member.Scope == request.Scope && member.Epoch == request.Epoch &&
		a.pending[s.grant.Member].ID == 0 && now.Before(a.expires) && now.Sub(a.heartbeat) < 3*time.Second &&
		path.view.Scope == request.Scope && path.view.Epoch == request.Epoch &&
		path.view.Revision == request.Revision && path.view.Mode == "udp" && !path.view.Failed &&
		udp.budgetScope == request.Scope && udp.budgetEpoch == request.Epoch &&
		udp.proofFresh(now) && path.endpoint == udp.endpoint.String() && udp.extendedSelectionFresh(now)
}

type managedUDPSelection struct {
	generation string
	revision   uint64
	fence      uint64
	until      time.Time
}

// Withdrawing the session endpoint also withdraws its scoped selections.
// The ordinary selection is retained for 1.5.30 peers and initial handoff.
func (u *sessionUDP) managedSelectionFresh(now time.Time, selection managedUDPSelection, revision uint64) bool {
	return u.proofFresh(now) && u.selected &&
		(u.selectionFresh(now) && (!u.relaxedSelection ||
			(now.Sub(u.probes[512]) < udpLegacyProofAge && now.Sub(u.probes[udpLargeProbeSize]) < udpLegacyProofAge)) ||
			(selection.generation == u.generation && selection.revision == revision &&
				selection.fence == u.selectionFence && now.Before(selection.until)))
}

func (u *sessionUDP) managedDestination(now time.Time, selection managedUDPSelection, revision uint64) *net.UDPAddr {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.managedSelectionFresh(now, selection, revision) {
		return nil
	}
	addr := *u.endpoint
	return &addr
}

func (p *managedRelayPair) selectionFor(pair directparty.Pair, member uint32) managedUDPSelection {
	if member == pair.Low {
		return p.selection[0]
	}
	return p.selection[1]
}

// Called with the registry and publication transaction locks. A managed
// renewal has no write effect on the session selection or the other side.
func (v *service) renewManagedUDPSelection(s *relaySession, q udpGuardedRenewRequest) bool {
	reg := v.registry
	a := reg.authority
	a.mu.RLock()
	defer a.mu.RUnlock()
	lab, peer := v.directParty, reg.byID[q.Peer]
	now := time.Now()
	header := Header{Source: s.grant.Member, Target: q.Peer, Scope: q.Scope, Epoch: q.Epoch}
	if lab == nil || peer == nil || !a.permitsLocked(header, now) ||
		!directNativePresented(s, q.View, now) || !directNativePresented(peer, q.View, now) ||
		!v.managedUDPSessionsAlive(s, peer, now) {
		return false
	}
	teamID := directparty.Team{Scope: q.Scope, Epoch: q.Epoch}
	pair := directparty.Pair{Low: min(header.Source, header.Target), High: max(header.Source, header.Target)}
	team, state := lab.managedPair(teamID, pair)
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	u := s.udp
	u.mu.Lock()
	defer u.mu.Unlock()
	now = time.Now()
	decision, known := team.coordinator.Current(pair, now)
	if !state.owned || !known || decision.Mode != directparty.RelayUDP ||
		decision.Revision != q.PairRevision || !a.permitsLocked(header, now) ||
		!v.managedUDPSessionsAlive(s, peer, now) || q.Generation != u.generation ||
		now.Sub(u.probes[64]) >= udpLegacyProofAge || now.Sub(u.probes[512]) >= udpLegacyProofAge ||
		now.Sub(u.probes[udpLargeProbeSize]) >= udpLegacyProofAge ||
		!u.managedSelectionFresh(now, state.selectionFor(pair, header.Source), q.PairRevision) {
		return false
	}
	side := 0
	if header.Source == pair.High {
		side = 1
	}
	state.selection[side] = managedUDPSelection{
		generation: q.Generation, revision: q.PairRevision, fence: u.selectionFence, until: now.Add(time.Second),
	}
	return true
}
