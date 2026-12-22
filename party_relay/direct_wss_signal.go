package main

import (
	"net/netip"
	"partyice"
	"partyrelay/directparty"
	"time"
)

const (
	directWSSHeader     = "X-Relay-Direct-WSS"
	directWSSProfile    = "wss-v1"
	directLANWSSProfile = "wss-exact-lan-v1"
)

var directWSSLoopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// The lower member is the listener. The higher member only submits its pin.
type directWSSOffer struct {
	Attempt  string `json:"attempt"`
	Pin      string `json:"pin"`
	Endpoint string `json:"endpoint,omitempty"`
}

type directWSSAttempt struct {
	internet      *partyice.PeerTCP
	exactListener netip.AddrPort
	attempt       string
	binding       uint64
	offers        [2]*directWSSOffer
	key           string
	probe         [2]string
	consent       [2]directReceipt
}

func (p *directSignalingPair) beginWSS(revision uint64) {
	*p = directSignalingPair{actors: p.actors,
		wss: &directWSSAttempt{attempt: randomHex(16), binding: revision}}
}

func directWSSMode(mode directparty.Mode) bool {
	return mode == directparty.ProbingWSS || mode == directparty.InstallingWSS || mode == directparty.DirectWSS
}

func (c *directController) negotiatedWSS(s *relaySession) bool {
	if s != nil && s.directLAN {
		endpoint, ok := c.lanEndpoints[s.owner.Account]
		return c.allowLANWSS && ok && s.directWSS && endpoint.Addr() == s.directSource
	}
	return s != nil && s.directWSS && s.directSource == directWSSLoopback &&
		(s.peerOnly || c.pilotAccounts[s.owner.Account])
}

func (offer directWSSOffer) valid(attempt string, side int) bool {
	return offer.validFor(attempt, side, netip.AddrPort{})
}

func (offer directWSSOffer) validFor(attempt string, side int, approved netip.AddrPort) bool {
	if offer.Attempt != attempt || attempt == "" || len(offer.Pin) != 64 {
		return false
	}
	var nonZero bool
	for _, c := range offer.Pin {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
		nonZero = nonZero || c != '0'
	}
	if !nonZero {
		return false
	}
	if side == 1 || offer.Endpoint == "" {
		return offer.Endpoint == ""
	}
	endpoint, err := netip.ParseAddrPort(offer.Endpoint)
	if approved.IsValid() {
		return err == nil && endpoint == approved && endpoint.Addr().Is4() && endpoint.Addr().IsPrivate() &&
			endpoint.Port() >= 1024 && endpoint.String() == offer.Endpoint
	}
	return err == nil && endpoint.Addr() == directWSSLoopback && endpoint.Port() != 0 &&
		endpoint.String() == offer.Endpoint
}

func (p *directWSSAttempt) register(q directSignalRequest, side int, v directparty.View) bool {
	if q.ICE != nil {
		return false
	}
	if q.WSS == nil {
		return true
	}
	listener := 0
	if p.internet != nil && p.internet.Listener == v.Pair.High {
		listener = 1
	}
	valid := q.WSS.validFor(p.attempt, side, p.exactListener)
	if p.internet != nil {
		copy := *q.WSS
		copy.Endpoint = ""
		valid = copy.valid(p.attempt, 0) && (q.WSS.Endpoint == "" || side == listener && q.WSS.Endpoint == p.internet.Endpoint.String())
	}
	if v.Mode != directparty.ProbingWSS || q.Revision != v.Revision || !valid {
		return false
	}
	if existing := p.offers[side]; existing != nil {
		if *existing == *q.WSS {
			return true
		}
		if side != listener || existing.Endpoint != "" || q.WSS.Endpoint == "" || existing.Pin != q.WSS.Pin {
			return false
		}
	}
	offer := *q.WSS
	p.offers[side] = &offer
	if p.offers[0] != nil && p.offers[1] != nil {
		if p.key == "" {
			p.key = randomHex(32)
		}
		if p.offers[listener].Endpoint != "" && p.probe[0] == "" {
			p.probe = [2]string{randomHex(16), randomHex(16)}
		}
	}
	return true
}

func (p *directWSSAttempt) exchange(c *directparty.Coordinator, q directSignalRequest,
	current directparty.View, member uint32, side int, now time.Time) (directparty.View, bool) {
	switch q.Action {
	case "probe":
		return current, p.register(q, side, current)
	case "verified":
		if current.Mode == directparty.ProbingWSS && p.key != "" && directReceiptMatches(p.probe[1-side], q.Receipt) {
			return c.Verified(current, member, now)
		}
	case "installed":
		if current.Mode == directparty.InstallingWSS {
			updated, accepted := c.Installed(current, member, now)
			if accepted && updated.Mode == directparty.DirectWSS {
				p.key = ""
				p.offers = [2]*directWSSOffer{}
				p.probe = [2]string{}
			}
			return updated, accepted
		}
	case "consent":
		token := p.consent[1-side]
		if current.Mode == directparty.DirectWSS && now.Sub(token.at) < directReceiptTTL &&
			!token.at.IsZero() && directReceiptMatches(token.value, q.Receipt) {
			updated, ok := c.Consent(current, member, token.at, now)
			if ok {
				p.consent[1-side] = directReceipt{}
			}
			return updated, ok
		}
	case "fallback":
		return c.Fallback(current, member, now)
	}
	return directparty.View{}, false
}

func (p *directWSSAttempt) present(reply *directSignalReply, mode directparty.Mode, side int, read bool, now time.Time) {
	reply.Internet = p.internet
	reply.Attempt, reply.WSSBindingRevision = p.attempt, p.binding
	if p.key != "" && (mode == directparty.ProbingWSS || mode == directparty.InstallingWSS) {
		reply.WSS, reply.Key = p.offers[1-side], p.key
	}
	switch mode {
	case directparty.ProbingWSS:
		reply.Receipt = p.probe[side]
	case directparty.DirectWSS:
		if read && (p.consent[side].at.IsZero() || now.Sub(p.consent[side].at) >= directReceiptTTL) {
			p.consent[side] = directReceipt{randomHex(16), now}
		}
		if !p.consent[side].at.IsZero() && now.Sub(p.consent[side].at) < directReceiptTTL {
			reply.Receipt = p.consent[side].value
		}
	}
}
