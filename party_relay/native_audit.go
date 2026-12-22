package main

import (
	"crypto/sha256"
	"encoding/binary"
	"sync"
	"time"
)

type nativeDropReason uint8

const (
	dropUnknown nativeDropReason = iota
	dropEndpointMissing
	dropUDPProofExpired
	dropUDPSelectionWithdrawn
	dropUDPSelectionExpired
	dropUDPEndpointChanged
	dropReportedByEdge
	dropEncodeFailed
	dropDeadline
	dropUDPWrite
	dropWSSWrite
	nativeDropReasonCount
)

var nativeDropLabels = [nativeDropReasonCount]string{
	"route_unavailable", "udp_endpoint_missing", "udp_proof_expired", "udp_selection_withdrawn",
	"udp_selection_expired", "udp_endpoint_changed", "edge_reported_failure", "encode_failed",
	"write_deadline", "udp_write_failed", "wss_write_failed",
}

const payloadAuditWindow = 250 * time.Millisecond

type payloadTarget struct {
	id uint32
	at time.Time
}

type payloadObservation struct {
	fingerprint  [sha256.Size]byte
	src          uint32
	scope, epoch uint64
	last         time.Time
	targets      [4]payloadTarget
}

type payloadAudit struct {
	precise                                                                            nativeRecordRepeatStats
	gameNative                                                                         [2]nativeAuditGroup
	mu                                                                                 sync.Mutex
	recent                                                                             [4096]payloadObservation
	datagrams, bytes, sameTarget50, sameTarget250, otherTarget50, recentSlotCollisions uint64
}

func (a *payloadAudit) observe(p Packet) {
	if a == nil {
		return
	}
	h := p.H
	sum := sha256.Sum256(p.Data)
	key := binary.LittleEndian.Uint64(sum[:]) ^ h.Scope ^ h.Epoch ^ uint64(h.Source)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.datagrams++
	a.countGameNative(p)
	a.precise.observe(p)
	a.bytes += uint64(len(p.Data))
	row := &a.recent[key%uint64(len(a.recent))]
	if row.last.IsZero() || p.At.Sub(row.last) > payloadAuditWindow || row.fingerprint != sum ||
		row.src != h.Source || row.scope != h.Scope || row.epoch != h.Epoch {
		if !row.last.IsZero() && p.At.Sub(row.last) <= payloadAuditWindow {
			a.recentSlotCollisions++
		}
		*row = payloadObservation{fingerprint: sum, src: h.Source, scope: h.Scope, epoch: h.Epoch, last: p.At}
	}
	oldest := 0
	otherTarget := false
	for index, target := range row.targets {
		if target.id == h.Target {
			age := p.At.Sub(target.at)
			if age <= 50*time.Millisecond {
				a.sameTarget50++
			} else if age <= payloadAuditWindow {
				a.sameTarget250++
			}
			row.targets[index].at = p.At
			row.last = p.At
			return
		}
		if target.id != 0 && p.At.Sub(target.at) <= 50*time.Millisecond {
			otherTarget = true
		}
		if target.at.Before(row.targets[oldest].at) {
			oldest = index
		}
	}
	if otherTarget {
		a.otherTarget50++
	}
	row.targets[oldest] = payloadTarget{id: h.Target, at: p.At}
	row.last = p.At
}

func (a *payloadAudit) summary() map[string]uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	summary := map[string]uint64{
		"datagrams": a.datagrams, "payload_bytes": a.bytes, "same_target_50ms": a.sameTarget50,
		"same_target_50_to_250ms": a.sameTarget250, "other_target_50ms": a.otherTarget50,
		"recent_slot_collisions": a.recentSlotCollisions,
	}
	for i, name := range []string{"native_up_to_256_", "native_over_256_"} {
		group := &a.gameNative[i]
		summary[name+"parsed"] = group.parsed
		summary[name+"unknown"] = group.unknown
		summary[name+"unknown_bytes"] = group.unknownBytes
		summary[name+"ack_bytes"] = group.Bytes[nativeAck]
		summary[name+"reliable_bytes"] = group.Bytes[nativeReliable]
		summary[name+"direct_bytes"] = group.Bytes[nativeDirect]
		summary[name+"fragment_bytes"] = group.Bytes[nativeFragment]
		summary[name+"reliable_children"] = group.reliableChildren
		summary[name+"reliable_bodies_with_child_lengths"] = group.reliableBodiesWithChildLengths
	}
	for key, value := range a.precise.totals {
		summary[key] = value
	}
	return summary
}
