package main

import (
	"flag"
	"partyice"
	"partyrelay/directparty"
)

const openingHeader = "X-Relay-Opening-WSS"

var openingScore = flag.Bool("opening-wss-score", false, "allow mutually opted-in, isolated first-route WSS comparisons")

type openingOffer struct {
	Attempt  string            `json:"attempt"`
	Internet *partyice.PeerTCP `json:"internet,omitempty"`
	Pin      string            `json:"pin,omitempty"`
	Endpoint string            `json:"endpoint,omitempty"`
	Key      string            `json:"key,omitempty"`
}

// Separate key, pins and attempt for timing. Never used to authorize media,
// proof receipts, installation or renewal. No address is ever client-selected
// outside the loopback listener.
func (r *directSignalingPair) openingFor(s, peer *relaySession, recovery *peerRetry, side int, mapped bool, q directSignalRequest, current directparty.View) (*openingOffer, bool) {
	if r.opening == nil {
		if q.Score != nil {
			return nil, false
		}
		p := &directWSSAttempt{attempt: randomHex(16)}
		if mapped && !p.bindPublicRetry(s, peer, recovery) {
			return nil, false
		}
		r.opening = p
	}
	p := r.opening
	if q.Score != nil {
		q.WSS = q.Score
		if current.Mode != directparty.Probing {
			return nil, false
		}
		// Check auxiliary pins under WSS offer rules on a copy. Never advance the UDP coordinator.
		current.Mode = directparty.ProbingWSS
		if !p.register(q, side, current) {
			return nil, false
		}
	}
	o := &openingOffer{Attempt: p.attempt, Internet: p.internet}
	if other := p.offers[1-side]; other != nil {
		o.Pin = other.Pin
		o.Endpoint = other.Endpoint
		o.Key = p.key
	}
	return o, true
}
