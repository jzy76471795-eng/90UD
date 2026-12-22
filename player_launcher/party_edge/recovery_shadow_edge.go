package main

import (
	"context"
	"encoding/hex"
	"errors"
	"net/netip"
	"time"

	partypayload "90us.local/direct-party-payload"
	partywss "90us.local/direct-party-wss"
	"partyice"
)

const (
	shadowPath       = "/v1/edge/direct/rediscovery"
	shadowHeader     = "X-Relay-Direct-Recovery"
	shadowUDPProfile = "verified-retry-v2"
	shadowWSSProfile = "verified-retry-wss-v2"
)

type shadowStartupKey struct{}

type shadowRequest struct {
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
	ICE           *partyice.Signal `json:"ice,omitempty"`
	WSS           *pilotWSSOffer   `json:"wss,omitempty"`
}

type shadowReply struct {
	Prep       string      `json:"prep,omitempty"`
	Active     pilotReply  `json:"active"`
	Shadow     *pilotReply `json:"shadow,omitempty"`
	Phase      string      `json:"phase"`
	ReadyToken string      `json:"ready_token,omitempty"`
	ReadyForMS int64       `json:"ready_for_ms,omitempty"`
	readyUntil time.Time
}

func (e *edgeClient) activeShadowRelay(f pilotFence, now time.Time) (partyWireRoute, time.Time, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if !f.currentLocked(e, now) {
		return partyWireRoute{}, time.Time{}, false
	}
	route := f.node.partyWire
	live := route.mode == partyWireRelayWSS && !e.pilotWSSDown.Load() ||
		route.mode == partyWireRelayUDP && e.pilotLeaseAlive(now)
	return route, e.deadline, live && route.matchesLocked(e, f.node, now)
}

func (e *edgeClient) shadowCall(ctx context.Context, f pilotFence, relay partyWireRoute, req shadowRequest) (shadowReply, error) {
	at := time.Now()
	active, deadline, current := e.activeShadowRelay(f, at)
	if !current || relay.revision != active.revision || relay.mode != active.mode {
		return shadowReply{}, errPilotPrior
	}
	req.Peer, req.Scope, req.Epoch = f.node.Route.Member, f.node.Route.Scope, f.node.Route.Epoch
	req.View, req.Context, req.RelayRevision = f.view, f.context, relay.revision
	call, cancel := context.WithDeadline(ctx, minTime(deadline, at.Add(400*time.Millisecond)))
	defer cancel()
	var result shadowReply
	if err := e.rpc(call, "POST", shadowPath, req, &result); err != nil {
		return shadowReply{}, err
	}
	now := time.Now()
	active, _, current = e.activeShadowRelay(f, now)
	expectedMode := "relay"
	if relay.mode == partyWireRelayUDP {
		expectedMode = "relay_udp"
	}
	valid := func(view pilotReply) bool {
		return view.Peer == req.Peer && view.Scope == req.Scope && view.Epoch == req.Epoch &&
			view.ValidForMS > 0 && view.ValidForMS <= 6000 && at.Add(time.Duration(view.ValidForMS)*time.Millisecond).After(now)
	}
	if !current || relay.revision != active.revision || relay.mode != active.mode || call.Err() != nil ||
		result.Active.Revision != relay.revision || result.Active.Mode != expectedMode || !valid(result.Active) {
		return shadowReply{}, errPilotPrior
	}
	if result.Shadow == nil {
		if result.Phase != "relay" {
			return shadowReply{}, errPilotPrior
		}
		return result, nil
	}
	p := result.Shadow
	if (result.Phase != "probing" && result.Phase != "receive_ready_required" && result.Phase != "receive_ready") || p.Revision <= relay.revision ||
		!valid(*p) || (p.Mode != "probing" && p.Mode != "probing_wss") {
		return shadowReply{}, errPilotPrior
	}
	if p.LAN != nil || p.WAN != nil || p.Mode == "probing_wss" && (!e.directWSSLab || p.WSSBindingRevision != p.Revision) {
		return shadowReply{}, errPilotPrior
	}
	p.until = at.Add(time.Duration(p.ValidForMS) * time.Millisecond)
	if result.Phase != "probing" {
		var token [16]byte
		result.readyUntil = minTime(p.until, at.Add(time.Duration(result.ReadyForMS)*time.Millisecond))
		if !pilotMaterial(result.ReadyToken, token[:]) || result.ReadyForMS <= 0 ||
			result.ReadyForMS > 1500 || !result.readyUntil.After(now) {
			return shadowReply{}, errPilotPrior
		}
	}
	return result, nil
}

func (e *edgeClient) shadowWait(ctx context.Context, f pilotFence, relay partyWireRoute, start pilotReply,
	request shadowRequest, ready func(pilotReply) bool) (pilotReply, error) {
	retry := time.NewTicker(f.cadence(250 * time.Millisecond))
	defer retry.Stop()
	seen := request
	for ctx.Err() == nil {
		reply, err := e.shadowCall(ctx, f, relay, seen)
		if errors.Is(err, errPilotPrior) {
			return pilotReply{}, err
		}
		if err == nil {
			p := reply.Shadow
			if p == nil || p.Revision != start.Revision || p.Attempt != start.Attempt || p.Mode != start.Mode {
				return pilotReply{}, errPilotPrior
			}
			if ready(*p) {
				return *p, nil
			}
			// A successful offer is immutable in this attempt. Only status
			// polls are needed while we wait for the opposite side's offer.
			seen = shadowRequest{Action: "poll"}
		}
		select {
		case <-ctx.Done():
			return pilotReply{}, ctx.Err()
		case <-retry.C:
		}
	}
	return pilotReply{}, ctx.Err()
}

func (e *edgeClient) shadowReport(ctx context.Context, f pilotFence, relay partyWireRoute,
	start pilotReply, action, receipt string) (shadowReply, error) {
	period := f.cadence(125 * time.Millisecond)
	if action == "receive_ready" && cutProfile(e.shadowProfile) {
		period = 10 * time.Millisecond
	}
	timer := time.NewTicker(period)
	defer timer.Stop()
	q := shadowRequest{Action: action, Revision: start.Revision, Attempt: start.Attempt, Receipt: receipt}
	for ctx.Err() == nil {
		reply, err := e.shadowCall(ctx, f, relay, q)
		if errors.Is(err, errPilotPrior) {
			return shadowReply{}, err
		}
		if err == nil {
			if reply.Shadow == nil || reply.Shadow.Attempt != start.Attempt || reply.Shadow.Revision != start.Revision {
				return shadowReply{}, errPilotPrior
			}
			if reply.Phase == "receive_ready" || (action == "verified" && reply.Phase == "receive_ready_required") {
				return reply, nil
			}
			q = shadowRequest{Action: "poll"}
		}
		select {
		case <-ctx.Done():
			return shadowReply{}, ctx.Err()
		case <-timer.C:
		}
	}
	return shadowReply{}, ctx.Err()
}

// A restarted local worker cannot reset peer frame counters under the same
// one-use preparation grant, even if its signed route identity is unchanged.
func (e *edgeClient) takeShadowAttempt(attempt [16]byte, expires time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	for attempt, until := range e.shadowAttempts {
		if !until.After(now) {
			delete(e.shadowAttempts, attempt)
		}
	}
	if !expires.After(now) || len(e.shadowAttempts) >= 12 || e.shadowAttempts[attempt].After(now) {
		return false
	}
	if e.shadowAttempts == nil {
		e.shadowAttempts = make(map[[16]byte]time.Time)
	}
	e.shadowAttempts[attempt] = expires.Add(time.Second)
	return true
}

func (e *edgeClient) runRelayRecoveryShadow(ctx context.Context, f pilotFence) {
	if e.shadowProfile == "" || e.directLAN {
		return
	}
	clock := time.NewTimer(time.Second)
	defer clock.Stop()
	var lastAttempt string
	for {
		select {
		case <-ctx.Done():
			return
		case <-clock.C:
		}
		relay, _, ok := e.activeShadowRelay(f, time.Now())
		if !ok {
			clock.Reset(time.Second)
			continue
		}
		reply, err := e.shadowCall(ctx, f, relay, shadowRequest{Action: "poll"})
		if err != nil {
			clock.Reset(2 * time.Second)
			continue
		}
		if reply.Shadow == nil || reply.Shadow.Attempt == lastAttempt {
			clock.Reset(5 * time.Second)
			continue
		}
		start := *reply.Shadow
		var parsed [16]byte
		if !pilotMaterial(start.Attempt, parsed[:]) || !e.takeShadowAttempt(parsed, start.until) {
			clock.Reset(5 * time.Second)
			continue
		}
		lastAttempt = start.Attempt
		if start.Mode == "probing" && (e.shadowProfile == shadowUDPProfile || (e.shadowProfile == cutUDPProfile || e.shadowProfile == cutAutoProfile)) {
			e.runShadowUDP(ctx, f, relay, start)
		} else if start.Mode == "probing_wss" {
			e.runShadowWSS(ctx, f, relay, start)
		}
		clock.Reset(5 * time.Second)
	}
}

func (e *edgeClient) runShadowUDP(ctx context.Context, f pilotFence, relay partyWireRoute, start pilotReply) {
	negotiating, cancel := context.WithDeadline(ctx, start.until)
	defer cancel()
	var attempt [16]byte
	if !pilotMaterial(start.Attempt, attempt[:]) {
		return
	}
	role := partyice.Controlling
	if e.cfg.Grant.Member > f.node.Route.Member {
		role = partyice.Controlled
	}
	loopback := netip.AddrFrom4([4]byte{127, 0, 0, 1})
	endpoint, err := partyice.New(partyice.Config{
		Mode: partyice.Loopback, Role: role, Attempt: attempt, LocalMember: e.cfg.Grant.Member, RemoteMember: f.node.Route.Member,
		AllowRemoteIP: func(ip netip.Addr) bool { return ip == loopback },
	})
	if err != nil {
		return
	}
	defer endpoint.Close()
	local, err := endpoint.Gather(negotiating)
	if err != nil {
		return
	}
	allowed := local.Candidates[:0]
	for _, candidate := range local.Candidates {
		if candidate.Endpoint.Addr() == loopback {
			allowed = append(allowed, candidate)
		}
	}
	local.Candidates = allowed
	if local.Validate() != nil {
		return
	}
	describe := shadowRequest{Action: "offer", Revision: start.Revision, Attempt: start.Attempt, ICE: &local}
	material, err := e.shadowWait(negotiating, f, relay, start, describe, func(r pilotReply) bool {
		return r.Mode == "probing" && r.Attempt == start.Attempt && r.Revision == start.Revision &&
			r.ICE != nil && r.Key != "" && r.Receipt != ""
	})
	if err != nil {
		return
	}
	var key [32]byte
	var receipt [16]byte
	if !pilotMaterial(material.Key, key[:]) || !pilotMaterial(material.Receipt, receipt[:]) {
		return
	}
	socket, err := endpoint.Connect(negotiating, *material.ICE)
	if err != nil {
		return
	}
	defer socket.Close()
	challenge := partyUDPChallenge{attempt: attempt, key: key, revision: start.Revision,
		local: e.cfg.Grant.Member, peer: f.node.Route.Member, ownReceipt: receipt}
	proofCtx, stopProof := context.WithCancel(negotiating)
	proof := make(chan [16]byte, 1)
	proofDone := make(chan struct{})
	go func() { defer close(proofDone); _ = challenge.prove(proofCtx, socket, proof) }()
	defer func() { stopProof(); <-proofDone }()
	var otherReceipt [16]byte
	select {
	case <-negotiating.Done():
		return
	case <-proofDone:
		return
	case otherReceipt = <-proof:
	}
	authorization, err := e.shadowReport(negotiating, f, relay, start, "verified", hex.EncodeToString(otherReceipt[:]))
	if err != nil {
		return
	}
	stopProof()
	<-proofDone
	prep := key
	if (e.shadowProfile == cutUDPProfile || e.shadowProfile == cutAutoProfile) && (!pilotMaterial(authorization.Prep, prep[:]) || prep == key) {
		return
	}
	readyCodec, err := partypayload.New(prep, partypayload.Route{
		Local: e.cfg.Grant.Member, Peer: f.node.Route.Member, Scope: start.Scope, Epoch: start.Epoch, Revision: start.Revision,
	}, pilotMTU)
	if err != nil {
		return
	}
	defer readyCodec.Close()
	ready := &preparedShadowReceiver{fence: f, relay: relay, candidate: start, until: authorization.readyUntil, udp: readyCodec, udpSocket: socket}
	if !e.installShadowReceiver(ready) {
		return
	}
	defer e.clearShadowReceiver(ready)
	deadline, stop := context.WithDeadline(negotiating, ready.until)
	defer stop()
	e.runShadowUDPReceiveReady(deadline, ready, authorization.ReadyToken)
	if (e.shadowProfile == cutUDPProfile || e.shadowProfile == cutAutoProfile) && ready.confirmed.Load() {
		// The same socket can still contain preparation frames. Separate keys
		// prevent them from decoding as game data after the switch.
		game, err := partypayload.New(key, partypayload.Route{Local: e.cfg.Grant.Member, Peer: f.node.Route.Member, Scope: start.Scope, Epoch: start.Epoch, Revision: start.Revision}, pilotMTU)
		if err != nil {
			return
		}
		defer game.Close()
		challenge.ownReceipt = [16]byte{}
		e.cutAndServe(ctx, ready, material, game, newPartyUDPConsent(challenge))
	}
}

func (e *edgeClient) runShadowWSS(parent context.Context, f pilotFence, relay partyWireRoute, start pilotReply) {
	var attempt [16]byte
	if !e.directWSSLab || start.Mode != "probing_wss" || start.Revision != start.WSSBindingRevision ||
		!pilotMaterial(start.Attempt, attempt[:]) {
		return
	}
	ctx, cancel := context.WithDeadline(parent, start.until)
	defer cancel()
	identity, pin, err := partywss.NewIdentity()
	if err != nil {
		return
	}
	offer := pilotWSSOffer{Attempt: start.Attempt, Pin: hex.EncodeToString(pin[:])}
	describe := shadowRequest{Action: "offer", Revision: start.Revision, Attempt: start.Attempt, WSS: &offer}
	probe := shadowRequest{Action: "poll"}
	material, err := e.shadowWait(ctx, f, relay, start, describe, func(r pilotReply) bool {
		return r.Mode == "probing_wss" && r.Revision == start.Revision &&
			samePilotWSSAttempt(start, r) && r.WSS != nil && r.Key != ""
	})
	if err != nil {
		return
	}
	var secret [32]byte
	var peerPin partywss.Pin
	self, peer := e.cfg.Grant.Member, f.node.Route.Member
	if !pilotMaterial(material.Key, secret[:]) || !pilotMaterial(material.WSS.Pin, peerPin[:]) ||
		peerPin == pin || material.WSS.Attempt != start.Attempt ||
		(self < peer && material.WSS.Endpoint != "") {
		return
	}
	cfg := partywss.Config{
		Route: partywss.Route{Local: self, Peer: peer, Scope: start.Scope, Epoch: start.Epoch,
			Revision: start.WSSBindingRevision},
		PairSecret: secret, Identity: identity, PeerPin: peerPin,
	}
	var listener *partywss.Listener
	if self < peer {
		listener, err = partywss.Listen(cfg, "127.0.0.1:0")
		if err != nil {
			return
		}
		defer listener.Close()
		offer.Endpoint = listener.URL()[len("wss://") : len(listener.URL())-len("/direct-party-v1")]
	}
	waitRequest := probe
	if listener != nil {
		waitRequest = describe
	}
	provedMaterial, err := e.shadowWait(ctx, f, relay, start, waitRequest, func(r pilotReply) bool {
		if r.Mode != "probing_wss" || r.Revision != start.Revision || !samePilotWSSAttempt(start, r) ||
			r.WSS == nil || r.WSS.Attempt != start.Attempt || r.WSS.Pin != material.WSS.Pin ||
			r.Key != material.Key || r.Receipt == "" {
			return false
		}
		if listener != nil {
			return r.WSS.Endpoint == ""
		}
		_, approved := pilotWSSEndpoint(r.WSS.Endpoint)
		return approved
	})
	if err != nil {
		return
	}
	var ownReceipt [16]byte
	if !pilotMaterial(provedMaterial.Receipt, ownReceipt[:]) {
		return
	}
	var carrier *partywss.Conn
	if listener != nil {
		carrier, err = listener.Accept(ctx)
	} else {
		carrier, err = partywss.Dial(ctx, cfg, "wss://"+provedMaterial.WSS.Endpoint+"/direct-party-v1")
	}
	if err != nil {
		return
	}
	defer carrier.Close()
	if err := carrier.SendControl(provedMaterial.Receipt); err != nil {
		return
	}
	received, err := carrier.ReceiveControl(ctx)
	var peerReceipt [16]byte
	if err != nil || !pilotMaterial(received, peerReceipt[:]) || peerReceipt == ownReceipt {
		return
	}
	authorization, err := e.shadowReport(ctx, f, relay, start, "verified", received)
	if err != nil {
		return
	}
	ready := &preparedShadowReceiver{fence: f, relay: relay, candidate: start, until: authorization.readyUntil, wss: carrier}
	if !e.installShadowReceiver(ready) {
		return
	}
	defer e.clearShadowReceiver(ready)
	deadline, stop := context.WithDeadline(ctx, ready.until)
	defer stop()
	e.runShadowWSSReceiveReady(deadline, ready, authorization.ReadyToken)
	if (e.shadowProfile == cutWSSProfile || e.shadowProfile == cutAutoProfile) && ready.confirmed.Load() {
		e.cutAndServe(parent, ready, material, nil, nil)
	}
}
