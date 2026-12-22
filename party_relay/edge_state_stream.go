package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"time"
)

const (
	edgeStateStreamPath    = "/v1/edge/state-stream"
	edgeStateStreamHeader  = "X-Relay-State-Stream"
	edgeStateStreamProfile = "changes-v1"
	partyStreamHeader      = "X-Relay-State-Party"
	partyStreamProfile     = "changes-party-v1"
	standaloneStreamHeader = "X-Relay-Standalone-State"
	edgeStateStreamLease   = 750 * time.Millisecond
	edgeStateStreamTick    = 100 * time.Millisecond
	// A tick near the 300ms mark may arrive just ahead of a wall-clock
	// comparison. Leave margin so it doesn't defer to the fourth tick.
	edgeStateStreamBeat = 3*edgeStateStreamTick - 25*time.Millisecond
)

type stateStreamUpdate struct {
	View     json.RawMessage `json:"view"`
	Policies http.Header     `json:"policies"`
}

type stateStreamFrame struct {
	Issued int64              `json:"t"`
	Update *stateStreamUpdate `json:"update,omitempty"`
}

func (v *service) serveStateStream(w http.ResponseWriter, r *http.Request, s *relaySession, body []byte) {
	profile, maxPeers := edgeStateStreamProfile, 1
	if s.partyStateStream.Load() {
		profile, maxPeers = partyStreamProfile, 3
	}
	if r.Method != http.MethodPost || len(body) != 0 || r.ProtoMajor != 2 ||
		r.TLS.NegotiatedProtocol != "h2" || !s.stateStreamEnabled.Load() ||
		len(r.Header.Values(edgeStateStreamHeader)) != 1 || r.Header.Get(edgeStateStreamHeader) != profile {
		response(w, http.StatusBadRequest, map[string]any{"error": "unsupported state stream profile"})
		return
	}
	if !v.stateStreamRosterAllowed(s.grant.Member, maxPeers, time.Now()) {
		response(w, http.StatusConflict, map[string]any{"error": "party size exceeds negotiated stream profile"})
		return
	}
	if !s.stateStreaming.CompareAndSwap(false, true) {
		response(w, http.StatusConflict, map[string]any{"error": "session already subscribed"})
		return
	}
	defer s.stateStreaming.Store(false)
	select {
	case v.stateStreams <- struct{}{}:
		defer func() { <-v.stateStreams }()
	default:
		response(w, http.StatusServiceUnavailable, map[string]any{"error": "state stream capacity"})
		return
	}

	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Now().Add(edgeStateStreamLease)); err != nil {
		response(w, http.StatusServiceUnavailable, map[string]any{"error": "state stream deadline unavailable"})
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(edgeStateStreamHeader, profile)
	const rotate = "X-Relay-Stream-Rotation"
	canRotate := s.peerOnly && len(r.Header.Values(rotate)) == 1 && r.Header.Get(rotate) == "v1"
	if canRotate {
		w.Header().Add("Trailer", rotate)
	}
	encoder := json.NewEncoder(w)
	tick := time.NewTicker(edgeStateStreamTick)
	defer tick.Stop()
	expiry := time.NewTimer(2 * time.Minute)
	defer expiry.Stop()
	var lastSent time.Time
	var previous [sha256.Size]byte
	for {
		now := time.Now()
		if v.closing.Load() || !s.edgeControlAlive(now) || !v.stateStreamRosterAllowed(s.grant.Member, maxPeers, now) {
			return
		}
		// Include transport and probe policies in the identity. Time-based
		// expiry is observed even if the authority stops sending snapshots.
		policies := http.Header{}
		at := time.Now()
		raw, _, peers := v.edgeStateResponse(policies, r.Header, s)
		// The roster can change after the admission check. Bound the
		// exact snapshot being sent, even during a concurrent join.
		if peers > maxPeers {
			return
		}
		policyJSON, err := json.Marshal(policies)
		if err != nil {
			return
		}
		digest := sha256.Sum256(bytes.Join([][]byte{policyJSON, raw}, nil))
		update := lastSent.IsZero() || digest != previous
		if update || at.Sub(lastSent) >= edgeStateStreamBeat {
			frame := stateStreamFrame{Issued: at.UnixMilli()}
			if update {
				frame.Update = &stateStreamUpdate{View: raw, Policies: policies}
			}
			if controller.SetWriteDeadline(time.Now().Add(edgeStateStreamLease)) != nil ||
				encoder.Encode(frame) != nil || controller.Flush() != nil {
				return
			}
			v.edgeStateStreamFrames.Add(1)
			lastSent, previous = at, digest
		}
		// Send the final empty view before freeing a standalone slot. Solo
		// clients then use the existing low-frequency state poller.
		if peers == 0 && s.standaloneStream.Load() {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-expiry.C:
			if canRotate {
				w.Header().Set(rotate, "v1")
			}
			return
		case <-tick.C:
		}
	}
}

func (v *service) stateStreamRosterAllowed(member uint32, maxPeers int, now time.Time) bool {
	a := v.registry.authority
	a.mu.RLock()
	defer a.mu.RUnlock()
	mine := a.members[member]
	if !mine.Active || !now.Before(a.expires) || now.Sub(a.heartbeat) >= 3*time.Second {
		return true
	}
	peers := 0
	for id, row := range a.members {
		if id != member && row.Active && row.Scope == mine.Scope && row.Epoch == mine.Epoch {
			peers++
			if peers > maxPeers {
				return false
			}
		}
	}
	return true
}
