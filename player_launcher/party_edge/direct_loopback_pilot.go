package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	partypayload "90us.local/direct-party-payload"
	"partyice"
)

const (
	pilotSignalPath          = "/v1/edge/direct/signal"
	pilotSignalHeader        = "X-Relay-Direct-Party"
	pilotSignalProfile       = "pair-v1"
	pilotCompactStateHeader  = "X-Relay-Direct-State"
	pilotCompactStateProfile = "active-v1"
	pilotCadence             = 100 * time.Millisecond
	pilotMTU                 = 1200
)

type pilotContextKey struct{}

// Only a local indication is emitted. Do not export the roster, member or epoch.
// A changed view alone is not evidence that the old roster was superseded.
type exhaustedNoticeKey struct{}
type exhaustedNotice struct {
	mu           sync.Mutex
	scope, epoch uint64
}

func (z *exhaustedNotice) replaced(e *edgeClient, now time.Time) bool {
	if z.scope == 0 || z.epoch == 0 {
		return false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	t := e.remote.Transport
	if !e.cfg.peerOnly || len(e.nodes) < 1 || len(e.nodes) > 3 || t.Scope == 0 || t.Epoch == 0 ||
		(t.Scope == z.scope && t.Epoch == z.epoch) {
		return false
	}
	for _, n := range e.nodes {
		if n == nil {
			return false
		}
		r := n.partyWire
		if r.pilot == nil || r.out == nil || r.pilot.node != n || (r.mode != partyWireDirectUDP && r.mode != partyWireDirectWSS) ||
			!r.matchesLocked(e, n, now) {
			return false
		}
	}
	return true
}

func (z *exhaustedNotice) retire(ctx context.Context, e *edgeClient, emit func()) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if ctx.Err() != nil || !z.replaced(e, time.Now()) {
		return
	}
	z.scope, z.epoch = 0, 0
	emit()
}

type pilotRequest struct {
	OpeningCompared bool             `json:"opening_compared,omitempty"`
	Score           *pilotWSSOffer   `json:"opening_offer,omitempty"`
	RankMap         string           `json:"rank_map,omitempty"`
	Grade           *rankResult      `json:"grade,omitempty"`
	RoomPhase       uint64           `json:"room_phase,omitempty"`
	Check6          string           `json:"check6,omitempty"`
	TrialOf         uint64           `json:"trial_of,omitempty"`
	MapReceipt      string           `json:"map_receipt,omitempty"`
	KnownAttempt    string           `json:"known_attempt,omitempty"`
	Peer            uint32           `json:"peer"`
	Scope           uint64           `json:"scope"`
	Epoch           uint64           `json:"epoch"`
	View            uint64           `json:"view"`
	Context         uint32           `json:"context"`
	Action          string           `json:"action"`
	Revision        uint64           `json:"revision,omitempty"`
	Receipt         string           `json:"receipt,omitempty"`
	ICE             *partyice.Signal `json:"ice,omitempty"`
	WSS             *pilotWSSOffer   `json:"wss,omitempty"`
}

type pilotReply struct {
	fromActiveUDP      bool
	retiredFallback    bool
	FightPair          bool   `json:"fight_pair,omitempty"`
	ACKWindow          uint64 `json:"ack_window,omitempty"`
	RoomSource         bool   `json:"room_source,omitempty"`
	openingCompared    bool
	Opening            *openingOffer `json:"opening,omitempty"`
	MediaBits          uint8         `json:"m,omitempty"`
	Rank               *rankOffer    `json:"rank,omitempty"`
	PeerUDPReference   bool          `json:"peer_udp_reference,omitempty"`
	RoomPack           uint64        `json:"room_pack,omitempty"`
	TrialQuality       bool          `json:"trial_quality,omitempty"`
	PeerReference      bool          `json:"peer_reference,omitempty"`
	Prepare4           string        `json:"prepare4,omitempty"`
	RoomPhase          uint64        `json:"room_phase,omitempty"`
	PeerCompact        bool          `json:"peer_compact,omitempty"`
	Check6             *peer6Offer   `json:"check6,omitempty"`
	Chosen6            bool          `json:"chosen6,omitempty"`
	PeerMedia          string        `json:"peer_media,omitempty"`
	PeerBatch          bool          `json:"peer_batch,omitempty"`
	batchUntil         time.Time
	TownReady          bool                  `json:"town_ready,omitempty"`
	Internet           *partyice.PeerTCP     `json:"internet,omitempty"`
	RetryAllowed       bool                  `json:"retry,omitempty"`
	WAN                *partyice.PublicOffer `json:"wan,omitempty"`
	MaterialsUnchanged bool                  `json:"materials_unchanged,omitempty"`
	Peer               uint32                `json:"peer"`
	Scope              uint64                `json:"scope"`
	Epoch              uint64                `json:"epoch"`
	Revision           uint64                `json:"revision"`
	Mode               string                `json:"mode"`
	OrderedReliable    bool                  `json:"ordered_reliable,omitempty"`
	ValidForMS         int64                 `json:"valid_for_ms"`
	Attempt            string                `json:"attempt,omitempty"`
	ICE                *partyice.Signal      `json:"ice,omitempty"`
	Key                string                `json:"key,omitempty"`
	Receipt            string                `json:"receipt,omitempty"`
	PairWire           string                `json:"pair_wire,omitempty"`
	WSS                *pilotWSSOffer        `json:"wss,omitempty"`
	WSSBindingRevision uint64                `json:"wss_binding_revision,omitempty"`
	LAN                *partyice.LANPair     `json:"lan,omitempty"`
	until              time.Time
}

type pilotFence struct {
	recovering      bool
	node            *edgeRoute
	view            uint64
	context, socket uint32
	routes          int
}

func (f pilotFence) sameBindingLocked(e *edgeClient) bool {
	n := f.node
	return n != nil && e.nodes[n.Route.Member] == n && len(e.nodes) == f.routes &&
		e.remote.Transport.Scope == n.Route.Scope && e.remote.Transport.Epoch == n.Route.Epoch &&
		e.remote.Version == f.view && n.Context == f.context && e.native.Context == f.context &&
		e.native.Socket == f.socket && e.native.Port == n.NativePort && e.native.Actor == n.Actor
}

func (f pilotFence) currentLocked(e *edgeClient, now time.Time) bool {
	return f.sameBindingLocked(e) && !e.pathFailed && e.remote.Active && !e.remote.Transport.Failed &&
		e.published == f.view && e.native.Installed == f.view && now.Before(e.deadline)
}

func (f pilotFence) cadence(single time.Duration) time.Duration {
	if f.routes >= 2 {
		return 500 * time.Millisecond
	}
	return single
}

func (e *edgeClient) pilotSnapshots() map[uint32]pilotFence {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if len(e.nodes) < 1 || len(e.nodes) > 3 {
		return nil
	}
	current := make(map[uint32]pilotFence, len(e.nodes))
	for id, node := range e.nodes {
		f := pilotFence{node: node, view: e.remote.Version, context: e.native.Context, socket: e.native.Socket, routes: len(e.nodes)}
		if f.view != 0 && f.context != 0 && f.socket != 0 && f.socket != ^uint32(0) && f.sameBindingLocked(e) {
			current[id] = f
		}
	}
	return current
}

func (e *edgeClient) startDirectPilot(parent context.Context) func() {
	if !e.directPilot && !e.cfg.peerOnly {
		return func() {}
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.superviseDirectPilot(ctx)
	}()
	return func() { cancel(); <-done }
}

func (e *edgeClient) superviseDirectPilot(ctx context.Context) {
	ticker := time.NewTicker(pilotCadence)
	defer ticker.Stop()
	e.supervisePilotWorkers(ctx, ticker.C, e.runDirectPilot)
}

func (e *edgeClient) supervisePilotWorkers(ctx context.Context, ticks <-chan time.Time, run func(context.Context, pilotFence)) {
	// A roster change cancels old workers asynchronously. Wait for cleanup,
	// then resnapshot the current roster instead of sleeping another tick.
	// Coalesce notifications; they never carry authority or a cached route.
	retired := make(chan struct{}, 1)
	wakeOnRetire := e.cfg.peerOnly
	var notices exhaustedNotice
	if wakeOnRetire {
		ctx = context.WithValue(ctx, exhaustedNoticeKey{}, &notices)
	}
	type attempt struct {
		fence    pilotFence
		stop     context.CancelFunc
		done     chan struct{}
		stopping bool
	}
	workers := make(map[uint32]attempt, 3)
	defer func() {
		for _, worker := range workers {
			worker.stop()
		}
		for _, worker := range workers {
			<-worker.done
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		case <-retired:
		}
		if ctx.Err() != nil {
			return
		}
		if wakeOnRetire {
			notices.retire(ctx, e, func() { fmt.Fprintln(os.Stderr, "edge path code=peer_exhausted_retired") })
		}
		current := e.pilotSnapshots()
		for peer, worker := range workers {
			if !worker.stopping && current[peer] == worker.fence {
				continue
			}
			if !worker.stopping {
				worker.stopping = true
				workers[peer] = worker
				worker.stop()
			}
			select {
			case <-worker.done:
				delete(workers, peer)
			default:
			}
		}
		if len(current) == 0 {
			continue
		}
		for _, peer := range e.quality.order(current, func(id uint32) bool { _, present := workers[id]; return present }, time.Now()) {
			f := current[peer]
			worker, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			workers[peer] = attempt{fence: f, stop: cancel, done: done}
			go func() {
				run(worker, f)
				close(done)
				if wakeOnRetire && worker.Err() != nil {
					select {
					case retired <- struct{}{}:
					default:
					}
				}
			}()
		}
	}
}

// Only an already validated reply for this exact peer can retire a
// fallback. A conflict or transport error alone carries no such evidence.
var errRetiredFallback = errors.New("newer route observed")

func (e *edgeClient) retiredAfterRenew(active, next pilotReply, err error) bool {
	if !skipRetiredFallback || !e.cfg.peerOnly || !e.peerRecovery ||
		active.Peer == 0 || active.Peer != next.Peer || active.Scope == 0 || active.Scope != next.Scope ||
		active.Epoch == 0 || active.Epoch != next.Epoch || active.Revision == 0 || next.Revision <= active.Revision {
		return false
	}
	switch active.Mode {
	case "direct":
		return err == nil && next.Mode == "probing_wss" && e.directWSSLab
	case "direct_wss":
		return err == errPeerTerminal && next.Mode == "unavailable"
	}
	return false
}
func (r pilotReply) canRequestFallback() bool {
	return r.Revision != 0 && !(skipRetiredFallback && r.retiredFallback)
}

var errPeerTerminal = errors.New("peer-only route unavailable")

func peerTerminal(mode string) bool {
	switch mode {
	case "unavailable", "incompatible", "legacy", "legacy-relay", "relay", "relay_udp":
		return true
	}
	return false
}
func (e *edgeClient) peerNotice(ctx context.Context, f pilotFence, mode string) {
	if !e.cfg.peerOnly || ctx.Err() != nil {
		return
	}
	var pending *exhaustedNotice
	if mode == "retry_exhausted" {
		pending, _ = ctx.Value(exhaustedNoticeKey{}).(*exhaustedNotice)
		if pending != nil {
			pending.mu.Lock()
			defer pending.mu.Unlock()
		}
	}
	e.mu.RLock()
	live := f.sameBindingLocked(e) && e.remote.Active && ctx.Err() == nil
	if live && pending != nil {
		pending.scope, pending.epoch = f.node.Route.Scope, f.node.Route.Epoch
	}
	e.mu.RUnlock()
	if !live {
		return
	}
	if mode == "incompatible" {
		fmt.Fprintln(os.Stderr, "edge path code=peer_version_mismatch")
	} else if mode == "recovered" {
		fmt.Fprintln(os.Stderr, "edge path code=peer_recovered")
	} else if mode == "retry_exhausted" {
		fmt.Fprintln(os.Stderr, "edge path code=peer_retry_exhausted")
	} else if e.peerRecovery && mode != "unavailable_final" {
		fmt.Fprintln(os.Stderr, "edge path code=peer_reconnecting")
	} else {
		fmt.Fprintln(os.Stderr, "edge path code=peer_unavailable")
	}
}

var errPilotPrior = errors.New("direct pilot authority changed")
var errPilotLeasePending = errors.New("direct pilot authority lease pending")

// Bound simultaneous negotiation bursts across all peers on a single edge.
// Never hold the route lock while waiting or spend a slot past cancellation.
func (e *edgeClient) waitPeerSignal(ctx context.Context) error {
	const interval = 90 * time.Millisecond
	e.peerBudgetMu.Lock()
	now := time.Now()
	slot := e.peerNext
	if floor := now.Add(-5 * interval); slot.Before(floor) {
		slot = floor
	}
	e.peerNext = slot.Add(interval)
	// A last-chance refresh can borrow one reserved slot. Charge it to
	// the same queue, so this never raises the sustained request rate.
	if expiry, ok := ctx.Value(renewBefore{}).(time.Time); ok && slot.After(now) && expediteRenewal(now, expiry, e.peerExpeditedAt) {
		slot = now
		e.peerExpeditedAt = now
	}
	e.peerBudgetMu.Unlock()
	if !slot.After(now) {
		return ctx.Err()
	}
	timer := time.NewTimer(time.Until(slot))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}
func (e *edgeClient) pilotCall(ctx context.Context, f pilotFence, req pilotRequest) (pilotReply, error) {
	if e.cfg.peerOnly && f.routes > 1 {
		if err := e.waitPeerSignal(ctx); err != nil {
			return pilotReply{}, err
		}
	}
	e.mu.RLock()
	at := time.Now()
	same := f.sameBindingLocked(e)
	valid := f.currentLocked(e, at)
	deadline := e.deadline
	e.mu.RUnlock()
	if !same {
		return pilotReply{}, errPilotPrior
	}
	if !valid {
		return pilotReply{}, errPilotLeasePending
	}
	req.TrialOf, _ = ctx.Value(udpTrialKey{}).(uint64)
	if req.TrialOf != 0 {
		req.RoomPhase, _ = ctx.Value(roomPhaseKey{}).(uint64)
	}
	if req.RoomPhase != 0 && !e.roomSwitch {
		return pilotReply{}, errPilotPrior
	}
	req.Peer, req.Scope, req.Epoch = f.node.Route.Member, f.node.Route.Scope, f.node.Route.Epoch
	req.View, req.Context = f.view, f.context
	rpcBudget := 400 * time.Millisecond
	if e.cfg.peerOnly && req.Action == "installed" && req.TrialOf == 0 {
		rpcBudget = 950 * time.Millisecond
	}
	call, cancel := context.WithDeadline(ctx, minTime(deadline, at.Add(rpcBudget)))
	defer cancel()
	var response pilotReply
	if err := e.rpc(call, "POST", pilotSignalPath, req, &response); err != nil {
		return pilotReply{}, err
	}
	now := time.Now()
	e.mu.RLock()
	same = f.sameBindingLocked(e)
	current := f.currentLocked(e, now)
	e.mu.RUnlock()
	if !same {
		return pilotReply{}, errPilotPrior
	}
	if !current || !now.Before(deadline) || call.Err() != nil {
		return pilotReply{}, errPilotLeasePending
	}
	if response.Peer != req.Peer ||
		response.Scope != req.Scope || response.Epoch != req.Epoch || response.Revision == 0 ||
		response.ValidForMS <= 0 || response.ValidForMS > 6000 {
		return pilotReply{}, errPilotPrior
	}
	if !e.unpackMediaBits(&response) || !e.validPeerMedia(response) {
		return pilotReply{}, errPilotPrior
	}
	if !e.validSourceGrant(response) || !e.validACKWindow(response) {
		return pilotReply{}, errPilotPrior
	}
	if response.PeerBatch || response.RoomPack != 0 || response.ACKWindow != 0 {
		response.batchUntil = at.Add(500 * time.Millisecond)
	}
	if response.RoomPhase != 0 && (!e.roomSwitch || !response.TownReady || response.Mode != "direct_wss") {
		return pilotReply{}, errPilotPrior
	}
	if response.MaterialsUnchanged && (!e.pilotCompactState.Load() || !(req.Action == "probe" || req.Action == "consent" && e.pilotCompactProof.Load()) ||
		req.KnownAttempt == "" || req.KnownAttempt != response.Attempt || req.Revision != response.Revision ||
		response.Mode != "direct" || response.ICE != nil || response.Key != "") {
		return pilotReply{}, errPilotPrior
	}
	directUDP := response.Mode == "probing" || response.Mode == "installing" || response.Mode == "direct"
	if response.WAN != nil && (!e.directWAN || response.Mode != "probing" || response.LAN != nil || response.WAN.Pair != nil && !e.validMapping(*response.WAN.Pair)) {
		return pilotReply{}, errPilotPrior
	}
	// A valid but unavailable local address is handled by pilotICEConfig.
	// Keeping the first revision lets the caller request a managed fallback.
	directWSS := response.Mode == "probing_wss" || response.Mode == "installing_wss" || response.Mode == "direct_wss"
	if response.Internet != nil && (!directWSS || !e.validInternet(response, req.Peer)) {
		return pilotReply{}, errPilotPrior
	}
	exact := (directUDP || directWSS) && (e.directLAN || e.autoPeer && response.LAN != nil)
	if directWSS && !e.directWSSLab || exact && (response.LAN == nil || !response.LAN.Valid()) ||
		response.LAN != nil && !exact {
		return pilotReply{}, errPilotPrior
	}
	if e.cfg.peerOnly && peerTerminal(response.Mode) {
		return response, errPeerTerminal
	}
	response.until = at.Add(time.Duration(response.ValidForMS) * time.Millisecond)
	if !response.until.After(now) {
		return pilotReply{}, errPilotPrior
	}
	return response, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (e *edgeClient) pilotWait(ctx context.Context, f pilotFence, req pilotRequest, ready func(pilotReply) bool) (pilotReply, error) {
	return e.waitMaterial(ctx, f, req, nil, ready)
}

type materialGate struct {
	seen  bool
	spent bool
}

// Normal 500 ms checks remain scheduled. A single, budgeted probe after two
// matching incomplete responses may pick up material that just arrived.
func (g *materialGate) due(e *edgeClient, f pilotFence, expired bool, valid bool) bool {
	if g.spent || !materialRecheckEnabled || f.routes != 3 || !e.cfg.peerOnly || !e.peerRecovery || expired || !valid {
		g.seen = false
		return false
	}
	if !g.seen {
		g.seen = true
		return false
	}
	g.spent = true
	return true
}

func oneMaterialRead(ctx context.Context, limit time.Time, call func(context.Context, pilotRequest) (pilotReply, error)) (pilotReply, error) {
	attempt, stop := context.WithDeadline(ctx, limit)
	defer stop()
	timer := time.NewTimer(15 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-attempt.Done():
		return pilotReply{}, attempt.Err()
	case <-timer.C:
	}
	if err := attempt.Err(); err != nil {
		return pilotReply{}, err
	}
	return call(attempt, pilotRequest{Action: "probe"})
}

func (e *edgeClient) waitMaterial(ctx context.Context, f pilotFence, req pilotRequest, missing, ready func(pilotReply) bool) (pilotReply, error) {
	cadence := f.cadence(pilotCadence)
	next := time.Now().Add(cadence)
	ticker := time.NewTicker(cadence)
	defer ticker.Stop()
	var gate materialGate
	resync := false
	for {
		request := req
		if resync {
			request = pilotRequest{Action: "probe"}
		}
		response, err := e.pilotCall(ctx, f, request)
		if errors.Is(err, errPeerTerminal) {
			return response, err
		}
		if errors.Is(err, errPilotPrior) {
			return pilotReply{}, err
		}
		// The opposite worker can already have abandoned this revision.
		// A rejected offer cannot tell us where the pair moved. Ask for
		// the signed current decision instead of replaying a stale offer.
		if resync && err == nil && response.Revision != req.Revision {
			return pilotReply{}, errors.New("direct offer superseded")
		}
		resync = err != nil && (req.ICE != nil || req.WSS != nil || req.MapReceipt != "")
		if err == nil {
			if ready(response) {
				return response, nil
			}
			if response.Mode == "relay" || response.Mode == "relay_udp" || response.Mode == "legacy" {
				return pilotReply{}, errors.New("direct pilot server declined")
			}
		}
		if missing != nil && materialRecheckEnabled {
			now := time.Now()
			bound := minTime(next.Add(-30*time.Millisecond), minTime(response.until, now.Add(140*time.Millisecond)))
			if gate.due(e, f, bound.Sub(now) < 75*time.Millisecond, err == nil && missing(response)) {
				extra, failure := oneMaterialRead(ctx, bound, func(c context.Context, q pilotRequest) (pilotReply, error) { return e.pilotCall(c, f, q) })
				if errors.Is(failure, errPeerTerminal) || errors.Is(failure, errPilotPrior) {
					return extra, failure
				}
				if failure == nil && ready(extra) {
					return extra, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return pilotReply{}, ctx.Err()
		case tick := <-ticker.C:
			next = tick.Add(cadence)
		}
	}
}

// Either side can see an authenticated transition reply or its successor.
// Retry an unacknowledged operation without repeatedly reporting consent
// when the active phase only awaits the other peer.
func (e *edgeClient) pilotTransition(ctx context.Context, f pilotFence, action pilotRequest, ready func(pilotReply) bool) (pilotReply, error) {
	ticker := time.NewTicker(f.cadence(pilotCadence))
	defer ticker.Stop()
	acknowledged, submit := false, true
	for ctx.Err() == nil {
		req := pilotRequest{Action: "probe"}
		if !acknowledged && submit {
			req = action
		}
		response, err := e.pilotCall(ctx, f, req)
		if errors.Is(err, errPeerTerminal) {
			return response, err
		}
		if errors.Is(err, errPilotPrior) {
			return pilotReply{}, err
		}
		if err == nil {
			if ready(response) {
				return response, nil
			}
			if response.Mode == "relay" || response.Mode == "legacy" || response.Revision > action.Revision {
				return pilotReply{}, errors.New("direct pilot transition declined")
			}
			if req.Action == action.Action {
				acknowledged = true
			}
		}
		submit = !submit
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return pilotReply{}, ctx.Err()
}

func pilotMaterial(value string, target []byte) bool {
	data, err := hex.DecodeString(value)
	if err != nil || len(data) != len(target) || hex.EncodeToString(data) != value {
		return false
	}
	for _, b := range data {
		if b != 0 {
			copy(target, data)
			return true
		}
	}
	return false
}

func samePilotSecrets(a, b pilotReply) bool {
	lanMatches := a.LAN == nil && b.LAN == nil || a.LAN != nil && b.LAN != nil && *a.LAN == *b.LAN
	return lanMatches && a.Attempt != "" && a.Attempt == b.Attempt && a.Key != "" && a.Key == b.Key
}

func (e *edgeClient) runDirectOnce(ctx context.Context, f pilotFence) {
	if e.cfg.peerOnly && !e.directPilot {
		e.peerNotice(ctx, f, "incompatible")
		return
	}
	discovery, cancel := context.WithTimeout(ctx, 6*time.Second)
	if e.cfg.peerOnly && f.routes > 1 && !f.recovering {
		if err := e.waitRosterInstall(discovery, f); err != nil {
			cancel()
			e.peerNotice(ctx, f, "")
			return
		}
	}
	start, err := e.pilotWait(discovery, f, pilotRequest{Action: "probe"}, func(r pilotReply) bool {
		return r.Mode == "probing" || r.Mode == "probing_wss" || r.Mode == "relay" || r.Mode == "relay_udp"
	})
	cancel()
	if err != nil {
		e.peerNotice(ctx, f, start.Mode)
		return
	}
	e.runDirectOffer(ctx, f, start)
}

func (e *edgeClient) runDirectOffer(ctx context.Context, f pilotFence, start pilotReply) {
	last := start
	if start.Mode == "probing" {
		last = e.runPilotUDP(ctx, f, start)
		if ctx.Err() == nil && e.directWSSLab && (start.WAN == nil || e.autoPeer) {
			next := e.pilotWSSFallback(ctx, f, last)
			if e.cfg.peerOnly && peerTerminal(next.Mode) {
				e.peerNotice(ctx, f, next.Mode)
				return
			}
			if (samePilotLANBinding(start, next) || e.approvedLANAfter6(start, last, next)) && (start.WAN == nil || next.Internet != nil) {
				next.fromActiveUDP = last.Mode == "direct" && last.Revision != 0 && next.Revision > last.Revision && next.Peer == last.Peer && next.Epoch == last.Epoch && next.Scope == last.Scope
				start = next
			}
		}
	}
	if ctx.Err() == nil && start.Mode == "probing_wss" && e.directWSSLab {
		last = e.runPilotWSS(ctx, f, start)
	}
	if e.cfg.peerOnly {
		// Finalize an exhausted WSS attempt so that the other side also stops.
		if ctx.Err() == nil && last.canRequestFallback() && !peerTerminal(last.Mode) {
			_, _ = e.pilotCall(ctx, f, pilotRequest{Action: "fallback", Revision: last.Revision})
		}
		e.peerNotice(ctx, f, last.Mode)
		return
	}
	if ctx.Err() == nil && last.Revision != 0 {
		e.runPilotRelayFallback(ctx, &f, last)
	}
}

func (e *edgeClient) runPilotUDP(ctx context.Context, f pilotFence, start pilotReply) (last pilotReply) {
	return e.runPilotUDPTrial(ctx, f, start, nil)
}
func (e *edgeClient) runPilotUDPTrial(ctx context.Context, f pilotFence, start pilotReply, job *upgradeJob) (last pilotReply) {
	last = start
	limit := 6 * time.Second
	if e.directWSSLab && f.routes == 1 && start.WAN == nil && start.Check6 == nil {
		limit = 2200 * time.Millisecond
	}
	negotiating, cancel := context.WithDeadline(ctx, minTime(time.Now().Add(limit), start.until))
	defer cancel()
	if job != nil {
		negotiating = job.trialContext(negotiating)
	}
	var attempt [16]byte
	if !pilotMaterial(start.Attempt, attempt[:]) {
		return
	}
	var socket net.Conn
	var err error
	var material pilotReply
	var prepared preparedIPv4
	var dual dualHistory
	var mappingCommitted bool
	var opening *openingRace
	if job == nil && *openingScore && e.cfg.peerOnly && e.peerTrial && e.directWSSLab && start.Opening != nil {
		opening = e.startOpening(negotiating, f, start)
		if opening != nil {
			defer opening.close()
		}
	}
	if start.Check6 != nil {
		socket, start, err = e.try6(negotiating, f, start, attempt, &prepared, &dual)
		defer prepared.close()
		if err != nil {
			return
		}
		last = start
	}
	if socket != nil {
		if raw, ok := socket.(*net.UDPConn); ok && reuseMappingEnabled && e.cfg.peerOnly && job == nil {
			socket = borrowed6{raw}
			defer func() { e.releaseMapping(f, raw, mappingCommitted) }()
		}
		material = start
	} else {
		config, err := e.pilotICEConfig(f, start, attempt)
		if err != nil {
			return
		}
		if start.WAN != nil {
			config, err = e.publicICE(negotiating, f, start, config, &prepared)
			if err != nil {
				return
			}
			if reuseMappingEnabled && e.cfg.peerOnly && !config.VerifiedHairpin && job == nil {
				config.BorrowMappedSocket = true
				defer func() { e.releaseMapping(f, config.MappedSocket, mappingCommitted) }()
			} else {
				defer config.MappedSocket.Close()
			}
		}
		endpoint, local, err := prepared.gather(negotiating, config)
		if err != nil {
			return
		}
		defer endpoint.Close()
		allowed := local.Candidates[:0]
		for _, candidate := range local.Candidates {
			if config.Mode == partyice.Public && candidate.Reflexive && candidate.Endpoint == config.MappedPair.Local || config.Mode == partyice.LAN && candidate.Endpoint == config.ExactLAN.Local || config.Mode == partyice.Loopback && config.AllowRemoteIP(candidate.Endpoint.Addr()) {
				allowed = append(allowed, candidate)
			}
		}
		local.Candidates = allowed
		if local.Validate() != nil {
			return
		}
		describe := pilotRequest{Action: "probe", Revision: start.Revision, ICE: &local}
		material, err = e.waitMaterial(negotiating, f, describe, func(r pilotReply) bool {
			return f.recovering && job == nil && opening == nil && start.WAN == nil && start.Check6 == nil &&
				r.Mode == "probing" && r.Revision == start.Revision && r.Attempt == start.Attempt && r.ICE == nil &&
				r.Key == "" && r.Receipt == "" && samePilotLANBinding(start, r)
		}, func(r pilotReply) bool {
			return r.Mode == "probing" && r.Attempt == start.Attempt && r.Revision == start.Revision &&
				r.ICE != nil && r.Key != "" && r.Receipt != "" &&
				(start.LAN == nil || r.LAN != nil && *r.LAN == *start.LAN)
		})
		if err != nil {
			return
		}
		socket, err = endpoint.Connect(negotiating, *material.ICE)
		if err != nil {
			return
		}
	}
	defer socket.Close()
	var key [32]byte
	var receipt [16]byte
	if !pilotMaterial(material.Key, key[:]) || !pilotMaterial(material.Receipt, receipt[:]) {
		return
	}

	challenge := partyUDPChallenge{attempt: attempt, key: key, revision: start.Revision,
		local: e.cfg.Grant.Member, peer: f.node.Route.Member, ownReceipt: receipt}
	proofCtx, stopProof := context.WithCancel(negotiating)
	proof := make(chan [16]byte, 1)
	proofDone := make(chan struct{})
	var samples *trialSamples
	if job != nil && job.measure || opening != nil {
		samples, err = newTrialSamples()
		if err != nil {
			stopProof()
			return
		}
	}
	go func() { defer close(proofDone); _ = challenge.proveWith(proofCtx, socket, proof, samples) }()
	defer func() { stopProof(); <-proofDone }()
	var otherReceipt [16]byte
	select {
	case <-negotiating.Done():
		return
	case <-proofDone:
		return
	case otherReceipt = <-proof:
	}
	if opening != nil {
		if !opening.useUDP(negotiating, samples) {
			last.openingCompared = opening.measured
			return
		}
		opening.close()
	}
	if samples != nil && job != nil && !e.quality.compareTrial(f.node.Route.Member, samples, job.carrier.Heartbeat(), time.Now()) {
		return
	}
	verified := pilotRequest{OpeningCompared: opening != nil && opening.measured, Action: "verified", Revision: start.Revision, Receipt: hex.EncodeToString(otherReceipt[:])}
	installing, err := e.pilotTransition(negotiating, f, verified, func(r pilotReply) bool {
		return r.Mode == "installing" && r.Revision == start.Revision+1 && samePilotSecrets(material, r)
	})
	if err != nil {
		return
	}
	last = installing
	stopProof()
	<-proofDone
	activeRevision := installing.Revision + 1
	if activeRevision == 0 {
		return
	}
	frames, err := partypayload.New(key, partypayload.Route{
		Local: e.cfg.Grant.Member, Peer: f.node.Route.Member, Scope: f.node.Route.Scope, Epoch: f.node.Route.Epoch, Revision: activeRevision,
	}, pilotMTU)
	if err != nil {
		return
	}
	defer frames.Close()
	// The codec and ICE receive socket are ready before advertising installed.
	// Pending frames remain inside the bounded ICE receive buffer until direct
	// authorization. Waiting discards old carriers in this opt-in pilot only.
	waiting := partyWireRoute{node: f.node, revision: installing.Revision, mode: partyWireWaiting, until: installing.until, pilot: &f}
	if job != nil {
		if !job.current(e, f) {
			return
		}
	} else if !e.installPartyWire(waiting) {
		return
	}
	defer e.expirePilotRoute(&f)
	installed := pilotRequest{Action: "installed", Revision: installing.Revision}
	active, err := e.pilotTransition(negotiating, f, installed, func(r pilotReply) bool {
		return r.Mode == "direct" && r.Revision == activeRevision && samePilotSecrets(material, r)
	})
	if err != nil {
		return
	}
	last = active
	queue := make(chan Packet, 16)
	route := partyWireRoute{node: f.node, revision: active.Revision, peerMedia: active.PeerMedia == peerMediaProfile, peerCompact: active.PeerCompact, peerUDPReference: active.PeerUDPReference, mode: partyWireDirectUDP, until: active.until, out: queue, pilot: &f}
	if job != nil {
		job.drain(ctx, e, f, route, start.Attempt)
	}
	ok := e.installPartyWire(route)
	if job != nil {
		e.mu.Lock()
		if f.node.handoff != nil && f.node.handoff.out == route.out {
			f.node.handoff = nil
		}
		e.mu.Unlock()
	}
	if !ok {
		return
	}
	if job != nil {
		close(job.committed)
		job.stop()
	} else if f.recovering {
		recoveryInstalled(ctx)
		e.peerNotice(ctx, f, "recovered")
	}
	mappingCommitted = true
	challenge.revision = active.Revision
	challenge.ownReceipt = [16]byte{}
	consent := newPartyUDPConsent(challenge)
	if e.cfg.peerOnly {
		consent.book = &e.quality
		e.quality.establishedOn(f.node.Route.Member, partyWireDirectUDP, time.Now(), dual)
	}
	carrier, stopCarrier := context.WithCancel(ctx)
	renewDone := make(chan struct{})
	var renewErr error
	go func() {
		defer close(renewDone)
		renewErr = e.refreshPilotUDP(carrier, f, route, active, consent)
		stopCarrier()
	}()
	_ = e.runPartyUDPControlled(carrier, socket, route, queue, frames, pilotMTU, consent)
	stopCarrier()
	<-renewDone
	if job == nil && errors.Is(renewErr, errRetiredFallback) {
		last.retiredFallback = true
	}
	return last
}

func (e *edgeClient) expirePilotRoute(f *pilotFence) {
	e.mu.Lock()
	defer e.mu.Unlock()
	node := f.node
	if e.nodes[node.Route.Member] == node && node.partyWire.pilot == f {
		node.partyWire.until = time.Now()
	}
}
