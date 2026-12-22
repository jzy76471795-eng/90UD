package main

import (
	"net/http"
	"sync/atomic"
)

const peerOnlyHeader = "X-Relay-Peer-Only"
const peerOnlyProfile = "v1"

// Immutable after startup. A successful control connection alone does not
// constitute consent to exchange peer candidates.
type peerOnlyBlocks struct {
	inboundUDP, inboundWSS, outbound atomic.Uint64
}

func (v *service) enablePeerOnly(auto, public, streams, standby bool) {
	v.peerOnly = true
	v.independentControl = true
	if v.directParty == nil {
		v.directParty = newDirectController(false)
	}
	v.directParty.autoPeer = auto
	v.directParty.publicUDP = public
	v.partyStateStream = streams
	v.managedStandbyLarge = standby
	// A handoff from a relayed data stream is impossible in peer-only mode.
	v.directRecoveryShadow.Store(false)
	v.directCutEnabled = false
	v.orderedReliable = false
}

func (v *service) peerOnlyOffer(r *http.Request, account uint32) bool {
	if !v.peerOnly || account == 0 || r.TLS == nil || !v.edgeHTTPSHTTP2 || !v.independentControl {
		return false
	}
	exact := func(name, profile string) bool {
		return len(r.Header.Values(name)) == 1 && r.Header.Get(name) == profile
	}
	return exact(peerOnlyHeader, peerOnlyProfile) &&
		exact(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile) &&
		exact(independentControlHeader, independentControlProfile) &&
		exact(managedRelayWireHeader, managedRelayWireProfile)
}

func (v *service) blockNative(udp bool) bool {
	if !v.peerOnly {
		return false
	}
	if udp {
		v.peerOnlyBlocks.inboundUDP.Add(1)
	} else {
		v.peerOnlyBlocks.inboundWSS.Add(1)
	}
	return true
}

func (v *service) peerOnlyStatus() map[string]uint64 {
	return map[string]uint64{
		"udp_in": v.peerOnlyBlocks.inboundUDP.Load(),
		"wss_in": v.peerOnlyBlocks.inboundWSS.Load(),
		"out":    v.peerOnlyBlocks.outbound.Load(),
	}
}
