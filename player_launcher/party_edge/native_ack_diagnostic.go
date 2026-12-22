package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
	"sync"
	"time"
)

const (
	ackDiagnosticMaxDuration = 30 * time.Second
	ackDiagnosticMaxRecords  = 4096
	ackDiagnosticMaxBatch    = 32
	ackDiagnosticMaxSelects  = 64
	ackDiagnosticMaxStateRPC = 128
	dfNativeAckBits          = 245
)

type ackDiagnosticSlots struct {
	data, reverseAck byte
}

type ackDiagnosticRecord struct {
	runStart           bool
	batchID            uint32 // process local, never exported
	reliablePosition   int
	precedingReliable  uint32
	precedingSlot      byte
	native             *nativeRetirements
	dequeued, consumed time.Time
	at                 time.Time
	fromDFO            bool
	kind               byte
	slot               byte
	sequence           uint32
	bits               byte
	bitmap             [31]byte
	digest             [16]byte
}

// The opt-in diagnostic observes successful local I/O and control timing.
// It does not transmit diagnostic frames.
type edgeACKDiagnostic struct {
	consumer                       nativeConsumerCounts
	totalRetired                   int
	node                           *edgeRoute
	path                           pathView
	view                           uint64
	nativeSocket                   uint32
	start, until                   time.Time
	slots                          [2]ackDiagnosticSlots
	autoSlots                      bool
	key                            [32]byte
	mu                             sync.Mutex
	records                        []ackDiagnosticRecord
	selection                      []ackSelectionEvent
	selectionOverflow              uint64
	stateRPC                       []ackStateRPCEvent
	stateRPCOverflow               uint64
	viewInvalidatedMS              *int64
	unparsed, ignoredAfterCapacity uint64
	closed                         bool
}

type ackSelectionEvent struct {
	DueMS     int64  `json:"due_ms"`
	StartMS   int64  `json:"start_ms"`
	ResultMS  *int64 `json:"result_ms,omitempty"`
	AppliedMS *int64 `json:"applied_ms,omitempty"`
	Desired   bool   `json:"desired"`
	Accepted  *bool  `json:"accepted,omitempty"`
}

type ackStateRPCEvent struct {
	StartMS  int64  `json:"start_ms"`
	ResultMS *int64 `json:"result_ms,omitempty"`
	Success  *bool  `json:"success,omitempty"`
}

func (e *edgeClient) activeACKDiagnostic() *edgeACKDiagnostic {
	d := e.ackDiagnostic.Load()
	if d == nil {
		return nil
	}
	e.mu.RLock()
	current := e.nodes[d.node.Route.Member] == d.node && d.matchesLocked(e, d.node)
	e.mu.RUnlock()
	if !current {
		return nil
	}
	return d
}

// Caller holds e.mu after changing the native context, route view, or path failure latch.
func (e *edgeClient) noteACKViewLocked() {
	d := e.ackDiagnostic.Load()
	if d != nil && (e.nodes[d.node.Route.Member] != d.node || !d.matchesLocked(e, d.node)) {
		d.noteViewInvalidation(time.Now())
	}
}

func (d *edgeACKDiagnostic) noteViewInvalidation(at time.Time) {
	if !at.Before(d.until) {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed && d.viewInvalidatedMS == nil {
		offset := max(0, at.Sub(d.start).Milliseconds())
		d.viewInvalidatedMS = &offset
	}
}

func (d *edgeACKDiagnostic) selectionStarted(due, began time.Time, desired bool) int {
	if due.Before(d.start) || !began.Before(d.until) {
		return -1
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.viewInvalidatedMS != nil {
		return -1
	}
	if len(d.selection) >= ackDiagnosticMaxSelects {
		d.selectionOverflow++
		return -1
	}
	index := len(d.selection)
	d.selection = append(d.selection, ackSelectionEvent{DueMS: due.Sub(d.start).Milliseconds(),
		StartMS: began.Sub(d.start).Milliseconds(), Desired: desired})
	return index
}

func (d *edgeACKDiagnostic) selectionFinished(index int, ended, applied time.Time, accepted bool) {
	if index < 0 || !ended.Before(d.until) {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.viewInvalidatedMS != nil {
		return
	}
	elapsed := ended.Sub(d.start).Milliseconds()
	event := &d.selection[index]
	event.ResultMS, event.Accepted = &elapsed, &accepted
	if !applied.IsZero() && applied.Before(d.until) {
		elapsed := applied.Sub(d.start).Milliseconds()
		event.AppliedMS = &elapsed
	}
}

func (d *edgeACKDiagnostic) stateRPCStarted(at time.Time) int {
	if at.Before(d.start) || !at.Before(d.until) {
		return -1
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.viewInvalidatedMS != nil {
		return -1
	}
	if len(d.stateRPC) >= ackDiagnosticMaxStateRPC {
		d.stateRPCOverflow++
		return -1
	}
	index := len(d.stateRPC)
	d.stateRPC = append(d.stateRPC, ackStateRPCEvent{StartMS: at.Sub(d.start).Milliseconds()})
	return index
}

func (d *edgeACKDiagnostic) stateRPCFinished(index int, at time.Time, success bool) {
	if index < 0 || !at.Before(d.until) {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	// A started RPC can still finish during this same window after the
	// recorded view has been invalidated. This is useful for event ordering.
	if d.closed || index >= len(d.stateRPC) {
		return
	}
	resultMS := at.Sub(d.start).Milliseconds()
	d.stateRPC[index].ResultMS = &resultMS
	d.stateRPC[index].Success = &success
}

// Caller holds the normal edge read lock. A changed route, connection context,
// proof failure or replacement native socket can never inherit this sample.
func (d *edgeACKDiagnostic) matchesLocked(e *edgeClient, node *edgeRoute) bool {
	return node == d.node && node.Context == e.native.Context && node.NativePort == e.native.Port &&
		node.Actor == e.native.Actor && e.native.Socket == d.nativeSocket &&
		e.remote.Version == d.view && e.remote.Transport == d.path && e.remote.Active && !e.pathFailed
}

// Parse only complete framing. The tested DFO writes the ACK bitmap at +7,
// MSB-first, and sizes the whole record as 8 + floor(bit count / 8). A
// byte-aligned bit count leaves one unexamined trailing storage byte.
func parseACKDiagnosticDatagram(raw []byte, key *[32]byte, output []ackDiagnosticRecord) ([]ackDiagnosticRecord, bool) {
	if len(raw) == 0 || len(raw) > maxNative {
		return nil, false
	}
	inRun := false
	for len(raw) != 0 {
		row := ackDiagnosticRecord{kind: raw[0], runStart: !inRun}
		inRun = row.kind == 1
		var size int
		switch row.kind {
		case 0:
			if len(raw) < 8 || raw[1] > 9 || raw[6] > dfNativeAckBits {
				return nil, false
			}
			row.slot, row.bits = raw[1], raw[6]
			row.sequence = binary.LittleEndian.Uint32(raw[2:6])
			size = 8 + int(row.bits)/8
			if uint64(row.sequence)+uint64(row.bits) > math.MaxUint32 || size > len(raw) {
				return nil, false
			}
			copy(row.bitmap[:], raw[7:7+(int(row.bits)+7)/8])
		case 1, 2:
			if len(raw) < 9 || raw[7] > 9 {
				return nil, false
			}
			size = 9 + int(binary.LittleEndian.Uint16(raw[5:7]))
			if size <= 9 || size > len(raw) {
				return nil, false
			}
			if row.kind == 2 {
				raw = raw[size:]
				continue // Direct data is not matched against reliable acknowledgments.
			}
			row.slot, row.sequence = raw[7], binary.LittleEndian.Uint32(raw[1:5])
			digest := hmac.New(sha256.New, key[:])
			_, _ = digest.Write(raw[9:size])
			copy(row.digest[:], digest.Sum(nil))
		case 8:
			if len(raw) < 15 || raw[7] > 9 || raw[10] >= raw[9] {
				return nil, false
			}
			length := int(binary.LittleEndian.Uint16(raw[13:15]))
			offset := int(binary.LittleEndian.Uint16(raw[11:13]))
			total := int(binary.LittleEndian.Uint16(raw[5:7]))
			size = 15 + length
			if length == 0 || offset+length > total || size > len(raw) {
				return nil, false
			}
		default:
			return nil, false
		}
		if len(output) == cap(output) {
			return nil, false
		}
		output = append(output, row)
		raw = raw[size:]
	}
	return output, true
}

func (d *edgeACKDiagnostic) observe(at time.Time, fromDFO bool, packet []byte) (receipt nativeACKReceipt) {
	if at.Before(d.start) || !at.Before(d.until) {
		return
	}
	var batch [ackDiagnosticMaxBatch]ackDiagnosticRecord
	rows, valid := parseACKDiagnosticDatagram(packet, &d.key, batch[:0])
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.viewInvalidatedMS != nil {
		return
	}
	if !valid {
		d.unparsed++
		return
	}
	if len(rows)+len(d.records) > ackDiagnosticMaxRecords {
		d.ignoredAfterCapacity++
		return
	}
	batchID := uint32(len(d.records) + 1)
	pos := 0
	var prev uint32
	var previousSlot byte
	for _, row := range rows {
		row.batchID = batchID
		if row.kind == 1 {
			if row.runStart {
				pos = 0
			}
			row.reliablePosition = pos
			row.precedingReliable = prev
			row.precedingSlot = previousSlot
			pos++
			prev, previousSlot = row.sequence, row.slot
		} else {
			pos = 0
		}
		row.at, row.fromDFO = at, fromDFO
		d.records = append(d.records, row)
	}
	// A local write alone does not establish dequeue or application.
	// An opt-in queue owner can return separate evidence via the event pipe.
	if !fromDFO && len(rows) == 1 && rows[0].kind == 0 && len(packet) == 8+int(rows[0].bits)/8 {
		d.consumer.Standalone++
		receipt = nativeACKReceipt{d, len(d.records) - 1}
	}
	return
}

func (r ackDiagnosticRecord) confirms(sequence uint32) bool {
	if sequence < r.sequence {
		return r.sequence-sequence < 1<<31 // Do not infer a wrap across observations.
	}
	offset := sequence - r.sequence
	return offset < uint32(r.bits) && r.bitmap[offset/8]&(0x80>>(offset%8)) != 0
}

type b5Retry struct {
	when                time.Time
	runFirst, tailOfNew bool
	lead                uint32
}
type ackDiagnosticPending struct {
	firstBatch         uint32
	laterRemoval       time.Time
	dequeued, consumed time.Time
	digest             [16]byte
	first, last        time.Time
	ack                time.Time
	retries            []b5Retry
	cumulative         bool
	ambiguous          bool
}

type ackDiagnosticDirection struct {
	RunFirstRepeats             uint64    `json:"repeat_first_in_reliable_run"`
	TailOfNewRepeats            uint64    `json:"repeat_after_first_seen_higher_sequence"`
	OtherRepeats                uint64    `json:"repeat_other_position"`
	UnresolvedRepeats           uint64    `json:"repeat_ack_slot_unknown"`
	DisputedRepeats             uint64    `json:"repeat_removed_due_to_sequence_conflict"`
	LaterRemovals               uint64    `json:"removal_on_later_ack"`
	RetryNoConsumerEvidence     uint64    `json:"after_ack_consumer_unknown"`
	RetryBeforeDequeue          uint64    `json:"after_ack_before_dequeue"`
	RetryBeforeConsumption      uint64    `json:"after_dequeue_before_consumption"`
	RetryAfterConsumption       uint64    `json:"after_ack_consumption"`
	RetryConsumerTie            uint64    `json:"after_ack_consumer_tie"`
	ReliableRecords             uint64    `json:"reliable_records"`
	ReverseACKRecords           uint64    `json:"reverse_ack_records"`
	CumulativeACKMatches        uint64    `json:"cumulative_ack_matches"`
	SelectiveACKMatches         uint64    `json:"selective_ack_matches"`
	FirstObservedACKAfterRepeat uint64    `json:"first_observed_ack_after_repeat"`
	SameBodyRetries             uint64    `json:"same_body_retries"`
	RetryBeforeObservedACK      uint64    `json:"retry_before_observed_ack"`
	RetryAfterObservedACK       uint64    `json:"retry_after_observed_ack"`
	TiedObservationOrder        uint64    `json:"tied_observation_order"`
	AmbiguousSequenceRecords    uint64    `json:"ambiguous_sequence_records"`
	UnexpectedSlotRecords       uint64    `json:"unexpected_slot_records"`
	UnresolvedDataSlot          bool      `json:"unresolved_data_slot"`
	UnresolvedReverseACKSlot    bool      `json:"unresolved_reverse_ack_slot"`
	UnmatchedFragments          uint64    `json:"unmatched_fragments"`
	DataToObservedACKBuckets    [8]uint64 `json:"data_to_observed_ack_buckets"`
	RepeatIntervalsBuckets      [9]uint64 `json:"repeat_interval_buckets"`
	ACKToRepeatBuckets          [9]uint64 `json:"ack_to_repeat_buckets"`
}

type edgeACKSummary struct {
	IncompleteConsumerEvidence bool                   `json:"incomplete_consumer_evidence"`
	Consumer                   nativeConsumerCounts   `json:"native_consumer"`
	DFOToEdge                  ackDiagnosticDirection `json:"dfo_to_edge"`
	EdgeToDFO                  ackDiagnosticDirection `json:"edge_to_dfo"`
	UnparsedOrOversized        uint64                 `json:"unparsed_or_oversized_datagrams"`
	IgnoredAfterCapacity       uint64                 `json:"ignored_after_capacity_datagrams"`
}

func (r ackDiagnosticRecord) direction() int {
	if (r.kind != 0 && !r.fromDFO) || (r.kind == 0 && r.fromDFO) {
		return 1
	}
	return 0
}

func inferACKSlots(rows []ackDiagnosticRecord, directions [2]*ackDiagnosticDirection) [2]ackDiagnosticSlots {
	var dataMask, ackMask [2]uint16
	for _, row := range rows {
		dir := row.direction()
		switch row.kind {
		case 0:
			ackMask[dir] |= 1 << row.slot
		case 1:
			dataMask[dir] |= 1 << row.slot
		}
	}
	var inferred [2]ackDiagnosticSlots
	for i, counts := range directions {
		counts.UnresolvedDataSlot = bits.OnesCount16(dataMask[i]) != 1
		counts.UnresolvedReverseACKSlot = bits.OnesCount16(ackMask[i]) != 1
		inferred[i] = ackDiagnosticSlots{data: byte(bits.TrailingZeros16(dataMask[i])),
			reverseAck: byte(bits.TrailingZeros16(ackMask[i]))}
	}
	return inferred
}

// Count both directions on this edge's monotonic clock. These intervals are
// observation delays, never asserted to be network RTT. A reverse ACK at this
// boundary proves only local receipt or local write, not DFO ACK application.
func (d *edgeACKDiagnostic) finish() edgeACKSummary {
	d.mu.Lock()
	d.closed = true
	rows := d.records
	d.records = nil
	result := edgeACKSummary{UnparsedOrOversized: d.unparsed, IgnoredAfterCapacity: d.ignoredAfterCapacity, Consumer: d.consumer}
	d.mu.Unlock()
	slices.SortStableFunc(rows, func(a, b ackDiagnosticRecord) int {
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		if a.kind == 0 && b.kind != 0 {
			return 1
		}
		if b.kind == 0 && a.kind != 0 {
			return -1
		}
		return 0
	})
	directions := [2]*ackDiagnosticDirection{&result.DFOToEdge, &result.EdgeToDFO}
	slots := d.slots
	if d.autoSlots {
		slots = inferACKSlots(rows, directions)
	}
	// A lost observation can conceal a duplicate write. Preserve the I/O
	// counts, but never validate a deletion from an incomplete trace.
	if result.UnparsedOrOversized != 0 || result.IgnoredAfterCapacity != 0 || result.Consumer.Overflow != 0 {
		result.IncompleteConsumerEvidence = true
		for i := range rows {
			rows[i].native = nil
			rows[i].dequeued = time.Time{}
			rows[i].consumed = time.Time{}
		}
	}
	validateNativeEvidence(rows, &result, slots[0])
	pending := [2]map[uint32]*ackDiagnosticPending{{}, {}}
	for _, row := range rows {
		dir := row.direction()
		counts := directions[dir]
		switch row.kind {
		case 0:
			if counts.UnresolvedReverseACKSlot || row.slot != slots[dir].reverseAck {
				counts.UnexpectedSlotRecords++
				continue
			}
			counts.ReverseACKRecords++
			for seq, state := range pending[dir] {
				if !state.ack.IsZero() {
					// Keep the first ACK for transport timing. A later owner
					// receipt can prove deletion, never retroactive dequeue.
					if row.native != nil && !state.ambiguous && state.consumed.IsZero() {
						if t, ok := row.native.applied[seq]; ok {
							state.laterRemoval = t
						}
					}
					continue
				}
				if state.ambiguous || !row.confirms(seq) {
					continue
				}
				state.ack = row.at
				if row.native != nil {
					state.dequeued = row.native.read
					state.consumed = row.native.applied[seq]
				} else {
					state.dequeued, state.consumed = row.dequeued, row.consumed
				}
				state.cumulative = seq < row.sequence
			}
		case 1:
			if counts.UnresolvedDataSlot || row.slot != slots[dir].data {
				counts.UnexpectedSlotRecords++
				continue
			}
			counts.ReliableRecords++
			state := pending[dir][row.sequence]
			if state == nil {
				pending[dir][row.sequence] = &ackDiagnosticPending{firstBatch: row.batchID, digest: row.digest, first: row.at, last: row.at}
				continue
			}
			if state.ambiguous || state.digest != row.digest {
				state.ambiguous = true
				counts.AmbiguousSequenceRecords++
				continue
			}
			first := row.reliablePosition == 0
			prior := pending[dir][row.precedingReliable]
			tail := !first && row.precedingSlot == row.slot && row.precedingReliable > row.sequence &&
				row.precedingReliable-row.sequence < 1<<31 && prior != nil && prior.firstBatch == row.batchID && len(prior.retries) == 0
			state.retries = append(state.retries, b5Retry{row.at, first, tail, row.precedingReliable})
		case 8:
			counts.UnmatchedFragments++
		}
	}
	for dir, sequences := range pending {
		counts := directions[dir]
		for _, state := range sequences {
			if state.ambiguous {
				counts.DisputedRepeats += uint64(len(state.retries))
				continue
			}
			if !state.ack.IsZero() {
				if state.cumulative {
					counts.CumulativeACKMatches++
				} else {
					counts.SelectiveACKMatches++
				}
				if len(state.retries) > 0 && state.retries[0].when.Before(state.ack) {
					counts.FirstObservedACKAfterRepeat++
				}
				counts.DataToObservedACKBuckets[ackDiagnosticBucket(state.ack.Sub(state.first), []int64{10, 25, 50, 100, 250, 500, 1000})]++
			}
			if !state.laterRemoval.IsZero() {
				counts.LaterRemovals++
			}
			for _, retry := range state.retries {
				repeat := retry.when
				counts.SameBodyRetries++
				counts.RepeatIntervalsBuckets[ackDiagnosticBucket(repeat.Sub(state.last), []int64{10, 200, 250, 600, 650, 900, 950, 2000})]++
				state.last = repeat
				switch {
				case retry.runFirst:
					counts.RunFirstRepeats++
				case retry.tailOfNew && !sequences[retry.lead].ambiguous:
					counts.TailOfNewRepeats++
				default:
					counts.OtherRepeats++
				}
				if counts.UnresolvedReverseACKSlot {
					counts.UnresolvedRepeats++
					continue
				}
				switch {
				case state.ack.IsZero() || repeat.Before(state.ack):
					counts.RetryBeforeObservedACK++
				case repeat.Equal(state.ack):
					counts.TiedObservationOrder++
				default:
					counts.RetryAfterObservedACK++
					switch {
					case !state.laterRemoval.IsZero() && repeat.After(state.laterRemoval):
						counts.RetryAfterConsumption++
					case !state.laterRemoval.IsZero() && repeat.Equal(state.laterRemoval):
						counts.RetryConsumerTie++
					case state.dequeued.IsZero():
						counts.RetryNoConsumerEvidence++
					case repeat.Before(state.dequeued):
						counts.RetryBeforeDequeue++
					case repeat.Equal(state.dequeued):
						counts.RetryConsumerTie++
					case state.consumed.IsZero():
						counts.RetryNoConsumerEvidence++
					case repeat.Before(state.consumed):
						counts.RetryBeforeConsumption++
					case repeat.Equal(state.consumed):
						counts.RetryConsumerTie++
					default:
						counts.RetryAfterConsumption++
					}
					counts.ACKToRepeatBuckets[ackDiagnosticBucket(repeat.Sub(state.ack), []int64{1, 10, 25, 50, 100, 250, 500, 1000})]++
				}
			}
		}
	}
	clear(rows)
	return result
}

// Upper-exclusive millisecond bins, followed by an unbounded bin.
func ackDiagnosticBucket(elapsed time.Duration, limits []int64) int {
	for i, limit := range limits {
		if elapsed.Milliseconds() < limit {
			return i
		}
	}
	return len(limits)
}
