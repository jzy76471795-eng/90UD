package main

import (
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"partyice"
	"partyrelay/directparty"
	"reflect"
	"sync"
	"time"
)

const (
	directSignalPath    = "/v1/edge/direct/signal"
	directSignalHeader  = "X-Relay-Direct-Party"
	directSignalProfile = "pair-v1"
	directStateHeader   = "X-Relay-Direct-State"
	directStateProfile  = "active-v1"
	directSignalLimit   = 4096
	directNativeMaxAge  = 1250 * time.Millisecond
	directProbeDeadline = 6 * time.Second
	directConsentLease  = 3 * time.Second
	directReceiptTTL    = 1500 * time.Millisecond
)

type directICECandidate struct {
	Endpoint   netip.AddrPort `json:"endpoint"`
	Reflexive  bool           `json:"reflexive"`
	Priority   uint32         `json:"priority"`
	Foundation string         `json:"foundation"`
}

type directICESignal struct {
	Attempt    string               `json:"attempt"`
	From       uint32               `json:"from"`
	To         uint32               `json:"to"`
	Ufrag      string               `json:"ufrag"`
	Password   string               `json:"password"`
	Candidates []directICECandidate `json:"candidates"`
}

type directSignalRequest struct {
	OpeningCompared bool             `json:"opening_compared,omitempty"`
	Score           *directWSSOffer  `json:"opening_offer,omitempty"`
	RankMap         string           `json:"rank_map,omitempty"`
	Grade           *rankResult      `json:"grade,omitempty"`
	RoomPhase       uint64           `json:"room_phase,omitempty"`
	Check6          string           `json:"check6,omitempty"`
	skipChallenge   bool             // internal re-read only, never decoded from the wire
	TrialOf         uint64           `json:"trial_of,omitempty"`
	MapReceipt      string           `json:"map_receipt,omitempty"`
	Peer            uint32           `json:"peer"`
	Scope           uint64           `json:"scope"`
	Epoch           uint64           `json:"epoch"`
	View            uint64           `json:"view"`
	Context         uint32           `json:"context"`
	Action          string           `json:"action"`
	KnownAttempt    string           `json:"known_attempt,omitempty"`
	Revision        uint64           `json:"revision,omitempty"`
	Receipt         string           `json:"receipt,omitempty"`
	ICE             *directICESignal `json:"ice,omitempty"`
	WSS             *directWSSOffer  `json:"wss,omitempty"`
}

type directSignalReply struct {
	Opening            *openingOffer `json:"opening,omitempty"`
	MediaBits          uint8         `json:"m,omitempty"`
	Rank               *rankOffer    `json:"rank,omitempty"`
	PeerUDPReference   bool          `json:"peer_udp_reference,omitempty"`
	FightPair          bool          `json:"fight_pair,omitempty"`
	ACKWindow          uint64        `json:"ack_window,omitempty"`
	RoomSource         bool          `json:"room_source,omitempty"`
	RoomPack           uint64        `json:"room_pack,omitempty"`
	PeerReference      bool          `json:"peer_reference,omitempty"`
	TrialQuality       bool          `json:"trial_quality,omitempty"`
	Prepare4           string        `json:"prepare4,omitempty"`
	RoomPhase          uint64        `json:"room_phase,omitempty"`
	PeerCompact        bool          `json:"peer_compact,omitempty"`
	Check6             *peer6Offer   `json:"check6,omitempty"`
	Chosen6            bool          `json:"chosen6,omitempty"`
	PeerMedia          string        `json:"peer_media,omitempty"`
	PeerBatch          bool          `json:"peer_batch,omitempty"`
	awaitPeer          <-chan struct{}
	TownReady          bool                  `json:"town_ready,omitempty"`
	Internet           *partyice.PeerTCP     `json:"internet,omitempty"`
	RetryAllowed       bool                  `json:"retry,omitempty"`
	WAN                *partyice.PublicOffer `json:"wan,omitempty"`
	Peer               uint32                `json:"peer"`
	Scope              uint64                `json:"scope"`
	Epoch              uint64                `json:"epoch"`
	Revision           uint64                `json:"revision"`
	Mode               string                `json:"mode"`
	PairWire           string                `json:"pair_wire,omitempty"`
	OrderedReliable    bool                  `json:"ordered_reliable,omitempty"`
	ValidForMS         int64                 `json:"valid_for_ms"`
	MaterialsUnchanged bool                  `json:"materials_unchanged,omitempty"`
	Attempt            string                `json:"attempt,omitempty"`
	ICE                *directICESignal      `json:"ice,omitempty"`
	WSS                *directWSSOffer       `json:"wss,omitempty"`
	WSSBindingRevision uint64                `json:"wss_binding_revision,omitempty"`
	LAN                *partyice.LANPair     `json:"lan,omitempty"`
	Key                string                `json:"key,omitempty"`
	Receipt            string                `json:"receipt,omitempty"`
}

type directController struct {
	autoPeer  bool
	publicUDP bool
	// This lock is taken after the registry and authority read locks. The
	// latter stay held while inspecting bindings and committing a transition.
	mu            sync.Mutex
	teams         map[directparty.Team]*directTeam
	lastSweep     time.Time
	lan           bool
	pilotAccounts map[uint32]bool
	lanEndpoints  map[uint32]netip.AddrPort
	allowLANWSS   bool
}

type directTeam struct {
	recovery    map[directparty.Pair]*peerRetry
	coordinator *directparty.Coordinator
	roster      map[uint32]struct{}
	pairs       map[directparty.Pair]*directSignalingPair
	wire        map[directparty.Pair]*managedRelayPair
}

type directActor struct {
	session uint64
	owner   binding
	context uint32
	socket  uint32
	port    uint16
}

type directReceipt struct {
	value string
	at    time.Time
}

type directSignalingPair struct {
	source    visitGrant
	opening   *directWSSAttempt
	ranking   pairRanking
	prepared4 [2]bool
	ip6       v6Check
	barrier   peerBarrier
	wan       publicAttempt
	attempt   string
	actors    [2]directActor
	signals   [2]*directICESignal
	key       string
	probe     [2]string
	consent   [2]directReceipt
	wss       *directWSSAttempt
}

func newDirectController(lan bool) *directController {
	return &directController{lan: lan, teams: make(map[directparty.Team]*directTeam)}
}

func directSocketSource(remote string, lan bool) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return netip.Addr{}, false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	ip = ip.Unmap()
	return ip, ip.Is4() && (ip.IsLoopback() || (lan && ip.IsPrivate()))
}

func directICEText(value string, minLength, maxLength int) bool {
	if len(value) < minLength || len(value) > maxLength {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '/') {
			return false
		}
	}
	return true
}

func directICEValid(s *directICESignal, attempt string, from, to uint32, source netip.Addr) bool {
	return directICEValidProfile(s, attempt, from, to, source, false)
}
func directICEValidProfile(s *directICESignal, attempt string, from, to uint32, source netip.Addr, mapped bool) bool {
	if s.Attempt != attempt || s.From != from || s.To != to || !directICEText(s.Ufrag, 4, 256) ||
		!directICEText(s.Password, 22, 256) || len(s.Candidates) == 0 || len(s.Candidates) > 8 {
		return false
	}
	seen := make(map[netip.AddrPort]bool, len(s.Candidates))
	for _, candidate := range s.Candidates {
		addr := candidate.Endpoint
		if !addr.IsValid() || addr.Port() == 0 || addr.Addr() != source || candidate.Reflexive != mapped ||
			candidate.Priority == 0 || candidate.Priority > 0x7fffffff || !directICEText(candidate.Foundation, 1, 32) || seen[addr] {
			return false
		}
		seen[addr] = true
	}
	return true
}

func (q directSignalRequest) valid() bool {
	if q.OpeningCompared && (q.TrialOf != 0 || q.Action != "verified" && q.Action != "fallback") {
		return false
	}
	if q.Score != nil && (q.Action != "probe" || q.Revision == 0 || q.WSS != nil || q.ICE != nil || q.KnownAttempt != "" || q.Receipt != "" || q.RankMap != "" || q.Grade != nil || q.TrialOf != 0 || q.Check6 != "" || q.MapReceipt != "") {
		return false
	}
	if q.RankMap != "" || q.Grade != nil {
		if q.Action != "probe" || q.Revision == 0 || q.MapReceipt != "" || q.KnownAttempt != "" || q.ICE != nil || q.WSS != nil || q.TrialOf != 0 {
			return false
		}
		if q.RankMap != "" && (q.Check6 != "" || q.Grade != nil || len(q.RankMap) != 32) {
			return false
		}
		if q.Grade != nil && (len(q.Check6) != 32 || len(q.Grade.Echo) != 32 || q.Grade.V4 == 0 || q.Grade.V6 == 0 || q.Grade.V4 > 2000 || q.Grade.V6 > 2000) {
			return false
		}
	}
	if q.MapReceipt != "" && (len(q.MapReceipt) != 32 || q.Action != "probe" || q.Revision == 0 || q.KnownAttempt != "" || q.WSS != nil || q.ICE != nil) {
		return false
	}
	if q.Peer == 0 || q.Scope == 0 || q.Epoch == 0 || q.View == 0 || q.Context == 0 {
		return false
	}
	if q.KnownAttempt != "" {
		if q.Check6 != "" {
			return false
		}
		attempt, err := hex.DecodeString(q.KnownAttempt)
		return cachedSignalAction(q) && q.Revision != 0 && q.ICE == nil && q.WSS == nil &&
			err == nil && len(attempt) == 16 && hex.EncodeToString(attempt) == q.KnownAttempt
	}
	if q.Check6 != "" && (q.Action != "probe" || q.ICE != nil || q.WSS != nil || q.MapReceipt != "" || q.Revision == 0 || len(q.Check6) > 32) {
		return false
	}
	switch q.Action {
	case "probe":
		return q.Receipt == "" && (q.ICE == nil || q.WSS == nil)
	case "verified", "consent":
		receipt, err := hex.DecodeString(q.Receipt)
		return q.Revision != 0 && q.ICE == nil && q.WSS == nil && err == nil && len(receipt) == 16 &&
			hex.EncodeToString(receipt) == q.Receipt
	case "installed", "fallback", "wss_unavailable", "retry":
		return q.Revision != 0 && q.ICE == nil && q.WSS == nil && q.Receipt == ""
	default:
		return false
	}
}

func (v *service) directSignal(w http.ResponseWriter, r *http.Request, s *relaySession, body []byte) {
	if s.directWAN && (r.ProtoMajor != 2 || r.TLS == nil || r.TLS.NegotiatedProtocol != "h2" || len(r.Header.Values(publicHeader)) != 1 || r.Header.Get(publicHeader) != publicProfile) {
		response(w, 400, map[string]any{"error": "invalid discovery profile"})
		return
	}
	if v.directParty == nil || !s.directSource.IsValid() || r.Header.Get(directSignalHeader) != directSignalProfile ||
		(s.directLAN && (r.ProtoMajor != 2 || r.TLS == nil || r.TLS.NegotiatedProtocol != "h2" ||
			r.Header.Get(directLANHeader) != directLANProfile || len(r.Header.Values(directLANHeader)) != 1)) {
		response(w, http.StatusNotFound, map[string]any{"error": "unknown edge request"})
		return
	}
	ip := directTransportIP(r.RemoteAddr)
	if !ip.IsValid() || ip != s.directIngress {
		response(w, http.StatusUnauthorized, map[string]any{"error": "invalid signaling connection"})
		return
	}
	now := time.Now()
	s.directRequestsMu.Lock()
	allowed := s.directRequests.take(now, 12, 12)
	s.directRequestsMu.Unlock()
	if !allowed {
		response(w, http.StatusTooManyRequests, map[string]any{"error": "signaling rate exceeded"})
		return
	}
	var request directSignalRequest
	compact := r.Header.Get(directStateHeader) == directStateProfile
	cacheConsent := compact && v.peerOnly && s.peerOnly && len(r.Header.Values(cacheConsentHeader)) == 1 && r.Header.Get(cacheConsentHeader) == cacheConsentV2
	if r.Method != http.MethodPost || r.URL.ForceQuery || len(body) > directSignalLimit ||
		strictJSON(body, &request) != nil || !request.valid() || (request.KnownAttempt != "" && (!compact || request.Action == "consent" && !cacheConsent)) {
		response(w, http.StatusBadRequest, map[string]any{"error": "invalid signaling request"})
		return
	}
	v.controlTraffic.trackSignal(w, request.Action, len(body))
	result, err := v.exchangeDirectSignal(s, request, now)
	if err == nil && result.awaitPeer != nil {
		result, err = v.afterPeerCommit(r.Context(), s, request, result)
	}
	if err != nil {
		v.peerMetrics.add("signal_conflict_requests")
		response(w, http.StatusConflict, map[string]any{"error": "signaling state unavailable"})
		return
	}
	w.Header().Set(directSignalHeader, directSignalProfile)
	if s.directWAN {
		w.Header().Set(publicHeader, publicProfile)
	}
	if s.directLAN {
		w.Header().Set(directLANHeader, directLANProfile)
	}
	if compact {
		w.Header().Set(directStateHeader, directStateProfile)
		if cacheConsent {
			w.Header().Set(cacheConsentHeader, cacheConsentV2)
		}
		// A signed exact cache reference can omit static ICE setup material.
		// Each poll still carries the current authority window and consent.
		if request.KnownAttempt != "" && result.Mode == "direct" &&
			result.Attempt == request.KnownAttempt && result.Revision == request.Revision &&
			(result.ICE != nil || (cacheConsent && result.Chosen6)) && result.Key != "" {
			result.ICE, result.Key = nil, ""
			result.MaterialsUnchanged = true
		}
	}
	if s.mediaBits {
		result.packMediaBits()
	}
	if cacheConsent && writeSteadyReply(w, r, request, result) {
		return
	}
	response(w, http.StatusOK, result)
}

func directNativePresented(s *relaySession, view uint64, now time.Time) bool {
	native := s.report.Native
	age := now.Sub(time.UnixMilli(s.report.At))
	return s.edgeControlAlive(now) && s.owner.Actor != 0 &&
		s.owner.Key != 0 && age >= 0 && age <= directNativeMaxAge && native.Actor == s.owner.Actor &&
		native.Installed == view && native.Context != 0 && native.Port != 0 &&
		native.Socket != 0 && native.Socket != ^uint32(0)
}

func directCapture(s *relaySession) directActor {
	n := s.report.Native
	return directActor{s.grant.Session, s.owner, n.Context, n.Socket, n.Port}
}

func (v *service) exchangeDirectSignal(s *relaySession, q directSignalRequest, now time.Time) (directSignalReply, error) {
	result, err := v.directSignalRoute(s, q, now)
	if err == nil && v.peerOnly {
		switch result.Mode {
		case "legacy", "relay", "relay_udp":
			// The coordinator still records a terminal fallback internally.
			// Never offer it as a usable route, or return retired material.
			return directSignalReply{Peer: result.Peer, Scope: result.Scope, Epoch: result.Epoch,
				Revision: result.Revision, Mode: "unavailable", RetryAllowed: result.RetryAllowed && s.peerRecovery && v.peerRecovery, ValidForMS: result.ValidForMS}, nil
		}
	}
	return result, err
}

func (v *service) directSignalRoute(s *relaySession, q directSignalRequest, now time.Time) (directSignalReply, error) {
	reject := errors.New("invalid current pair")
	if q.RoomPhase != 0 && q.TrialOf == 0 {
		v.peerMetrics.add("upgrade_phase_unexpected")
		return directSignalReply{}, reject
	}
	reg := v.registry
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	a := reg.authority
	a.mu.RLock()
	defer a.mu.RUnlock()
	me := s.grant.Member
	pair := directparty.Pair{Low: min(me, q.Peer), High: max(me, q.Peer)}
	h := Header{Source: me, Target: q.Peer, Scope: q.Scope, Epoch: q.Epoch}
	peer := reg.byID[q.Peer]
	if reg.byID[me] != s || s.grant.Boot != reg.boot || q.View != reg.view || !a.permitsLocked(h, now) ||
		peer == nil || peer.grant.Boot != reg.boot || !directNativePresented(s, q.View, now) ||
		s.report.Native.Context != q.Context || !peer.edgeControlAlive(now) {
		return directSignalReply{}, reject
	}

	if v.peerOnly {
		if !s.peerOnly {
			return directSignalReply{}, reject
		}
		if !peer.peerOnly {
			v.peerMetrics.add("peer_incompatible_requests")
			if q.Action != "probe" || q.ICE != nil || q.WSS != nil || q.MapReceipt != "" {
				return directSignalReply{}, reject
			}
			return directSignalReply{Peer: q.Peer, Scope: q.Scope, Epoch: q.Epoch, Revision: 1,
				Mode: "incompatible", ValidForMS: max(0, a.expires.Sub(now).Milliseconds())}, nil
		}
	}
	lab := v.directParty
	lab.mu.Lock()
	defer lab.mu.Unlock()
	teamID := directparty.Team{Scope: q.Scope, Epoch: q.Epoch}
	team, err := lab.team(teamID, a.members, reg.byID, now)
	if err != nil {
		switch err {
		case errSignalCapacity:
			v.peerMetrics.add("roster_capacity")
		case errRosterChanged:
			v.peerMetrics.add("roster_changed_epoch")
		case errRosterSmall:
			v.peerMetrics.add("roster_incomplete")
		}
		return directSignalReply{}, reject
	}
	wire := team.signalWirePair(pair, s, peer)
	if wire != nil {
		defer wire.mu.Unlock()
	}
	prior, existed := team.coordinator.Inspect(pair)
	current, known := team.coordinator.Current(pair, now)
	if existed && known && prior.Mode != current.Mode && !prior.Expires.IsZero() && !now.Before(prior.Expires) {
		v.peerMetrics.add(peerPhase(prior.Mode) + "_deadline_observed")
	}
	parentTeam, live := team, current
	var recovery *peerRetry
	mixedAddress, mixed := lab.mixedLANPair(s, peer)
	compatible := mixed || !incompatibleLoopback(s, peer) && s.directSource.IsLoopback() == peer.directSource.IsLoopback() && s.directLAN == peer.directLAN
	both := known && v.peerOnly && v.peerRecovery && s.peerRecovery && peer.peerRecovery && directNativePresented(peer, q.View, now) && compatible
	if both && s.directLAN && !mixed {
		_, both = lab.exactLANPair(s, peer)
	}
	gateNow := time.Now()
	phase, town, batch := a.mediaPhase(pair, gateNow)
	upgradeReady := both && (town || phase != 0 && s.peerRoom && peer.peerRoom)
	batchReady := both && batch
	if both {
		recovery = team.retryFor(current, now)
		v.cancelPeerTrial(recovery, phase, upgradeReady, a.mediaGate, gateNow)
	}
	if q.Action == "retry" {
		if !both || q.TrialOf != 0 || current.Mode != directparty.Relay || current.Revision != q.Revision {
			return directSignalReply{}, reject
		}
		if recovery.readyToRetry(current, s, peer, now) {
			current, known = team.coordinator.RestartPeer(current, now)
			if !known {
				return directSignalReply{}, reject
			}
			recovery.restoredAttempts++
			recovery.lan6Revision = 0
			if lab.mayRetryLAN6(s, peer, recovery) {
				recovery.lan6Revision = current.Revision
				v.peerMetrics.add("approved_lan_dual_retry_started")
			}
			recovery.sawLANUDP, recovery.sawLANWSS = false, false
			recovery.hairpinRevision = 0
			if lab.allowHairpinRetry(s, peer, recovery.restoredAttempts) {
				recovery.hairpinRevision = current.Revision
				v.peerMetrics.add("verified_hairpin_started")
			}
			recovery.awaitingCommit = true
			v.peerMetrics.add("retry_started")
			delete(team.pairs, pair)
		}
		q.Action = "probe"
		q.Revision = 0
	}
	if q.TrialOf != 0 {
		if !both || q.WSS != nil || (q.Action != "probe" && q.Action != "installed" && q.Action != "verified") {
			return directSignalReply{}, reject
		}
		if current.Mode == directparty.Direct && recovery.promoted == q.TrialOf && q.Action == "probe" {
			if current.Revision != recovery.promotedRevision || q.RoomPhase != recovery.promotedPhase {
				v.peerMetrics.add("upgrade_phase_stale")
				return directSignalReply{}, reject
			}
			// The second peer committed. Let the first obtain the same active binding.
		} else {
			if !upgradeReady {
				if phase != 0 && !(s.peerRoom && peer.peerRoom) {
					v.peerMetrics.add("upgrade_room_unsupported")
				} else {
					v.peerMetrics.add("upgrade_gate_closed")
				}
				return directSignalReply{}, reject
			}
			if q.RoomPhase != phase {
				v.peerMetrics.add("upgrade_phase_stale")
				return directSignalReply{}, reject
			}
			if current.Mode != directparty.DirectWSS || current.Revision != q.TrialOf {
				return directSignalReply{}, reject
			}
			old := team.pairs[pair]
			side := 0
			if me == pair.High {
				side = 1
			}
			if old == nil || old.actors[side] != directCapture(s) || old.actors[1-side] != directCapture(peer) {
				return directSignalReply{}, reject
			}
			if recovery.shadow == nil && (q.Action != "probe" || q.Revision != 0) {
				return directSignalReply{}, reject
			}
			oldShadow := recovery.shadow
			team, known = recovery.staging(parentTeam, current, now)
			if !known {
				return directSignalReply{}, reject
			}
			if oldShadow != team {
				recovery.shadowPhase = phase
				recovery.shadowGate = a.mediaGate.continuity
				if phase != 0 {
					v.peerMetrics.add("upgrade_room_started")
				}
				v.peerMetrics.add("upgrade_udp_started")
			}
			current, known = team.coordinator.Current(pair, now)
			if !known || (current.Mode != directparty.Probing && current.Mode != directparty.Installing) {
				return directSignalReply{}, reject
			}
			wire = nil
		}
	}
	hairpin := recovery != nil && recovery.hairpinRevision != 0 && current.Revision == recovery.hairpinRevision && current.Mode == directparty.Probing && q.TrialOf == 0
	if hairpin && !lab.allowHairpinRetry(s, peer, recovery.restoredAttempts) {
		return directSignalReply{}, reject
	}
	mapped := wantPublic(s, peer) || hairpin
	if q.MapReceipt != "" && (!mapped || current.Mode != directparty.Probing || q.Revision != current.Revision) {
		return directSignalReply{}, reject
	}
	if !known {
		return directSignalReply{}, reject
	}
	if current.Mode == directparty.Relay && q.Action == "wss_unavailable" {
		if wire == nil || !wire.owned || current.Revision != q.Revision ||
			!directNativePresented(peer, q.View, now) || !v.mayOpenManagedUDP(s, peer, now) {
			return directSignalReply{}, reject
		}
		updated, ok := team.coordinator.WSSUnavailable(current, me, now)
		if !ok {
			return directSignalReply{}, reject
		}
		result := newDirectSignalReply(q.Peer, updated, a.expires, now)
		result.PairWire = wire.publish(updated, me, false)
		return result, nil
	}
	if current.Mode == directparty.Relay || current.Mode == directparty.LegacyRelay ||
		current.Mode == directparty.RelayUDP {
		if q.Action != "probe" || q.ICE != nil || q.WSS != nil {
			return directSignalReply{}, reject
		}
		delete(team.pairs, pair)
		result := newDirectSignalReply(q.Peer, current, a.expires, now)
		if directNativePresented(peer, q.View, now) {
			result.PairWire = wire.publish(current, me, true)
			result.RetryAllowed = result.PairWire == managedRelayWireProfile && current.Mode != directparty.LegacyRelay && v.sameHostRetry(s, peer)
			if v.peerOnly {
				result.RetryAllowed = both && current.Mode == directparty.Relay && !now.Before(recovery.next)
			}
			result.OrderedReliable = current.Mode == directparty.Relay && result.PairWire == managedRelayWireProfile &&
				s.wssRepetition != nil && peer.wssRepetition != nil
		}
		return result, nil
	}
	// A same-host probe cannot succeed across two distinct public exits.
	// Keep the relay immediately when either side has declined public mapping.
	if !compatible {
		v.peerMetrics.add("peer_profiles_incompatible")
		current, _ = team.coordinator.Fallback(current, me, now)
		if current.Mode == directparty.ProbingWSS {
			current, _ = team.coordinator.Fallback(current, me, now)
		}
		delete(team.pairs, pair)
		if q.Action != "probe" || q.ICE != nil || q.WSS != nil {
			return directSignalReply{}, reject
		}
		return newDirectSignalReply(q.Peer, current, a.expires, now), nil
	}
	if !directNativePresented(peer, q.View, now) {
		return directSignalReply{}, reject
	}
	lanAddress, autoLAN := lab.autoLANPair(s, peer)
	if mixed {
		lanAddress, autoLAN = mixedAddress, true
	}
	usingLAN := s.directLAN || autoLAN
	if s.directLAN && !mixed {
		var ok bool
		lanAddress, ok = lab.exactLANPair(s, peer)
		if !ok {
			v.peerMetrics.add("lan_pair_unavailable")
			current, _ = team.coordinator.Fallback(current, me, now)
			if current.Mode == directparty.ProbingWSS {
				current, _ = team.coordinator.Fallback(current, me, now)
			}
			delete(team.pairs, pair)
			return newDirectSignalReply(q.Peer, current, a.expires, now), nil
		}
	}
	var actors [2]directActor
	side := 0
	if me == pair.High {
		side = 1
	}
	actors[side], actors[1-side] = directCapture(s), directCapture(peer)
	record := team.pairs[pair]
	if record == nil {
		if q.Action != "probe" || q.ICE != nil || q.WSS != nil ||
			(current.Mode != directparty.Probing && current.Mode != directparty.ProbingWSS) {
			return directSignalReply{}, reject
		}
		record = &directSignalingPair{attempt: randomHex(16), actors: actors}
		if mixed {
			v.peerMetrics.add("approved_mixed_lan_attempts")
		}
		record.wan.hairpin = hairpin
		team.pairs[pair] = record
	}
	if current.Mode == directparty.Probing && record.wan.hairpin != hairpin {
		return directSignalReply{}, reject
	}
	if record.actors != actors {
		v.peerMetrics.add("actor_context_changed")
		team.coordinator.Fallback(current, me, now)
		delete(team.pairs, pair)
		return directSignalReply{}, reject
	}
	if q.Action != "probe" && current.Revision != q.Revision {
		return directSignalReply{}, reject
	}

	var opening *openingOffer
	if current.Mode == directparty.Probing && q.TrialOf == 0 && q.Action == "probe" && (q.Score != nil || q.Revision == 0 && q.ICE == nil) && both && s.openingScore && peer.openingScore && lab.negotiatedWSS(s) && lab.negotiatedWSS(peer) && !usingLAN && !hairpin && (mapped || s.directIngress.IsLoopback() && peer.directIngress.IsLoopback()) {
		opening, _ = record.openingFor(s, peer, recovery, side, mapped, q, current)
		if opening != nil {
			v.peerMetrics.add("opening_sent")
		}
	}
	if q.Score != nil {
		if opening == nil {
			return directSignalReply{}, reject
		}
		v.peerMetrics.add("opening_wss_exchange")
		reply := newDirectSignalReply(q.Peer, current, a.expires, now)
		reply.Opening = opening
		reply.Attempt = record.attempt
		return reply, nil
	}
	if directWSSMode(current.Mode) {
		if !lab.negotiatedWSS(s) || !lab.negotiatedWSS(peer) {
			v.peerMetrics.add("wss_not_negotiated_requests")
			return directSignalReply{}, reject
		}
		if record.wss == nil {
			if q.Action != "probe" || q.ICE != nil || q.WSS != nil || current.Mode != directparty.ProbingWSS {
				return directSignalReply{}, reject
			}
			record.beginWSS(current.Revision)
		}
		if mapped && !record.bindWSS(s, peer, side, q, now, recovery) {
			v.peerMetrics.add("wss_public_binding_rejected_requests")
			return directSignalReply{}, reject
		}
		if usingLAN {
			listener := lanAddress.Local
			if side == 1 {
				listener = lanAddress.Peer
			}
			if record.wss.exactListener.IsValid() && record.wss.exactListener != listener {
				return directSignalReply{}, reject
			}
			record.wss.exactListener = listener
		}
		updated, ok := record.wss.exchange(team.coordinator, q, current, me, side, now)
		if !ok {
			v.peerMetrics.add(peerPhase(current.Mode) + "_rejected_requests")
			return directSignalReply{}, reject
		}
		if autoLAN && !mixed && recovery != nil && recovery.sawLANUDP {
			recovery.sawLANWSS = true
		}
		if q.Action == "fallback" {
			v.peerMetrics.add(peerPhase(current.Mode) + "_fallback")
		}
		if updated.Mode == directparty.DirectWSS && mapped {
			record.hintWSS(s, peer, side, q, now, true)
		}
		v.peerMetrics.advanced(current.Mode, updated.Mode, false, recovery)
		reply := newDirectSignalReply(q.Peer, updated, a.expires, now)
		v.advertisePeerMedia(&reply, s, peer, batchReady && q.TrialOf == 0)
		if v.peerOnly && s.commitWait && peer.commitWait {
			record.barrier.observe(q, &reply)
		}
		reply.PairWire = wire.publish(updated, me, q.Action == "probe")
		if upgradeReady && updated.Mode == directparty.DirectWSS {
			p := team.retryFor(updated, now)
			if q.TrialOf == 0 && phase != 0 && p.shadow == nil && s.roomPack && peer.roomPack && matchingWSSBundles(s, peer) && reply.PeerMedia == peerMediaProfile && a.mediaGate.explicit && a.mediaGate.until.Sub(time.Now()) >= peerBatchWindow {
				reply.RoomPack = phase
			}
			reply.TownReady = !now.Before(p.next) || p.shadow != nil && now.Before(p.trialUntil)
			if reply.TownReady {
				reply.RoomPhase = phase
			}
		}
		if both && !upgradeReady && q.TrialOf == 0 && updated.Mode == directparty.DirectWSS && recovery != nil && recovery.shadow == nil && s.combatPack && peer.combatPack && matchingWSSBundles(s, peer) && reply.PeerMedia == peerMediaProfile {
			reply.RoomPack = a.mediaGate.combatPhase(pair, time.Now())
			if reply.RoomPack != 0 {
				v.peerMetrics.add("ordered_combat_batch_responses")
			}
		}
		if v.peerOnly && v.peerRecovery && updated.Mode == directparty.DirectWSS {
			v.peerMetrics.add(a.mediaGate.decision(pair, gateNow, both, upgradeReady, reply))
		}
		if updated.Mode == directparty.Relay {
			delete(team.pairs, pair)
		} else {
			// In peer-only mode a validated consent replaces a poll. Keep
			// issuing this side's challenge even if the other side is always first.
			issue := !q.skipChallenge && (q.Action == "probe" || v.peerOnly && q.Action == "consent") &&
				updated.Mode == directparty.DirectWSS && team.coordinator.CanChallenge(updated, q.Peer, now)
			record.wss.present(&reply, updated.Mode, side, issue, now)
			if usingLAN && directWSSMode(updated.Mode) {
				reply.LAN = &lanAddress
			}
		}
		return reply, nil
	}
	if q.WSS != nil {
		return directSignalReply{}, reject
	}
	var accepted bool
	previousMode := current.Mode
	var offer *partyice.PublicOffer
	lan6Trial := autoLAN && !mixed && recovery != nil && recovery.lan6Revision == current.Revision && q.TrialOf == 0 && current.Mode == directparty.Probing
	// Only the already granted, exact LAN pair may join a dual-stack
	// measurement. Never start a new race during retry, room cut or WSS.
	lanRace := autoLAN && !mixed && !mapped && !lan6Trial && q.TrialOf == 0 && current.Mode == directparty.Probing && v.peerOnly && both && lab.canRankLAN(s, peer)
	if (lan6Trial || lanRace) && !record.ip6.disabled && q.ICE != nil {
		return directSignalReply{}, reject
	}
	if current.Mode == directparty.Probing && v.peerOnly && (!usingLAN || lan6Trial || lanRace) && q.Action == "probe" && q.ICE == nil && q.MapReceipt == "" {
		if q.Check6 != "" && q.Revision != current.Revision {
			return directSignalReply{}, reject
		}
		if (q.RankMap != "" || q.Grade != nil) && (q.Revision != current.Revision || !s.rankDual || !peer.rankDual) {
			return directSignalReply{}, reject
		}
		if record.ranking.vote(&record.ip6, q, side, now) {
			v.peerMetrics.add("rank_ipv4_preferred")
		}
		if !record.ip6.selected && !record.ip6.disabled && record.ranking.grades[0].Echo != "" && record.ranking.grades[1].Echo != "" {
			v.peerMetrics.add("rank_ipv6_preferred")
		}
		was := record.ip6.selected
		if record.hint6(s, peer, side, q, now, current.Expires, false) {
			v.peerMetrics.add("roster6_reoffered")
		}
		offer6, selected := record.select6(q, s, peer, side, now)
		if offer6 == nil {
			record.finishPreparation(v, s, peer, side, selected)
		}
		if offer6 != nil || selected {
			result := newDirectSignalReply(q.Peer, current, a.expires, now)
			result.Opening = opening
			result.Check6 = offer6
			if offer6 != nil && lanRace {
				k := &record.ranking
				if k.key == "" {
					k.approvedLAN = true
					k.key = randomHex(32)
					k.receipts = [2]string{randomHex(16), randomHex(16)}
					v.peerMetrics.add("parallel_approved_lan_started")
				}
				k.offered[side] = true
				result.Prepare4 = lanPreparation
				result.Rank = &rankOffer{Key: k.key, Receipt: k.receipts[side], Local: lanAddress.Local, Peer: lanAddress.Peer}
			} else if offer6 != nil && !usingLAN {
				result.Prepare4 = record.prepare4(v, s, peer, side, mapped, now, current.Expires)
				if q.TrialOf == 0 && s.rankDual && peer.rankDual && result.Prepare4 != "" {
					result.Rank = record.rankOffer(q, s, side, mapped, now, current.Expires)
				}
			}
			result.Chosen6 = selected
			if selected && !was {
				if lan6Trial {
					v.peerMetrics.add("approved_lan_dual_retry_verified")
				}
				v.peerMetrics.add("ipv6_both_verified")
			}
			record.presentation(&result, current.Mode, side, false, now)
			return result, nil
		}
	}
	if record.ip6.selected && (q.ICE != nil || q.MapReceipt != "") {
		return directSignalReply{}, reject
	}
	if autoLAN && !mixed && recovery != nil && !record.ip6.selected && current.Mode == directparty.Probing && q.Action == "probe" && q.TrialOf == 0 {
		if lan6Trial && !recovery.sawLANUDP {
			v.peerMetrics.add("approved_lan_dual_retry_declined")
		}
		recovery.sawLANUDP = true
	}
	switch q.Action {
	case "probe":
		source := s.directSource
		if mapped {
			source = s.directIngress
			if current.Mode == directparty.Probing {
				var ok bool
				offer, ok = record.wan.authorize(q, s, side, now, current.Expires)
				if !ok {
					v.peerMetrics.add("udp_mapping_rejected_requests")
					return directSignalReply{}, reject
				}
			} else if q.ICE != nil {
				return directSignalReply{}, reject
			}
		}
		if autoLAN {
			source = lanAddress.Local.Addr()
		}
		if usingLAN && q.ICE != nil &&
			(len(q.ICE.Candidates) != 1 || q.ICE.Candidates[0].Endpoint != lanAddress.Local) {
			return directSignalReply{}, reject
		}
		accepted = record.recordProbeProfile(q, me, side, source, current, mapped)
	case "verified":
		if record.key != "" && directReceiptMatches(record.probe[1-side], q.Receipt) {
			current, accepted = team.coordinator.Verified(current, me, now)
		}
	case "installed":
		current, accepted = team.coordinator.Installed(current, me, now)
	case "consent":
		token := record.consent[1-side]
		if !token.at.IsZero() && now.Sub(token.at) < directReceiptTTL && directReceiptMatches(token.value, q.Receipt) {
			current, accepted = team.coordinator.Consent(current, me, token.at, now)
			if accepted {
				record.consent[1-side] = directReceipt{}
			}
		}
	case "fallback":
		current, accepted = team.coordinator.Fallback(current, me, now)
	}
	if !accepted {
		v.peerMetrics.add(peerPhase(previousMode) + "_rejected_requests")
		return directSignalReply{}, reject
	}
	if q.Action == "fallback" {
		v.peerMetrics.add(peerPhase(previousMode) + "_fallback")
	}
	if q.OpeningCompared && record.opening != nil && record.opening.key != "" {
		if q.Action == "verified" {
			v.peerMetrics.add("opening_compared_udp")
		} else if q.Action == "fallback" {
			v.peerMetrics.add("opening_compared_wss")
		}
	}
	if current.Mode != directparty.Probing {
		record.opening = nil
	}
	v.peerMetrics.advanced(previousMode, current.Mode, parentTeam != team, recovery)
	if parentTeam != team && current.Mode == directparty.Direct {
		if at := time.Now(); a.mediaGate.explicit && !at.Before(a.mediaGate.until) {
			v.cancelPeerTrial(recovery, phase, false, a.mediaGate, at)
			return directSignalReply{}, reject
		}
		current, accepted = parentTeam.coordinator.FinishUDP(live, team.coordinator, now)
		if !accepted {
			return directSignalReply{}, reject
		}
		parentTeam.pairs[pair] = record
		v.peerMetrics.add("upgrade_udp_committed")
		recovery.promoted = live.Revision
		recovery.promotedRevision = current.Revision
		recovery.promotedPhase = phase
		if phase != 0 {
			v.peerMetrics.add("upgrade_room_committed")
		}
		recovery.shadow = nil
	}
	result := newDirectSignalReply(q.Peer, current, a.expires, now)
	result.Opening = opening
	result.WAN = offer
	result.Chosen6 = record.ip6.selected
	v.advertisePeerMedia(&result, s, peer, batchReady)
	if both && q.TrialOf == 0 && recovery != nil && recovery.shadow == nil {
		record.source.offer(&result, s, peer, pair, a.mediaGate, time.Now())
	}
	if v.peerOnly && s.commitWait && peer.commitWait {
		record.barrier.observe(q, &result)
	}
	result.PairWire = wire.publish(current, me, q.Action == "probe")
	if usingLAN && !record.ip6.selected && (current.Mode == directparty.Probing || current.Mode == directparty.Installing || current.Mode == directparty.Direct) {
		result.LAN = &lanAddress
	}
	if current.Mode == directparty.Relay {
		delete(team.pairs, pair)
	} else if current.Mode == directparty.ProbingWSS {
		record.beginWSS(current.Revision)
		if mapped && !record.bindWSS(s, peer, side, q, now, recovery) {
			return directSignalReply{}, reject
		}
		record.wss.present(&result, current.Mode, side, false, now)
		if usingLAN {
			result.LAN = &lanAddress
		}
	} else {
		issue := !q.skipChallenge && (q.Action == "probe" || both && q.Action == "consent") &&
			current.Mode == directparty.Direct && parentTeam.coordinator.CanChallenge(current, q.Peer, now)
		record.presentation(&result, current.Mode, side, issue, now)
		if current.Mode == directparty.Direct && record.ip6.selected {
			record.hint6(s, peer, side, q, now, current.Expires, true)
		}
	}
	return result, nil
}

var (
	errSignalCapacity = errors.New("signaling roster limit")
	errRosterChanged  = errors.New("changed team requires a new epoch")
	errRosterSmall    = errors.New("incomplete team")
)

func (lab *directController) team(id directparty.Team, all map[uint32]Member, sessions map[uint32]*relaySession, now time.Time) (*directTeam, error) {
	if now.Sub(lab.lastSweep) >= time.Second {
		live := make(map[directparty.Team]bool, len(lab.teams))
		for _, row := range all {
			if row.Active {
				live[directparty.Team{Scope: row.Scope, Epoch: row.Epoch}] = true
			}
		}
		for key := range lab.teams {
			if !live[key] {
				delete(lab.teams, key)
			}
		}
		lab.lastSweep = now
	}
	if existing := lab.teams[id]; existing != nil {
		if !sameDirectRoster(id, existing.roster, all) {
			return nil, errRosterChanged
		}
		return existing, nil
	}
	roster := make(map[uint32]struct{}, 4)
	members := make([]directparty.Member, 0, 4)
	for member, row := range all {
		if row.Active && row.Scope == id.Scope && row.Epoch == id.Epoch {
			s := sessions[member]
			members = append(members, directparty.Member{ID: member, Direct: s != nil && s.directSource.IsValid(), DirectWSS: lab.negotiatedWSS(s)})
			roster[member] = struct{}{}
			if len(members) > 4 {
				return nil, errors.New("unsupported party size")
			}
		}
	}
	if len(members) < 2 {
		return nil, errRosterSmall
	}
	// Reclaim only records absent from this same authoritative snapshot.
	// Keep the periodic sweep schedule and the original capacity check.
	limit := max(1, len(sessions)/2)
	if len(lab.teams) >= limit {
		live := make(map[directparty.Team]bool, len(lab.teams))
		for _, row := range all {
			if row.Active {
				live[directparty.Team{Scope: row.Scope, Epoch: row.Epoch}] = true
			}
		}
		for old := range lab.teams {
			if !live[old] {
				delete(lab.teams, old)
			}
		}
		if len(lab.teams) >= limit {
			return nil, errSignalCapacity
		}
	}
	coordinator, err := directparty.New(directProbeDeadline, directConsentLease)
	if err != nil {
		return nil, err
	}
	if err = coordinator.BeginScoped(id, members, now, func(pair directparty.Pair) bool {
		a, b := sessions[pair.Low], sessions[pair.High]
		return !wantPublic(a, b) || autoPublicListener(a, b) != nil
	}); err != nil {
		return nil, err
	}
	team := &directTeam{
		coordinator: coordinator,
		roster:      roster,
		pairs:       make(map[directparty.Pair]*directSignalingPair, 6),
		wire:        make(map[directparty.Pair]*managedRelayPair, 6),
	}
	lab.teams[id] = team
	return team, nil
}

func sameDirectRoster(id directparty.Team, roster map[uint32]struct{}, all map[uint32]Member) bool {
	count := 0
	for member, row := range all {
		if row.Active && row.Scope == id.Scope && row.Epoch == id.Epoch {
			if _, exists := roster[member]; !exists {
				return false
			}
			count++
		}
	}
	return count == len(roster)
}

func (p *directSignalingPair) recordProbe(q directSignalRequest, me uint32, side int, source netip.Addr, view directparty.View) bool {
	return p.recordProbeProfile(q, me, side, source, view, false)
}
func (p *directSignalingPair) recordProbeProfile(q directSignalRequest, me uint32, side int, source netip.Addr, view directparty.View, mapped bool) bool {
	if q.ICE == nil {
		return true
	}
	if q.Revision != view.Revision || !directICEValidProfile(q.ICE, p.attempt, me, q.Peer, source, mapped) {
		return false
	}
	if p.signals[side] != nil {
		return reflect.DeepEqual(p.signals[side], q.ICE)
	}
	if view.Mode != directparty.Probing {
		return false
	}
	p.signals[side] = q.ICE
	if p.signals[0] != nil && p.signals[1] != nil {
		p.key = randomHex(32)
		p.probe = [2]string{randomHex(16), randomHex(16)}
	}
	return true
}

func directReceiptMatches(want, reported string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(want), []byte(reported)) == 1
}

func newDirectSignalReply(peer uint32, v directparty.View, authorityUntil, now time.Time) directSignalReply {
	mode := "relay"
	switch v.Mode {
	case directparty.Probing:
		mode = "probing"
	case directparty.Installing:
		mode = "installing"
	case directparty.Direct:
		mode = "direct"
	case directparty.ProbingWSS:
		mode = "probing_wss"
	case directparty.InstallingWSS:
		mode = "installing_wss"
	case directparty.DirectWSS:
		mode = "direct_wss"
	case directparty.LegacyRelay:
		mode = "legacy"
	case directparty.RelayUDP:
		mode = "relay_udp"
	}
	expires := authorityUntil
	if !v.Expires.IsZero() && v.Expires.Before(expires) {
		expires = v.Expires
	}
	return directSignalReply{
		Peer: peer, Scope: v.Team.Scope, Epoch: v.Team.Epoch, Revision: v.Revision, Mode: mode,
		ValidForMS: max(0, expires.Sub(now).Milliseconds()),
	}
}

func (p *directSignalingPair) presentation(result *directSignalReply, mode directparty.Mode, side int, read bool, now time.Time) {
	result.Attempt = p.attempt
	if p.key == "" {
		return
	}
	result.ICE, result.Key = p.signals[1-side], p.key
	switch mode {
	case directparty.Probing:
		result.Receipt = p.probe[side]
	case directparty.Direct:
		if read && (p.consent[side].at.IsZero() || now.Sub(p.consent[side].at) >= directReceiptTTL) {
			p.consent[side] = directReceipt{randomHex(16), now}
		}
		if now.Sub(p.consent[side].at) < directReceiptTTL {
			result.Receipt = p.consent[side].value
		}
	}
}
