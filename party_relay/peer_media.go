package main

import "net/http"

const wssScopedProfile = "bundle-phase-v2"

// The session HTTP profile is independent of the existing compact signal
// representation. A legacy coordinator ignores the new media offer.
func negotiatePeerBundle(direct bool, offered, reply http.Header) (bool, bool) {
	if !direct || len(offered.Values(peerMediaHeader)) != 1 {
		return false, false
	}
	p := offered.Get(peerMediaHeader)
	if p != peerMediaProfile && p != wssScopedProfile {
		return false, false
	}
	reply.Set(peerMediaHeader, p)
	return true, p == wssScopedProfile
}
func matchingWSSBundles(s, peer *relaySession) bool { return s.wssScoped == peer.wssScoped }

const (
	mediaBitsHeader         = "X-Relay-Peer-Flags"
	mediaBitsVersion        = "v1"
	combatBatchHeader       = "X-Relay-Peer-Combat"
	combatBatchVersion      = "ordered-v1"
	rankDualHeader          = "X-Relay-UDP-Rank"
	rankDualVersion         = "paired-v1"
	peerUDPReferenceHeader  = "X-Relay-Peer-UDP-Reference"
	peerUDPReferenceProfile = "confirmed-v1"
	roomPackHeader          = "X-Relay-Peer-Ordered-Batch"
	roomPackVersion         = "clear-v1"
	peerReferenceHeader     = "X-Relay-Peer-Reference"
	peerReferenceProfile    = "ordered-v1"
	peerTrialHeader         = "X-Relay-Peer-Quality"
	peerTrialVersion        = "sample-v1"
	peerRoomHeader          = "X-Relay-Peer-Room"
	peerRoomProfile         = "phase-v1"
	peerCodecHeader         = "X-Relay-Peer-Codec"
	peerCodecProfile        = "compact-v1"
	peerMediaHeader         = "X-Relay-Peer-Media"
	peerMediaProfile        = "bundle-v1"
)

// Under the existing registry and authority locks. A trial does not
// advertise this extension until FinishUDP commits the actual live pair.
func (v *service) advertisePeerMedia(r *directSignalReply, s, peer *relaySession, townReady bool) {
	if !v.peerOnly || !s.peerOnly || !peer.peerOnly || !s.peerMedia || !peer.peerMedia ||
		(r.Mode != "direct" && r.Mode != "direct_wss") || r.ValidForMS <= 0 {
		return
	}
	r.PeerMedia = peerMediaProfile
	r.PeerCompact = s.peerCompact && peer.peerCompact
	// No generation exists in town. Do not let a legacy partner originate
	// an unscoped pair toward a scoped receiver. UDP and old-old are unchanged.
	r.PeerBatch = townReady && (r.Mode != "direct_wss" || (!s.wssScoped && !peer.wssScoped))
	r.PeerUDPReference = r.Mode == "direct" && r.PeerCompact && s.peerUDPReference && peer.peerUDPReference
	r.PeerReference = r.Mode == "direct_wss" && r.PeerCompact && s.peerReference && peer.peerReference
	r.TrialQuality = r.Mode == "direct_wss" && s.peerTrial && peer.peerTrial
}
