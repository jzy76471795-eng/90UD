package main

import "time"

// No waiting on a report: keep runs independently whenever the last
// acknowledged report is missing, late or belongs to a different binding.
func (e *edgeClient) reportKeepFence(report nativeReport) pilotFence {
	for _, f := range e.pilotSnapshots() {
		if f.context == report.Context && f.socket == report.Socket && f.view == report.Installed &&
			f.node.NativePort == report.Port && f.node.Actor == report.Actor {
			return f
		}
	}
	return pilotFence{}
}

// Bind a combined acknowledgement to the entire current set of player routes.
// Always lock mu before pilotLeaseMu. No network operations under either lock.
type reportRoute struct {
	node    *edgeRoute
	version uint64
	mode    partyWireMode
}
type reportAttempt struct {
	seq    uint64
	fence  pilotFence
	routes [3]reportRoute
	ready  bool
}

func (e *edgeClient) reportReadyLocked(f pilotFence, now time.Time) bool {
	const tick = 400 * time.Millisecond
	if !e.cfg.peerOnly || e.pilotWSSDown.Load() || !f.currentLocked(e, now) ||
		e.deadline.Sub(now) <= tick || len(e.nodes) > 3 {
		return false
	}
	for _, n := range e.nodes {
		if n == nil || n.handoff != nil || n.cutGate != nil || n.partyWire.mode == partyWireWaiting ||
			(!n.partyWire.until.IsZero() && n.partyWire.until.Sub(now) <= tick) {
			return false
		}
	}
	return true
}
func (a reportAttempt) matchesLocked(e *edgeClient, now time.Time) bool {
	if !a.ready || !e.reportReadyLocked(a.fence, now) {
		return false
	}
	for i := 0; i < a.fence.routes; i++ {
		r := a.routes[i]
		if r.node == nil || e.nodes[r.node.Route.Member] != r.node ||
			r.node.partyWire.revision != r.version || r.node.partyWire.mode != r.mode {
			return false
		}
	}
	return true
}
func (e *edgeClient) beginReportAttempt(f pilotFence, now time.Time) reportAttempt {
	e.mu.RLock()
	defer e.mu.RUnlock()
	e.pilotLeaseMu.Lock()
	defer e.pilotLeaseMu.Unlock()
	a := reportAttempt{seq: e.reportPending.seq + 1, fence: f, ready: e.reportReadyLocked(f, now)}
	if a.ready {
		i := 0
		for _, n := range e.nodes {
			a.routes[i] = reportRoute{n, n.partyWire.revision, n.partyWire.mode}
			i++
		}
	}
	// A missing or failed response must not let a previous report skip a keep.
	e.reportLeaseUntil = time.Time{}
	e.reportLeaseFence = pilotFence{}
	e.reportPending = a
	return a
}
func (e *edgeClient) confirmReportAttempt(a reportAttempt, start, now time.Time) {
	if start.IsZero() || now.Before(start) || now.Sub(start) > 350*time.Millisecond {
		return
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	e.pilotLeaseMu.Lock()
	defer e.pilotLeaseMu.Unlock()
	if a != e.reportPending || !a.matchesLocked(e, now) || !e.reportLeaseUntil.IsZero() {
		return
	}
	until := start.Add(pilotIndependentWindow)
	e.reportLeaseUntil, e.reportLeaseFence = until, a.fence
	if until.After(e.pilotLeaseUntil) {
		e.pilotLeaseUntil = until
	}
}
func (e *edgeClient) reportCoversKeep(now time.Time) bool {
	if !e.cfg.peerOnly || e.pilotWSSDown.Load() {
		return false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	e.pilotLeaseMu.Lock()
	defer e.pilotLeaseMu.Unlock()
	return e.reportLeaseUntil.Sub(now) > 1250*time.Millisecond && e.reportPending.matchesLocked(e, now)
}
