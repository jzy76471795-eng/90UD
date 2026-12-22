package main

import "time"

const scopedSelectionCapacity = 32
const scopedSelectionAfterFailure = 6

type scopedSelectionEvent struct {
	RequestMS      int64  `json:"request_ms"`
	DecisionMS     int64  `json:"decision_ms"`
	PreviousAgeMS  int64  `json:"previous_age_ms"`
	LastUDPProofMS int64  `json:"last_udp_proof_age_ms"`
	ExtendedBefore bool   `json:"extended_before"`
	Result         string `json:"result"`
}

type scopedSelectionTimeline struct {
	events    []scopedSelectionEvent
	firstFail *int64
	following int
}

type scopedSelectionSnapshot struct {
	Current        []scopedSelectionEvent `json:"records"`
	FirstFailureMS *int64                 `json:"first_selection_expiry_ms,omitempty"`
}

func (l *nativeAuditLease) memberIndex(member uint32) (int, bool) {
	if l.first == member {
		return 0, true
	}
	return 1, l.second == member
}

func (a *scopedNativeAudit) active(member uint32, at time.Time) *nativeAuditLease {
	l := a.current.Load()
	if l == nil || at.Before(l.started) || !at.Before(l.until) {
		return nil
	}
	if _, ok := l.memberIndex(member); !ok {
		return nil
	}
	return l
}

func evidenceAgeMS(at, previous time.Time) int64 {
	if previous.IsZero() {
		return -1
	}
	return at.Sub(previous).Milliseconds()
}

// Called inside the selection operation's existing UDP lock. TCP authentication
// and UDP proof validity still use the original route state and timestamps.
func (l *nativeAuditLease) selectionEvent(request, decision time.Time, udp *sessionUDP) scopedSelectionEvent {
	return scopedSelectionEvent{
		RequestMS:      request.Sub(l.started).Milliseconds(),
		DecisionMS:     decision.Sub(l.started).Milliseconds(),
		PreviousAgeMS:  evidenceAgeMS(decision, udp.selectedAt),
		LastUDPProofMS: evidenceAgeMS(decision, udp.lastReceive),
		ExtendedBefore: udp.extendedSelection,
	}
}

func (l *nativeAuditLease) noteSelection(member uint32, event scopedSelectionEvent) {
	index, ok := l.memberIndex(member)
	if !ok || event.DecisionMS < 0 || event.DecisionMS >= l.until.Sub(l.started).Milliseconds() {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	row := &l.selection[index]
	if row.firstFail != nil && event.DecisionMS >= *row.firstFail {
		if row.following >= scopedSelectionAfterFailure {
			return
		}
		row.following++
	}
	if len(row.events) == scopedSelectionCapacity {
		copy(row.events, row.events[1:])
		row.events = row.events[:scopedSelectionCapacity-1]
	}
	row.events = append(row.events, event)
}

func (l *nativeAuditLease) noteFirstSelectionFailure(member uint32, at time.Time) {
	index, ok := l.memberIndex(member)
	if !ok || at.Before(l.started) || !at.Before(l.until) {
		return
	}
	value := at.Sub(l.started).Milliseconds()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.selection[index].firstFail == nil {
		l.selection[index].firstFail = &value
	}
}

// Caller holds the audit lock. Role labels are positional and identifiers stay private.
func (l *nativeAuditLease) selectionSnapshots() map[string]scopedSelectionSnapshot {
	views := make(map[string]scopedSelectionSnapshot, 2)
	for i, name := range [...]string{"first", "second"} {
		row := l.selection[i]
		views[name] = scopedSelectionSnapshot{
			Current:        append([]scopedSelectionEvent{}, row.events...),
			FirstFailureMS: row.firstFail,
		}
	}
	return views
}
