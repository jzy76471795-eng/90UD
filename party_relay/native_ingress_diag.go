package main

// These counters contain only fixed reason labels and counts. Ingress reasons
// identify whether they count authenticated frames or complete datagrams.
// Queue counts are for complete datagrams.
type nativeIngressReason uint8

const (
	ingressUnclassified nativeIngressReason = iota
	ingressSessionUnavailable
	ingressAuthorityRejected
	ingressAttemptFailed
	ingressWrongCarrier
	ingressUDPSourceRate
	ingressRecipientUnavailable
	ingressAuthorityChanged
	nativeIngressReasonCount
)

var nativeIngressLabels = [nativeIngressReasonCount]string{
	ingressSessionUnavailable:   "session_unavailable_frames",
	ingressAuthorityRejected:    "authority_rejected_frames",
	ingressAttemptFailed:        "fixed_attempt_failed_frames",
	ingressWrongCarrier:         "wrong_carrier_frames",
	ingressUDPSourceRate:        "udp_source_rate_frames",
	ingressRecipientUnavailable: "recipient_unavailable_datagrams",
	ingressAuthorityChanged:     "authority_changed_datagrams",
}

var nativeQueueLabels = [queueReasonCount]string{
	queueClosed:            "queue_closed",
	queueCountLimit:        "queue_full_packets",
	queueByteLimit:         "queue_full_bytes",
	queueOfferExpired:      "expired_at_admission",
	queueSharedBudgetLimit: "queue_full_shared_budget",
	queueWriteExpired:      "expired_before_write",
}

func (v *service) nativeQueueSummary() map[string]uint64 {
	result := make(map[string]uint64, len(nativeQueueLabels)-1)
	for reason, label := range nativeQueueLabels {
		if label != "" {
			result[label] = v.nativeQueueReason[reason].Load()
		}
	}
	return result
}

func (v *service) nativeIngressSummary() map[string]uint64 {
	result := make(map[string]uint64, len(nativeIngressLabels)-1)
	for reason, label := range nativeIngressLabels {
		if label != "" {
			result[label] = v.nativeIngressReason[reason].Load()
		}
	}
	return result
}
