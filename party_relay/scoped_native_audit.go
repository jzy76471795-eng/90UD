package main

import (
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const scopedNativeAuditRoute = "/v1/control/diagnostics/native-payload"

type scopedNativeAudit struct {
	current atomic.Pointer[nativeAuditLease]
}

type nativeAuditLease struct {
	first, second  uint32
	scope, epoch   uint64
	started, until time.Time
	mu             sync.Mutex
	live           [2]*payloadAudit
	final          [2]map[string]uint64
	selection      [2]scopedSelectionTimeline
}

func (a *scopedNativeAudit) observe(p Packet) {
	lease := a.current.Load()
	if lease == nil || p.At.Before(lease.started) || !p.At.Before(lease.until) ||
		p.H.Kind != 1 || p.H.Scope != lease.scope || p.H.Epoch != lease.epoch {
		return
	}
	direction := 0
	switch {
	case p.H.Source == lease.first && p.H.Target == lease.second:
	case p.H.Source == lease.second && p.H.Target == lease.first:
		direction = 1
	default:
		return
	}
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if counts := lease.live[direction]; counts != nil {
		counts.observe(p)
	}
}

func (l *nativeAuditLease) finish() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, counts := range l.live {
		if counts != nil {
			l.final[i] = counts.summary()
			l.live[i] = nil
		}
	}
}

func (l *nativeAuditLease) report(now time.Time) map[string]any {
	if !now.Before(l.until) {
		l.finish()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	counts := l.final
	for i, row := range l.live {
		if row != nil {
			counts[i] = row.summary()
		}
	}
	return map[string]any{
		"active": l.live[0] != nil, "start": l.started.UTC(), "end": l.until.UTC(),
		"first_to_second": counts[0], "second_to_first": counts[1],
		"udp_selection_timing": l.selectionSnapshots(),
	}
}

func (a *scopedNativeAudit) start(first, second uint32, scope, epoch uint64, duration time.Duration, now time.Time) (*nativeAuditLease, bool) {
	old := a.current.Load()
	if old != nil && now.Before(old.until) {
		return nil, false
	}
	lease := &nativeAuditLease{
		first: first, second: second, scope: scope, epoch: epoch,
		started: now, until: now.Add(duration), live: [2]*payloadAudit{{}, {}},
	}
	if !a.current.CompareAndSwap(old, lease) {
		return nil, false
	}
	time.AfterFunc(duration, lease.finish)
	time.AfterFunc(duration+5*time.Minute, func() { a.current.CompareAndSwap(lease, nil) })
	return lease, true
}

func (v *service) scopedNativeAuditRequest(w http.ResponseWriter, r *http.Request, body []byte) {
	now := time.Now()
	if r.Method == http.MethodGet {
		if lease := v.scopedAudit.current.Load(); lease != nil {
			response(w, 200, lease.report(now))
			return
		}
		response(w, 404, map[string]any{"error": "no recent diagnostic sample"})
		return
	}
	if r.Method != http.MethodPost {
		response(w, 405, map[string]any{"error": "unsupported diagnostic method"})
		return
	}
	var request struct {
		Members  []uint32 `json:"member_ids"`
		Duration int      `json:"duration_seconds"`
	}
	if strictJSON(body, &request) != nil || len(request.Members) != 2 ||
		request.Members[0] == 0 || request.Members[1] == 0 || request.Members[0] == request.Members[1] ||
		request.Duration < 10 || request.Duration > 120 {
		response(w, 400, map[string]any{"error": "two distinct members and a 10 to 120 second duration required"})
		return
	}
	a := v.registry.authority
	a.mu.RLock()
	first, second := a.members[request.Members[0]], a.members[request.Members[1]]
	valid := now.Before(a.expires) && now.Sub(a.heartbeat) < 3*time.Second &&
		first.Active && second.Active && first.Scope != 0 && first.Epoch != 0 &&
		first.Scope == second.Scope && first.Epoch == second.Epoch
	a.mu.RUnlock()
	if !valid {
		response(w, 409, map[string]any{"error": "test members need a common active relay route"})
		return
	}
	lease, ok := v.scopedAudit.start(first.ID, second.ID, first.Scope, first.Epoch,
		time.Duration(request.Duration)*time.Second, now)
	if !ok {
		response(w, 409, map[string]any{"error": "a diagnostic sample is already active"})
		return
	}
	response(w, 200, lease.report(now))
}
