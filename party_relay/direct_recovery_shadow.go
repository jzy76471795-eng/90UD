package main

import (
	"net/http"
	"partyrelay/directparty"
	"time"
)

const (
	directRecoveryPath       = "/v1/edge/direct/rediscovery"
	directRecoveryHeader     = "X-Relay-Direct-Recovery"
	directRecoveryProfile    = "verified-retry-v2"
	directRecoveryWSSProfile = "verified-retry-wss-v2"
	directRecoveryDeadline   = 6 * time.Second
	directRecoveryProofAge   = 1500 * time.Millisecond
	directRecoveryRetry      = 30 * time.Second
)

type directRecoveryRequest struct {
	Cut           *cutProof        `json:"cut,omitempty"`
	Peer          uint32           `json:"peer"`
	Scope         uint64           `json:"scope"`
	Epoch         uint64           `json:"epoch"`
	View          uint64           `json:"view"`
	Context       uint32           `json:"context"`
	RelayRevision uint64           `json:"relay_revision"`
	Revision      uint64           `json:"revision,omitempty"`
	Attempt       string           `json:"attempt,omitempty"`
	Action        string           `json:"action"`
	Receipt       string           `json:"receipt,omitempty"`
	ICE           *directICESignal `json:"ice,omitempty"`
	WSS           *directWSSOffer  `json:"wss,omitempty"`
}

type directRecoveryReply struct {
	Prep       string             `json:"prep,omitempty"`
	Active     directSignalReply  `json:"active"`
	Shadow     *directSignalReply `json:"shadow,omitempty"`
	Phase      string             `json:"phase"`
	ReadyToken string             `json:"ready_token,omitempty"`
	ReadyForMS int64              `json:"ready_for_ms,omitempty"`
}

func (q directRecoveryRequest) valid() bool {
	if q.Peer == 0 || q.Scope == 0 || q.Epoch == 0 || q.View == 0 || q.Context == 0 || q.RelayRevision == 0 ||
		(q.ICE != nil && q.WSS != nil) {
		return false
	}
	if (q.Action == "cut") != (q.Cut != nil) {
		return false
	}
	switch q.Action {
	case "cut":
		return q.Revision > q.RelayRevision && validShadowToken(q.Attempt) && q.Receipt == "" && q.ICE == nil && q.WSS == nil
	case "poll":
		return q.Revision == 0 && q.Attempt == "" && q.Receipt == "" && q.ICE == nil && q.WSS == nil
	case "offer":
		return q.Revision > q.RelayRevision && validShadowToken(q.Attempt) && q.Receipt == "" &&
			(q.ICE != nil || q.WSS != nil)
	case "verified", "receive_ready":
		return q.Revision > q.RelayRevision && validShadowToken(q.Attempt) && validShadowToken(q.Receipt) &&
			q.ICE == nil && q.WSS == nil
	case "abort":
		return q.Revision > q.RelayRevision && validShadowToken(q.Attempt) && q.Receipt == "" && q.ICE == nil && q.WSS == nil
	}
	return false
}

func validShadowToken(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, b := range s {
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return false
		}
	}
	return true
}

type directRecoveryState struct {
	abortedRevision uint64
	abortedAttempt  string
	cuts            [2]*cutProof
	prep            string
	// All fields are serialized by the managed pair write fence.
	auth       uint64
	actors     [2]directActor
	workers    [2]directparty.RecoveryWorker
	active     directparty.View
	model      *directparty.Rediscovery
	trial      directparty.Trial
	exchange   directSignalingPair
	verified   [2]time.Time
	readyToken [2]string
	ready      [2]bool
}

func (v *service) directRecoveryHTTP(w http.ResponseWriter, r *http.Request, s *relaySession, body []byte) {
	if !v.directRecoveryShadow.Load() || s.directRecovery == "" || len(r.Header.Values(directRecoveryHeader)) != 1 || r.Header.Get(directRecoveryHeader) != s.directRecovery {
		response(w, http.StatusNotFound, map[string]any{"error": "unknown edge request"})
		return
	}
	if r.ProtoMajor != 2 || r.TLS == nil || r.TLS.NegotiatedProtocol != "h2" {
		response(w, http.StatusMisdirectedRequest, map[string]any{"error": "shadow signaling requires HTTP/2"})
		return
	}
	if ip := directTransportIP(r.RemoteAddr); !ip.IsValid() || ip != s.directIngress {
		response(w, http.StatusUnauthorized, map[string]any{"error": "invalid signaling connection"})
		return
	}
	now := time.Now()
	s.directRecoveryMu.Lock()
	burst := 12.0
	if v.directCutEnabled && cutProfile(s.directRecovery) {
		burst = 20
	}
	allowed := s.directRecoveryRate.take(now, 12, burst)
	s.directRecoveryMu.Unlock()
	if !allowed {
		response(w, http.StatusTooManyRequests, map[string]any{"error": "shadow signaling rate exceeded"})
		return
	}
	var q directRecoveryRequest
	if r.Method != http.MethodPost || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		strictJSON(body, &q) != nil || !q.valid() {
		response(w, http.StatusBadRequest, map[string]any{"error": "invalid shadow signaling request"})
		return
	}
	result, ok := v.exchangeDirectRecovery(s, q, now)
	if !ok {
		response(w, http.StatusConflict, map[string]any{"error": "shadow signaling state unavailable"})
		return
	}
	w.Header().Set(directRecoveryHeader, s.directRecovery)
	response(w, http.StatusOK, result)
}

// Neither a WAN pair nor exact LAN authorization permits a loopback trial.
// Same ingress is only an eligibility check. Each direction must still prove
// its ephemeral authenticated loopback path independently.
func (v *service) sameHostRetry(a, b *relaySession) bool {
	return v.directRecoveryShadow.Load() && a != nil && b != nil && a.directRecovery != "" &&
		(v.directCutEnabled && cutProfile(a.directRecovery) || a.directRecovery == directRecoveryProfile || a.directRecovery == directRecoveryWSSProfile) &&
		a.directRecovery == b.directRecovery && !a.directLAN && !b.directLAN && !a.directWAN && !b.directWAN && !a.autoPeer && !b.autoPeer && a.directWire && b.directWire &&
		a.directIngress.IsValid() && a.directIngress == b.directIngress && !wantPublic(a, b) &&
		a.directSource == directWSSLoopback && b.directSource == directWSSLoopback
}

func (v *service) exchangeDirectRecovery(s *relaySession, q directRecoveryRequest, now time.Time) (directRecoveryReply, bool) {
	reg := v.registry
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	a := reg.authority
	a.mu.RLock()
	defer a.mu.RUnlock()
	me := s.grant.Member
	peer := reg.byID[q.Peer]
	h := Header{Source: me, Target: q.Peer, Scope: q.Scope, Epoch: q.Epoch}
	if me == q.Peer || reg.byID[me] != s || s.grant.Boot != reg.boot || q.View != reg.view || !a.permitsLocked(h, now) ||
		peer == nil || peer.grant.Boot != reg.boot || !v.sameHostRetry(s, peer) ||
		!directNativePresented(s, q.View, now) || !directNativePresented(peer, q.View, now) ||
		s.report.Native.Context != q.Context {
		return directRecoveryReply{}, false
	}
	lab := v.directParty
	pair := directparty.Pair{Low: min(me, q.Peer), High: max(me, q.Peer)}
	teamID := directparty.Team{Scope: q.Scope, Epoch: q.Epoch}
	lab.mu.Lock()
	defer lab.mu.Unlock()
	team := lab.teams[teamID]
	if team == nil || !sameDirectRoster(teamID, team.roster, a.members) {
		return directRecoveryReply{}, false
	}
	wire := team.wire[pair]
	if wire == nil {
		return directRecoveryReply{}, false
	}
	wire.mu.Lock()
	defer wire.mu.Unlock()
	active, ok := team.coordinator.Current(pair, now)
	if !wire.owned || !ok || active.Revision != q.RelayRevision {
		return directRecoveryReply{}, false
	}
	switch active.Mode {
	case directparty.Relay:
		if !s.connected.Load() || !peer.connected.Load() {
			return directRecoveryReply{}, false
		}
	case directparty.RelayUDP:
		if !v.managedUDPSessionsAlive(s, peer, now) ||
			s.udp.managedDestination(now, wire.selectionFor(pair, me), active.Revision) == nil ||
			peer.udp.managedDestination(now, wire.selectionFor(pair, q.Peer), active.Revision) == nil {
			return directRecoveryReply{}, false
		}
	default:
		return directRecoveryReply{}, false
	}

	var actors [2]directActor
	var workers [2]directparty.RecoveryWorker
	side := 0
	if me == pair.High {
		side = 1
	}
	for member, session := range [2]*relaySession{s, peer} {
		index := side ^ member
		actors[index] = directCapture(session)
		workers[index] = directparty.RecoveryWorker{Member: session.grant.Member, Actor: session.owner.Actor,
			Session: session.grant.Session, Context: session.report.Native.Context, RelayRecovery: true,
			UDP: session.directRecovery == directRecoveryProfile || session.directRecovery == cutUDPProfile || session.directRecovery == cutAutoProfile, WSS: (session.directRecovery == directRecoveryWSSProfile || session.directRecovery == cutWSSProfile || session.directRecovery == cutAutoProfile) && lab.negotiatedWSS(session)}
	}
	state := wire.recoveryShadow
	if state == nil || state.active != active || state.auth != q.View || state.actors != actors || state.workers != workers {
		if q.Action != "poll" {
			return directRecoveryReply{}, false
		}
		model, err := directparty.NewRediscovery(teamID, workers[:], directparty.RecoveryTiming{
			Attempt: directRecoveryDeadline, ProofAge: directRecoveryProofAge,
			Drain: 150 * time.Millisecond, Retry: directRecoveryRetry, Lease: directConsentLease})
		if err != nil {
			return directRecoveryReply{}, false
		}
		state = &directRecoveryState{auth: q.View, actors: actors, workers: workers, active: active, model: model}
		wire.recoveryShadow = state
	}
	if !state.model.BindRelay(active, q.View, a.expires, now) {
		return directRecoveryReply{}, false
	}
	result := directRecoveryReply{Active: newDirectSignalReply(q.Peer, active, a.expires, now), Phase: "relay"}
	if cutProfile(s.directRecovery) && q.Action == "abort" && q.Revision != 0 && q.Revision == state.abortedRevision && q.Attempt == state.abortedAttempt {
		return result, true
	}
	if state.trial.Revision == 0 || !now.Before(state.trial.Deadline) {
		if q.Action != "poll" {
			return directRecoveryReply{}, false
		}
		state.clearMaterials()
		trial, ok := state.model.OfferReserved(pair, now, func(minimum uint64) (uint64, bool) {
			return team.coordinator.ReserveRecoveryRevision(active, minimum, now)
		})
		if !ok {
			return result, true
		}
		state.trial = trial
		v.directRetryStarted.Add(1)
		if trial.Target == directparty.DirectWSS {
			state.exchange.beginWSS(trial.Revision)
		} else {
			state.exchange.attempt = randomHex(16)
		}
	}
	trial := state.trial
	shadowMode, attempt := directparty.Probing, state.exchange.attempt
	if trial.Target == directparty.DirectWSS {
		shadowMode, attempt = directparty.ProbingWSS, state.exchange.wss.attempt
	}
	if q.Action != "poll" && (q.Revision != trial.Revision || q.Attempt != attempt) {
		return directRecoveryReply{}, false
	}
	shadow := directparty.View{Team: teamID, Pair: pair, Mode: shadowMode, Revision: trial.Revision, Expires: trial.Deadline}
	switch q.Action {
	case "offer":
		offer := directSignalRequest{Peer: q.Peer, Scope: q.Scope, Epoch: q.Epoch,
			Action: "probe", Revision: q.Revision, ICE: q.ICE, WSS: q.WSS}
		if shadowMode == directparty.ProbingWSS {
			if q.WSS == nil || !state.exchange.wss.register(offer, side, shadow) {
				return directRecoveryReply{}, false
			}
		} else if q.ICE == nil || !state.exchange.recordProbe(offer, me, side, s.directSource, shadow) {
			return directRecoveryReply{}, false
		}
	case "verified":
		peerReceipt := state.exchange.probe[1-side]
		if shadowMode == directparty.ProbingWSS {
			peerReceipt = state.exchange.wss.probe[1-side]
		}
		// The opposite side's token is never returned by this client's
		// signed HTTP poll. The authenticated peer carrier conveys it.
		if !directReceiptMatches(peerReceipt, q.Receipt) {
			return directRecoveryReply{}, false
		}
		// A freshly signed retry after a lost response is idempotent. It
		// cannot refresh the already accepted peer challenge or its lifetime.
		if state.verified[side].IsZero() {
			if !state.model.Verified(trial, workers[side], now, now) {
				return directRecoveryReply{}, false
			}
			state.verified[side] = now
		}
	case "receive_ready":
		if !state.proofsFresh(now) || !directReceiptMatches(state.readyToken[1-side], q.Receipt) {
			return directRecoveryReply{}, false
		}
		if !state.ready[side] && state.ready[1-side] {
			v.directRetryReady.Add(1)
		}
		if cutProfile(s.directRecovery) && !state.model.Armed(trial, workers[side], now) {
			return directRecoveryReply{}, false
		}
		state.ready[side] = true
	case "cut":
		if !v.directCutEnabled || !cutProfile(s.directRecovery) || q.Cut == nil {
			return directRecoveryReply{}, false
		}
		switched, ok := state.cutover(team, side, *q.Cut, now)
		if !ok {
			return directRecoveryReply{}, false
		}
		if switched {
			v.directCutCount.Add(1)
			result.Phase = "committed"
			wire.recoveryShadow = nil
		} else {
			result.Phase = "draining"
		}
		return result, true
	case "abort":
		if !state.model.Abort(trial, workers[side], now) {
			return directRecoveryReply{}, false
		}
		state.abortedRevision, state.abortedAttempt = q.Revision, q.Attempt
		state.trial = directparty.Trial{}
		state.clearMaterials()
		return result, true
	}

	material := newDirectSignalReply(q.Peer, shadow, a.expires, now)
	if shadowMode == directparty.ProbingWSS {
		state.exchange.wss.present(&material, shadowMode, side, q.Action == "poll", now)
	} else {
		state.exchange.presentation(&material, shadowMode, side, q.Action == "poll", now)
	}
	result.Shadow, result.Phase = &material, "probing"
	if state.proofsFresh(now) {
		if state.readyToken[0] == "" {
			state.readyToken = [2]string{randomHex(16), randomHex(16)}
		}
		if trial.Target == directparty.Direct && (s.directRecovery == cutUDPProfile || s.directRecovery == cutAutoProfile) {
			if state.prep == "" {
				state.prep = randomHex(32)
			}
			result.Prep = state.prep
		}
		result.Phase = "receive_ready_required"
		result.ReadyToken = state.readyToken[side]
		result.ReadyForMS = max(0, minTimeShadow(state.verified[0], state.verified[1]).Add(directRecoveryProofAge).Sub(now).Milliseconds())
		if state.ready[0] && state.ready[1] {
			result.Phase = "receive_ready"
		}
	}
	// The only ready certificate is ephemeral. This profile cannot freeze,
	// waive drains or publish the candidate as active game media.
	return result, true
}

func (s *directRecoveryState) clearMaterials() {
	s.cuts = [2]*cutProof{}
	s.prep = ""
	s.exchange = directSignalingPair{}
	s.verified = [2]time.Time{}
	s.readyToken = [2]string{}
	s.ready = [2]bool{}
}

func (s *directRecoveryState) proofsFresh(now time.Time) bool {
	return !s.verified[0].IsZero() && !s.verified[1].IsZero() &&
		now.Sub(s.verified[0]) < directRecoveryProofAge && now.Sub(s.verified[1]) < directRecoveryProofAge
}

func minTimeShadow(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
