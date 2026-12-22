package main

import (
	"net/http"
	"sync"
	"time"
)

const independentControlHeader = "X-Relay-Control-Lifetime"
const independentControlProfile = "lease-v1"
const independentControlKeepPath = "/v1/edge/control/keep"
const independentControlWindow = 2 * time.Second
const reportKeepHeader = "X-Relay-Report-Keep"
const reportKeepProfile = "lease-2s-v1"

// Opted-in control authorization has its own monotonic expiration. The old
// media writer and UDP ingress remain bound to their existing transport.
type edgeControlLease struct {
	mu    sync.Mutex
	until time.Time
}

func (l *edgeControlLease) open(now time.Time) {
	l.mu.Lock()
	l.until = now.Add(independentControlWindow)
	l.mu.Unlock()
}

func (l *edgeControlLease) active(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return now.Before(l.until)
}

func (l *edgeControlLease) expired(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.until.IsZero() && !now.Before(l.until)
}

func (l *edgeControlLease) keep(now time.Time, mediaAlive bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.until.IsZero() || (!mediaAlive && !now.Before(l.until)) {
		return false
	}
	l.until = now.Add(independentControlWindow)
	return true
}

func (s *relaySession) edgeControlAlive(now time.Time) bool {
	return !s.closed.Load() && (s.connected.Load() || s.httpsLease.active(now))
}

func (v *service) keepEdgeControl(w http.ResponseWriter, r *http.Request, s *relaySession, body []byte) {
	if r.Method != http.MethodPost || len(body) != 0 || r.Header.Get(independentControlHeader) != independentControlProfile {
		response(w, http.StatusBadRequest, map[string]any{"error": "current control profile required"})
		return
	}
	reg := v.registry
	reg.mu.RLock()
	accepted := v.keepCurrentLocked(s)
	reg.mu.RUnlock()
	if !accepted {
		response(w, http.StatusConflict, map[string]any{"error": "current game binding required"})
		return
	}
	w.Header().Set(independentControlHeader, independentControlProfile)
	response(w, http.StatusOK, map[string]any{"valid_for_ms": independentControlWindow.Milliseconds()})
}

// Both paths require the same current registry entry and signed game view.
// Caller holds the registry lock. Never extend a detached, expired lease.
func (v *service) keepCurrentLocked(s *relaySession) bool {
	reg := v.registry
	a := reg.authority
	a.mu.RLock()
	defer a.mu.RUnlock()
	now := time.Now()
	// A detached worker may renew control only while the signed game roster
	// still owns its live actor and the native report is current.
	member := a.members[s.grant.Member]
	return reg.byID[s.grant.Member] == s && s.edgeControlAlive(now) &&
		member.Active && now.Before(a.expires) && now.Sub(a.heartbeat) < 3*time.Second &&
		directNativePresented(s, reg.view, now) && s.httpsLease.keep(now, s.connected.Load())
}

func (v *service) reportKeepLocked(w http.ResponseWriter, r *http.Request, s *relaySession) {
	if v.peerOnly && v.independentControl && s.peerOnly && s.connected.Load() &&
		r.ProtoMajor == 2 && r.TLS != nil && r.TLS.NegotiatedProtocol == "h2" &&
		len(r.Header.Values(reportKeepHeader)) == 1 && r.Header.Get(reportKeepHeader) == reportKeepProfile &&
		v.keepCurrentLocked(s) {
		w.Header().Set(reportKeepHeader, reportKeepProfile)
	}
}
