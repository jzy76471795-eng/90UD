package main

import (
	"net/http"
	"partyrelay/directparty"
	"time"
)

// Fixed labels only. Neither invalid nor unauthenticated requests enter this
// subset. Their bytes are still included in the existing direct_signal total.
var signalTags = [...]string{"probe", "verified", "consent", "installed", "fallback", "wss_unavailable", "retry"}

func (v *service) routeEvents() map[string]uint64 {
	counters := v.peerMetrics.snapshot()
	result := map[string]uint64{}
	for _, k := range []string{"udp_active_committed", "wss_active_committed", "retry_started", "retry_udp_active_committed", "retry_wss_active_committed", "upgrade_udp_committed", "upgrade_room_committed", "parallel_approved_lan_started", "rank_ipv4_preferred", "rank_ipv6_preferred", "ipv6_both_verified"} {
		result[k] = counters[k]
	}
	return result
}

func (c *controlBodyTraffic) trackSignal(w http.ResponseWriter, action string, n int) {
	out, ok := w.(*controlBodyWriter)
	if !ok || out.bucket != &c.direct || out.action != nil {
		return
	}
	for i, tag := range signalTags {
		if tag == action {
			out.action = &c.actions[i]
			out.action.requests.Add(1)
			out.action.requestBytes.Add(uint64(n))
			return
		}
	}
}

func (c *controlBodyTraffic) signalSnapshot() map[string]controlBodySnapshot {
	m := make(map[string]controlBodySnapshot, len(signalTags))
	for i, tag := range signalTags {
		m[tag] = c.actions[i].snapshot()
	}
	return m
}

// Pair counts only. Lack of evidence is never classified as a load or a disconnect.
func observedGamePhase(a *Authority, p directparty.Pair, now time.Time) string {
	phase, town, _ := a.mediaPhase(p, now)
	if town {
		return "town"
	}
	if phase != 0 {
		return "stable_room"
	}
	if a.mediaGate.combatPhase(p, now) != 0 {
		return "combat"
	}
	return "unconfirmed"
}

func legacyObservedRoute(s string) string {
	switch s {
	case "wan6_udp", "wan4_udp", "hairpin_udp":
		return "public_udp"
	case "wan4_wss":
		return "public_wss"
	case "lan_udp", "lan_wss":
		return "lan"
	case "loopback_udp", "loopback_wss":
		return "same_host"
	}
	return "unknown"
}

// Under registry, authority and controller locks. Never consult a staging
// coordinator or infer topology from the clients' advertised capabilities.
func committedRoute(p *directSignalingPair, a, b *relaySession, mode directparty.Mode) string {
	if p == nil || a == nil || b == nil || a.closed.Load() || b.closed.Load() || p.actors != [2]directActor{directCapture(a), directCapture(b)} {
		return "unknown"
	}
	if mode == directparty.DirectWSS && p.wss != nil {
		if p.wss.internet != nil {
			return "wan4_wss"
		}
		if p.wss.exactListener.IsValid() {
			return "lan_wss"
		}
		if a.directSource.IsLoopback() && b.directSource.IsLoopback() {
			return "loopback_wss"
		}
	}
	if mode != directparty.Direct {
		return "unknown"
	}
	if p.ip6.selected {
		return "wan6_udp"
	}
	l, r := p.signals[0], p.signals[1]
	if l == nil || r == nil || len(l.Candidates) == 0 || len(r.Candidates) == 0 {
		return "unknown"
	}
	x, y := l.Candidates[0], r.Candidates[0]
	if x.Reflexive && y.Reflexive {
		if p.wan.hairpin {
			return "hairpin_udp"
		}
		return "wan4_udp"
	}
	if !x.Reflexive && !y.Reflexive {
		if x.Endpoint.Addr().IsLoopback() && y.Endpoint.Addr().IsLoopback() {
			return "loopback_udp"
		}
		if x.Endpoint.Addr().IsPrivate() && y.Endpoint.Addr().IsPrivate() {
			return "lan_udp"
		}
	}
	return "unknown"
}
