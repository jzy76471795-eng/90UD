package main

import (
	"sync"
	"time"
)

// Exactly one reason per datagram counted by udp_rejected. Anonymous admission
// limits still belong solely to udp_limited. No per-session diagnostics here.
type udpRejectReason uint8

const (
	udpRejectOther udpRejectReason = iota
	udpRejectMalformedHeader
	udpRejectMappingChallenge
	udpRejectChallengeUnverified
	udpRejectChallengeExpired
	udpRejectChallengeState
	udpRejectSession
	udpRejectEndpoint
	udpRejectUnverifiedFrame
	udpRejectAuthenticatedFrame
	udpRejectPeerOnly
	udpRejectAuthorityExpired
	udpRejectRetiredEpoch
	udpRejectStaleEpoch
	udpRejectPending
	udpRejectUnauthorized
	udpRejectWrongCarrier
	udpRejectFailedPath
	udpRejectSourceRate
	udpRejectRecipient
	udpRejectRouteChanged
	udpRejectQueue
	udpRejectProbeQueue
	udpRejectManagedSession
	udpRejectManagedRoute
	udpRejectManagedSelection
	udpRejectProbeSize
	udpRejectOutput
	udpRejectOutputExpired
	udpRejectCount
)

var udpRejectLabels = [udpRejectCount]string{
	udpRejectOther:               "other",
	udpRejectMalformedHeader:     "malformed_header",
	udpRejectMappingChallenge:    "mapping_challenge_rejected",
	udpRejectChallengeUnverified: "challenge_unverified",
	udpRejectChallengeExpired:    "challenge_expired",
	udpRejectChallengeState:      "challenge_state_rejected",
	udpRejectSession:             "session_unavailable_or_mismatch",
	udpRejectEndpoint:            "endpoint_unconfirmed_or_changed",
	udpRejectUnverifiedFrame:     "frame_unverified",
	udpRejectAuthenticatedFrame:  "authenticated_frame_invalid",
	udpRejectPeerOnly:            "peer_only_media_blocked",
	udpRejectAuthorityExpired:    "authority_expired",
	udpRejectRetiredEpoch:        "route_retired_epoch",
	udpRejectStaleEpoch:          "route_stale_epoch",
	udpRejectPending:             "route_pending",
	udpRejectUnauthorized:        "route_unauthorized",
	udpRejectWrongCarrier:        "wrong_carrier",
	udpRejectFailedPath:          "fixed_attempt_failed",
	udpRejectSourceRate:          "source_rate",
	udpRejectRecipient:           "recipient_unavailable",
	udpRejectRouteChanged:        "route_changed_after_validation",
	udpRejectQueue:               "queue_unavailable",
	udpRejectProbeQueue:          "probe_queue_unavailable",
	udpRejectManagedSession:      "managed_session_unavailable",
	udpRejectManagedRoute:        "managed_pair_not_current",
	udpRejectManagedSelection:    "managed_selection_not_current",
	udpRejectProbeSize:           "detached_probe_size",
	udpRejectOutput:              "output_failed",
	udpRejectOutputExpired:       "output_expired",
}

type udpRejections struct {
	mu       sync.Mutex
	byReason [udpRejectCount]uint64
}

func (u *relayUDP) reject(reason udpRejectReason) {
	u.rejections.mu.Lock()
	u.rejections.byReason[reason]++
	u.rejected.Add(1)
	u.rejections.mu.Unlock()
}

func (u *relayUDP) rejectionSummary() (uint64, map[string]uint64) {
	u.rejections.mu.Lock()
	counts, total := u.rejections.byReason, u.rejected.Load()
	u.rejections.mu.Unlock()
	result := make(map[string]uint64, len(counts))
	for i, value := range counts {
		result[udpRejectLabels[i]] = value
	}
	return total, result
}

// Called only after authentication and a failed permitsLocked check, under
// the same read lock and at the same instant. Never authorize via diagnostics.
// A tombstone proves the generation is retired, not why the team changed.
func (a *Authority) deniedUDPRouteLocked(h Header, now time.Time) udpRejectReason {
	if a.version != 0 && (!now.Before(a.expires) || now.Sub(a.heartbeat) >= 3*time.Second) {
		return udpRejectAuthorityExpired
	}
	if h.Source == h.Target || h.Epoch == 0 {
		return udpRejectUnauthorized
	}
	if h.Epoch <= a.tombstones[h.Source] || h.Epoch <= a.tombstones[h.Target] {
		return udpRejectRetiredEpoch
	}
	if h.Epoch < a.members[h.Source].Epoch || h.Epoch < a.members[h.Target].Epoch {
		return udpRejectStaleEpoch
	}
	from, to := a.pending[h.Source], a.pending[h.Target]
	if from.ID != 0 && to.ID != 0 && from.Scope == h.Scope && to.Scope == h.Scope &&
		from.Epoch == h.Epoch && to.Epoch == h.Epoch {
		return udpRejectPending
	}
	return udpRejectUnauthorized
}
