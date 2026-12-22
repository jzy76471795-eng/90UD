package main

import "time"

func standaloneNativeACK(body []byte) bool {
	if len(body) < 8 || body[0] != 0 || len(body) != 8+int(body[6])/8 {
		return false
	}
	var one [1]ackDiagnosticRecord
	_, ok := parseACKDiagnosticDatagram(body, &[32]byte{}, one[:0])
	return ok
}

// An in-process capability references precisely one successfully written
// standalone ACK in one local diagnostic window. No sequence-number matching,
// no network field, no automatic completion at UDP write or recvfrom.
// Dequeue and application must be reported on the same monotonic clock.
type nativeACKReceipt struct {
	audit *edgeACKDiagnostic
	index int
}

func (r nativeACKReceipt) queueRead(at time.Time) bool { return r.record(at, false) }
func (r nativeACKReceipt) applied(at time.Time) bool   { return r.record(at, true) }
func (r nativeACKReceipt) record(at time.Time, applied bool) bool {
	d := r.audit
	if d == nil || at.Before(d.start) || !at.Before(d.until) {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.viewInvalidatedMS != nil || r.index < 0 || r.index >= len(d.records) {
		return false
	}
	row := &d.records[r.index]
	if row.kind != 0 || row.fromDFO || at.Before(row.at) {
		return false
	}
	if applied {
		if row.dequeued.IsZero() || !row.consumed.IsZero() || at.Before(row.dequeued) {
			return false
		}
		row.consumed = at
	} else {
		if !row.dequeued.IsZero() {
			return false
		}
		row.dequeued = at
	}
	return true
}
