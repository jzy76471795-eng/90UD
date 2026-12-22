package main

import "encoding/hex"

const (
	cacheConsentHeader = "X-Relay-Proof-Cache"
	cacheConsentV2     = "exact-v2"
)

// A reference alone never proves reachability. Consent still carries its
// current proof and is checked against the live peer in directSignalRoute.
func cachedSignalAction(q directSignalRequest) bool {
	if q.Action == "probe" {
		return q.Receipt == ""
	}
	if q.Action != "consent" || q.TrialOf != 0 || len(q.Receipt) != 32 {
		return false
	}
	receipt, err := hex.DecodeString(q.Receipt)
	return err == nil && len(receipt) == 16 && hex.EncodeToString(receipt) == q.Receipt
}
