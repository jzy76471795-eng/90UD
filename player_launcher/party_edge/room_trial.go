package main

import "context"

const (
	mediaBitsHeader    = "X-Relay-Peer-Flags"
	mediaBitsVersion   = "v1"
	combatBatchHeader  = "X-Relay-Peer-Combat"
	combatBatchVersion = "ordered-v1"
	rankDualHeader     = "X-Relay-UDP-Rank"
	rankDualVersion    = "paired-v1"
	roomPackHeader     = "X-Relay-Peer-Ordered-Batch"
	roomPackVersion    = "clear-v1"
	peerTrialHeader    = "X-Relay-Peer-Quality"
	peerTrialVersion   = "sample-v1"
	cacheConsentHeader = "X-Relay-Proof-Cache"
	cacheConsentV2     = "exact-v2"
	playerRoomHeader   = "X-Relay-Peer-Room"
	playerRoomVersion  = "phase-v1"
)

type roomPhaseKey struct{}

// The job captures the phase once, before its first probe. Never update
// an in-flight trial to a newer room, even when the carrier is reused.
func (j *upgradeJob) trialContext(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, udpTrialKey{}, j.revision)
	if j.phase != 0 {
		ctx = context.WithValue(ctx, roomPhaseKey{}, j.phase)
	}
	return ctx
}
