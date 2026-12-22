package main

import "time"

// Counters stay in the existing opt-in, bounded, per-process report.
// No peer addresses, packet contents or durable link identifiers.
type peerEncodedCounts struct {
	MaxWaitingUS     int64              `json:"max_pending_age_observed_us,omitempty"`
	Waiting          *b5PendingSnapshot `json:"waiting_at_report,omitempty"`
	DeliveryAttempts uint64             `json:"local_delivery_writes,omitempty"`
	DeliveryRejected uint64             `json:"local_delivery_rejected,omitempty"`
	DeliveryFailed   uint64             `json:"local_delivery_errors,omitempty"`
	Delivered        uint64             `json:"local_delivery_success,omitempty"`
	DeliveredBytes   uint64             `json:"local_delivery_bytes,omitempty"`
	Offered          uint64             `json:"offered_native,omitempty"`
	OfferedBytes     uint64             `json:"offered_bytes,omitempty"`
	NotReady         uint64             `json:"route_not_ready,omitempty"`
	Expired          uint64             `json:"expired_at_writer,omitempty"`
	Refused          uint64             `json:"invalid_at_writer,omitempty"`
	WriteDropped     uint64             `json:"failed_native_writes,omitempty"`
	MaxHeadUS        int64              `json:"max_observed_head_age_us,omitempty"`
	UDPWriteFailures uint64             `json:"udp_batch_errors,omitempty"`
	PrefixFrames     uint64             `json:"udp_failed_prefix_frames,omitempty"`
	PrefixBytes      uint64             `json:"udp_failed_prefix_bytes,omitempty"`
	PrefixBatches    uint64             `json:"udp_incomplete_with_prefix,omitempty"`
	PartialBytes     uint64             `json:"udp_uncertain_return_bytes,omitempty"`
	ClearFailures    uint64             `json:"udp_deadline_reset_errors,omitempty"`
	Bytes            uint64             `json:"bytes"`
	Frames           uint64             `json:"frames"`
	Peak100MS        uint64             `json:"max_bytes_in_100ms_bin"`
	PeakSecond       uint64             `json:"max_bytes_in_one_second_bin"`
	Eligible         uint64             `json:"reference_eligible"`
	References       uint64             `json:"references"`
	FeedbackBytes    uint64             `json:"udp_feedback_bytes"`
	FightTwins       uint64             `json:"reliable_fight_pairs,omitempty"`
	AckTwins         uint64             `json:"cumulative_ack_pairs,omitempty"`
	Twins            uint64             `json:"twin_envelopes_sent"`
	MemoHits         uint64             `json:"encoder_cache_hits"`
	QueueFull        uint64             `json:"queue_full_drops"`
	MaxPending       int                `json:"max_pending_observed"`
}
type peerSecond struct {
	NativeBytes        uint64    `json:"native_bytes"`
	NativeCount        uint64    `json:"native_count"`
	Over256Bytes       uint64    `json:"over_256_bytes"`
	Over256Count       uint64    `json:"over_256_count"`
	Over256Repeats     uint64    `json:"repeat_estimate_over_256"`
	Over256RepeatBytes uint64    `json:"repeat_estimate_over_256_bytes"`
	Tiny               uint64    `json:"exact_8"`
	StandaloneACK      uint64    `json:"standalone_ack_io,omitempty"`
	MaxACKQueueUS      int64     `json:"max_ack_enqueue_to_write_us,omitempty"`
	Large              uint64    `json:"at_least_512"`
	Repeated           uint64    `json:"repeat_estimate_512"`
	Permissions        [4]uint64 `json:"permission_bytes"`
	MaxQueueUS         int64     `json:"max_enqueue_to_write_us,omitempty"`
	Bytes              uint64    `json:"transport_bytes"`
	References         uint64    `json:"references"`
	Eligible           uint64    `json:"reference_eligible"`
	Feedback           uint64    `json:"udp_feedback_bytes"`
	buckets            [10]uint64
}

func (d *mediaDirection) second(ms int32) *peerSecond {
	if d.counts.Seconds == nil {
		d.counts.Seconds = make(map[int]*peerSecond)
	}
	i := int(ms / 1000)
	b := d.counts.Seconds[i]
	if b == nil {
		b = &peerSecond{}
		d.counts.Seconds[i] = b
	}
	return b
}

// Read only while the route lock is held. A missing or expired permission
// does not imply combat, a particular room, or a particular user action.
func peerPermission(n *edgeRoute, now time.Time) uint8 {
	if now.Before(n.batchStart) || !now.Before(n.batchUntil) {
		return 0
	}
	if n.batchPhase == 0 {
		return 1
	}
	if n.batchPhase>>63 == 1 {
		return 3
	}
	return 2
}

type peerTraffic struct {
	sampledUS                                     int64
	deliveryAttempt, receiptDenied, receiptFailed bool
	delivered                                     int
	offered, offeredBytes, failedNative           int
	refused, expired, notReady                    bool
	headAge                                       time.Duration
	writeError, incomplete, clearError            bool
	uncertain                                     int
	ackTwin, fightTwin                            bool
	bytes, frames                                 int
	reference, eligible, feedback, twin, memo     bool
	pending                                       int
	full                                          bool
}

func (a *peerMediaAudit) transport(r partyWireRoute, out bool, v peerTraffic) {
	if a == nil || r.node == nil || r.node.mediaLink == nil || (r.mode != partyWireDirectUDP && r.mode != partyWireDirectWSS) {
		return
	}
	k, mode := r.node.mediaLink, r.mode
	if out && v.offered > 0 && v.pending > 0 {
		if sample := k.b5Pending(mode); sample.State == "current" {
			v.sampledUS = sample.OldestUS
		}
	}
	if !a.lockSample() {
		if !a.deferSample(b5Metric{key: k, mode: mode, out: out, traffic: v}) {
			a.lostTransport.Add(1)
		}
		return
	}
	defer a.mu.Unlock()
	a.transportLocked(k, mode, out, v)
}
func (a *peerMediaAudit) transportLocked(k *peerMediaLink, mode partyWireMode, out bool, v peerTraffic) {
	d, ms := a.directionLocked(k, mode, out, false)
	if d == nil {
		return
	}
	t := &d.counts.Encoded
	t.MaxWaitingUS = max(t.MaxWaitingUS, v.sampledUS)
	if v.receiptDenied {
		t.DeliveryRejected++
	}
	if v.deliveryAttempt {
		t.DeliveryAttempts++
		if v.receiptFailed {
			t.DeliveryFailed++
		} else {
			t.Delivered++
			t.DeliveredBytes += uint64(v.delivered)
		}
	}
	t.MaxPending = max(t.MaxPending, v.pending)
	if v.writeError {
		t.UDPWriteFailures++
		if v.clearError {
			t.ClearFailures++
		}
		if v.incomplete && v.frames > 0 {
			t.PrefixFrames += uint64(v.frames)
			t.PrefixBytes += uint64(v.bytes)
			t.PrefixBatches++
		}
		t.PartialBytes += uint64(v.uncertain)
	}
	t.Offered += uint64(v.offered)
	t.OfferedBytes += uint64(v.offeredBytes)
	t.WriteDropped += uint64(v.failedNative)
	if v.expired {
		t.Expired++
	}
	if v.refused {
		t.Refused++
	}
	if v.notReady {
		t.NotReady++
	}
	if v.headAge > 0 {
		t.MaxHeadUS = max(t.MaxHeadUS, v.headAge.Microseconds())
	}
	if v.full {
		t.QueueFull += uint64(max(v.offered, 1))
	}
	if v.fightTwin {
		t.FightTwins++
	}
	if v.ackTwin {
		t.AckTwins++
	}
	if v.twin {
		t.Twins++
	}
	if v.memo {
		t.MemoHits++
	}
	if v.bytes <= 0 || v.frames <= 0 {
		return
	}
	b := d.second(ms)
	n := uint64(v.bytes)
	t.Bytes += n
	t.Frames += uint64(v.frames)
	b.Bytes += n
	bucket := &b.buckets[(ms/100)%10]
	*bucket += n
	t.Peak100MS = max(t.Peak100MS, *bucket)
	t.PeakSecond = max(t.PeakSecond, b.Bytes)
	if v.feedback {
		t.FeedbackBytes += n
		b.Feedback += n
	}
	if v.eligible {
		t.Eligible++
		b.Eligible++
	}
	if v.reference {
		t.References++
		b.References++
	}
}
