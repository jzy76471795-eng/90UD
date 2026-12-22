package main

import (
	"net/http"
	"sync"
	"time"

	"partyrelay/directparty"
)

// Offers are protocol facts, not inferred launcher preferences. In particular,
// no public/LAN offer may mean a legacy build, not a refusal.
type peerOffers struct {
	signal, public, lan, auto, only bool
}

func summarizeOffers(h http.Header) peerOffers {
	exact := func(k, v string) bool { return len(h.Values(k)) == 1 && h.Get(k) == v }
	return peerOffers{
		signal: exact(directSignalHeader, directSignalProfile) || exact(directSignalHeader, directLANProfile),
		public: exact(publicHeader, publicProfile),
		lan:    exact(directSignalHeader, directLANProfile) && exact(directLANHeader, directLANProfile),
		auto:   len(h.Values(peerAutoHeader)) == 1 && h.Get(peerAutoHeader) != "",
		only:   exact(peerOnlyHeader, peerOnlyProfile),
	}
}

// Keys are always internal constants. Never pass a request field as a label.
type peerHealth struct {
	mu     sync.Mutex
	events map[string]uint64
}

func (m *peerHealth) add(label string) {
	m.mu.Lock()
	if m.events == nil {
		m.events = make(map[string]uint64)
	}
	m.events[label]++
	m.mu.Unlock()
}

func (m *peerHealth) snapshot() map[string]uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]uint64, len(m.events))
	for k, v := range m.events {
		out[k] = v
	}
	return out
}

func peerPhase(mode directparty.Mode) string {
	switch mode {
	case directparty.Probing:
		return "udp_probe"
	case directparty.Installing:
		return "udp_install"
	case directparty.Direct:
		return "udp_active"
	case directparty.ProbingWSS:
		return "wss_probe"
	case directparty.InstallingWSS:
		return "wss_install"
	case directparty.DirectWSS:
		return "wss_active"
	default:
		return "no_peer_route"
	}
}

// Count committed transitions, not repeated polls from both players.
func (m *peerHealth) advanced(from, to directparty.Mode, trial bool, retry *peerRetry) {
	if from == to {
		return
	}
	if trial {
		if to == directparty.Installing {
			m.add("upgrade_udp_verified")
		}
		return
	}
	switch to {
	case directparty.Installing:
		m.add("udp_verified")
	case directparty.InstallingWSS:
		m.add("wss_verified")
	case directparty.Direct, directparty.DirectWSS:
		m.add(peerPhase(to) + "_committed")
		if retry != nil && retry.awaitingCommit {
			m.add("retry_" + peerPhase(to) + "_committed")
			retry.awaitingCommit = false
		}
	}
}

func healthMember(row map[string]uint64, s *relaySession, only bool) {
	row["members"]++
	if s == nil || s.closed.Load() || !s.connected.Load() {
		row["not_connected"]++
		return
	}
	row["connected"]++
	o := s.offers
	switch {
	case s.directSource.IsValid():
		row["eligible"]++
	case !o.signal:
		row["no_supported_signal_offer"]++
	case only && !o.only:
		row["missing_peer_only_offer"]++
	default:
		row["direct_not_negotiated"]++
	}
	if o.public {
		row["public_udp_offered"]++
	}
	if o.lan {
		row["exact_lan_offered"]++
	}
	if o.auto {
		row["auto_header_present"]++
	}
	if !o.public && !o.lan && !o.auto {
		row["cross_device_offer_unknown"]++
	}
	if s.directWAN {
		row["public_udp_negotiated"]++
	}
	if s.directLAN {
		row["exact_lan_negotiated"]++
	}
	if s.autoPeer {
		row["auto_negotiated"]++
	}
	if s.directWSS {
		row["wss_negotiated"]++
	}
	if s.peerOnly {
		row["peer_only_negotiated"]++
	}
	if s.peerRecovery {
		row["recovery_negotiated"]++
	}
	if s.peerRoom {
		row["room_phase_negotiated"]++
	}
	if s.peerCompact {
		row["compact_codec_negotiated"]++
	}
}

// Caller holds registry.mu for reading. Inspect never advances deadlines.
func (v *service) peerHealthLocked(now time.Time) map[string]any {
	all, active, pairs := map[string]uint64{}, map[string]uint64{}, map[string]uint64{}
	reg := v.registry
	for _, s := range reg.byID {
		healthMember(all, s, v.peerOnly)
	}
	a := reg.authority
	a.mu.RLock()
	defer a.mu.RUnlock()
	fresh := now.Before(a.expires) && now.Sub(a.heartbeat) < 3*time.Second
	if roster := a.traffic.active.Load(); fresh && roster != nil {
		for _, t := range roster.teams {
			for i, id := range t.members {
				s := reg.byID[id]
				healthMember(active, s, v.peerOnly)
				for _, other := range t.members[i+1:] {
					p := reg.byID[other]
					key := "not_started"
					switch {
					case s == nil || p == nil || !s.edgeControlAlive(now) || !p.edgeControlAlive(now):
						key = "control_unavailable"
					case v.peerOnly && !(s.peerOnly && p.peerOnly):
						key = "incompatible_peer_only"
					case !s.directSource.IsValid() || !p.directSource.IsValid():
						key = "not_eligible"
					case v.directParty != nil:
						pair := directparty.Pair{Low: id, High: other}
						team, _ := v.directParty.managedPair(t.key, pair)
						if team != nil {
							if view, ok := team.coordinator.Inspect(pair); ok {
								key = peerPhase(view.Mode)
								if !view.Expires.IsZero() && !now.Before(view.Expires) {
									key += "_expired"
								}
							}
						}
					}
					pairs[key]++
				}
			}
		}
	}
	return map[string]any{"authority_fresh": fresh, "sessions": all, "party_members": active,
		"pair_stages": pairs, "events": v.peerMetrics.snapshot()}
}
