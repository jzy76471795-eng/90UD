package main

import (
	"encoding/binary"
	"time"
)

const maxNativeRetirements = 256

// This is the only part exported in the optional local report. All references,
// slot numbers, raw ACKs, sequence numbers and timestamps stay process-local.
type nativeConsumerCounts struct {
	Timing        uint64    `json:"rejected_clock_order"`
	Standalone    uint64    `json:"standalone_ack_local_writes"`
	Dequeued      uint64    `json:"validated_dequeues"`
	NoRemoval     uint64    `json:"dequeued_no_removal"`
	Removed       uint64    `json:"validated_sequence_deletions"`
	Multiple      uint64    `json:"multiple_deletion_acks"`
	AmbiguousACK  uint64    `json:"rejected_ambiguous_ack"`
	AmbiguousData uint64    `json:"rejected_sequence_reuse"`
	Missing       uint64    `json:"rejected_missing_data"`
	WrongSlot     uint64    `json:"rejected_slot"`
	Invalid       uint64    `json:"rejected_invalid_report"`
	Overflow      uint64    `json:"evidence_capacity_exceeded"`
	LocalToQueue  [9]uint64 `json:"local_write_to_dequeue_ms_buckets"`
	QueueToDelete [9]uint64 `json:"dequeue_to_delete_ms_buckets"`
}
type nativeDeletion struct {
	seq  uint32
	when time.Time
}
type nativeReceiptBatch struct {
	slot  byte
	read  time.Time
	total int
	items []nativeDeletion
}
type nativeRetirements struct {
	read    time.Time
	slot    byte
	applied map[uint32]time.Time
}

func (s *nativeEventSession) removePending(i int) {
	copy(s.pending[i:], s.pending[i+1:])
	last := len(s.pending) - 1
	s.pending[last] = nativeEventACK{}
	s.pending = s.pending[:last]
}
func (d *edgeACKDiagnostic) noteConsumerOverflow() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed {
		d.consumer.Overflow++
	}
}

// A fragment is one to three (sequence, deletion FILETIME) pairs. Require
// contiguous ordinal positions. Only the last frame may commit the batch.
func (b *nativeReceiptBatch) appendFrame(q nativeEventFrame, now time.Time) bool {
	if q.Size < 12 || q.Size > 36 || q.Size%12 != 0 || q.Room != 0 || q.First != uint64(len(b.items)) || q.Second != uint64(b.total) ||
		b.total < 1 || b.total > maxNativeRetirements || len(b.items)+int(q.Size)/12 > b.total {
		return false
	}
	for _, padding := range q.Data[q.Size:] {
		if padding != 0 {
			return false
		}
	}
	prev := b.read
	if n := len(b.items); n != 0 {
		prev = b.items[n-1].when
	}
	for off := 0; off < int(q.Size); off += 12 {
		seq := binary.LittleEndian.Uint32(q.Data[off:])
		when := eventTime(binary.LittleEndian.Uint64(q.Data[off+4:]))
		if when.Before(prev) || when.After(now) {
			return false
		}
		b.items = append(b.items, nativeDeletion{seq, when})
		prev = when
	}
	return true
}

// Legacy NEV2 3/4 reports only its first successful deletion.
func (t nativeACKReceipt) retired(seq uint32, read, applied, now time.Time) bool {
	return t.commitNative(&nativeReceiptBatch{slot: 255, read: read, total: 1, items: []nativeDeletion{{seq, applied}}}, now)
}

func sameNativeACK(a, b ackDiagnosticRecord) bool {
	return !b.fromDFO && b.kind == 0 && a.slot == b.slot && a.sequence == b.sequence && a.bits == b.bits && a.bitmap == b.bitmap
}

// Reject duplicate content before evaluating timestamp order: identical
// standalone writes have no unique connection to the application's read.
func (t nativeACKReceipt) uniqueAtClaim(read, now time.Time) bool {
	d := t.audit
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.viewInvalidatedMS != nil || t.index < 0 || t.index >= len(d.records) {
		return false
	}
	a := d.records[t.index]
	for i, r := range d.records {
		if i != t.index && sameNativeACK(a, r) {
			d.consumer.AmbiguousACK++
			return false
		}
	}
	if read.Before(a.at) || read.After(now) || !now.Before(d.until) {
		d.consumer.Timing++
		return false
	}
	return true
}

func (t nativeACKReceipt) commitNative(batch *nativeReceiptBatch, now time.Time) bool {
	d := t.audit
	if d == nil || batch == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.viewInvalidatedMS != nil || t.index < 0 || t.index >= len(d.records) {
		return false
	}
	a := &d.records[t.index]
	c := &d.consumer
	if a.kind != 0 || a.fromDFO || a.native != nil || !a.dequeued.IsZero() || !a.consumed.IsZero() ||
		batch.total != len(batch.items) || batch.total < 0 || batch.total > maxNativeRetirements ||
		batch.read.Before(a.at) || batch.read.After(now) || !now.Before(d.until) {
		c.Invalid++
		return false
	}
	if d.totalRetired+batch.total > ackDiagnosticMaxRecords {
		c.Overflow++
		return false
	}
	slots := d.slots[0]
	if d.autoSlots {
		var directions [2]ackDiagnosticDirection
		slots = inferACKSlots(d.records, [2]*ackDiagnosticDirection{&directions[0], &directions[1]})[0]
		if directions[0].UnresolvedDataSlot || directions[0].UnresolvedReverseACKSlot {
			c.WrongSlot++
			return false
		}
	}
	if a.slot != slots.reverseAck || batch.slot != 255 && batch.slot != slots.data {
		c.WrongSlot++
		return false
	}
	evidence := &nativeRetirements{read: batch.read, slot: slots.data, applied: make(map[uint32]time.Time, batch.total)}
	prior := batch.read
	for _, item := range batch.items {
		if item.when.Before(prior) || item.when.After(now) || !a.confirms(item.seq) || !evidence.applied[item.seq].IsZero() {
			c.Invalid++
			return false
		}
		evidence.applied[item.seq] = item.when
		prior = item.when
	}
	seen := make(map[uint32][16]byte, batch.total)
	for i, row := range d.records {
		if i != t.index && sameNativeACK(*a, row) {
			c.AmbiguousACK++
			return false
		}
		if _, wanted := evidence.applied[row.sequence]; !wanted || !row.fromDFO || row.kind != 1 {
			continue
		}
		if row.slot != slots.data {
			c.WrongSlot++
			return false
		}
		if prev, ok := seen[row.sequence]; ok && prev != row.digest {
			c.AmbiguousData++
			return false
		}
		if !row.at.After(a.at) {
			seen[row.sequence] = row.digest
		}
	}
	if len(seen) != batch.total {
		c.Missing++
		return false
	}
	a.native = evidence
	d.totalRetired += batch.total
	return true
}

// A later duplicate ACK or ambiguous slot can arrive after the callback.
// Recheck the complete observation window before assigning queue timing.
func validateNativeEvidence(rows []ackDiagnosticRecord, result *edgeACKSummary, slots ackDiagnosticSlots) {
	c := &result.Consumer
	dir := &result.DFOToEdge
	limits := []int64{1, 10, 25, 50, 100, 250, 500, 1000}
	uses := map[uint32]int{}
	for _, row := range rows {
		if row.native != nil {
			for seq := range row.native.applied {
				uses[seq]++
			}
		}
	}
	for i := range rows {
		a := &rows[i]
		obs := a.native
		if obs == nil {
			continue
		}
		for seq := range obs.applied {
			if uses[seq] > 1 {
				c.AmbiguousData++
				a.native = nil
				break
			}
		}
		if a.native == nil {
			continue
		}
		if dir.UnresolvedDataSlot || dir.UnresolvedReverseACKSlot || obs.slot != slots.data || a.slot != slots.reverseAck {
			c.WrongSlot++
			a.native = nil
			continue
		}
		seen := make(map[uint32][16]byte, len(obs.applied))
		for j, b := range rows {
			if i != j && sameNativeACK(*a, b) {
				c.AmbiguousACK++
				a.native = nil
				break
			}
			if b.kind != 1 || !b.fromDFO {
				continue
			}
			if _, ok := obs.applied[b.sequence]; !ok {
				continue
			}
			if b.slot != obs.slot {
				c.WrongSlot++
				a.native = nil
				break
			}
			if old, ok := seen[b.sequence]; ok && old != b.digest {
				c.AmbiguousData++
				a.native = nil
				break
			}
			seen[b.sequence] = b.digest
		}
		if a.native == nil {
			continue
		}
		c.Dequeued++
		if len(obs.applied) == 0 {
			c.NoRemoval++
		}
		if len(obs.applied) > 1 {
			c.Multiple++
		}
		c.Removed += uint64(len(obs.applied))
		c.LocalToQueue[ackDiagnosticBucket(obs.read.Sub(a.at), limits)]++
		for _, when := range obs.applied {
			c.QueueToDelete[ackDiagnosticBucket(when.Sub(obs.read), limits)]++
		}
	}
}
