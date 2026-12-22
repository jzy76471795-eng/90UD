package main

import (
	"slices"
	"sort"
	"sync/atomic"
	"time"

	"partyrelay/directparty"
)

// Count authenticated RLV2 fragments on ingress and successful socket writes
// on egress. A game datagram spanning multiple fragments contributes each
// fragment's actual size. No TLS, WebSocket or IP headers are estimated here.
type byteDirection struct {
	received atomic.Uint64
	sent     atomic.Uint64
}

type byteSnapshot struct {
	In  uint64 `json:"in"`
	Out uint64 `json:"out"`
}

func (b *byteDirection) add(out bool, size int) {
	if out {
		b.sent.Add(uint64(size))
	} else {
		b.received.Add(uint64(size))
	}
}

func (b *byteDirection) snapshot() byteSnapshot {
	return byteSnapshot{In: b.received.Load(), Out: b.sent.Load()}
}

type mediaBytes struct {
	udpGame, wssGame, udpProbe, wssProbe byteDirection
	largeUDP, largeWSS, referencedWSS    byteDirection
}

func (m *mediaBytes) snapshot() map[string]byteSnapshot {
	return map[string]byteSnapshot{
		"udp_game": m.udpGame.snapshot(), "wss_game": m.wssGame.snapshot(),
		"udp_probe": m.udpProbe.snapshot(), "wss_probe": m.wssProbe.snapshot(),
		"udp_probe_8192_subset": m.largeUDP.snapshot(), "wss_probe_8192_subset": m.largeWSS.snapshot(),
		"wss_v7_subset": m.referencedWSS.snapshot(),
	}
}

func (m *mediaBytes) add(h Header, udp, out bool, size int, reference bool) {
	switch {
	case h.Kind == 2 && udp:
		m.udpProbe.add(out, size)
		if h.Total == udpLargeProbeSize {
			m.largeUDP.add(out, size)
		}
	case h.Kind == 2:
		m.wssProbe.add(out, size)
		if h.Total == udpLargeProbeSize {
			m.largeWSS.add(out, size)
		}
	case udp:
		m.udpGame.add(out, size)
	default:
		m.wssGame.add(out, size)
		if reference {
			m.referencedWSS.add(out, size)
		}
	}
}

type teamTraffic struct {
	key     directparty.Team
	number  uint64
	members []uint32
	media   mediaBytes
}

type trafficRoster struct {
	byMember map[uint32]*teamTraffic
	teams    []*teamTraffic
}

type mediaTraffic struct {
	total  mediaBytes
	next   uint64
	active atomic.Pointer[trafficRoster]
}

// Only called under the authority write lock. Keep unmodified teams' counters
// across heartbeats and changes elsewhere. A disband retires all per-team data.
func (m *mediaTraffic) install(members map[uint32]Member) {
	prev := m.active.Load()
	roster := &trafficRoster{byMember: make(map[uint32]*teamTraffic, len(members))}
	groups := make(map[directparty.Team][]uint32)
	for _, v := range members {
		if v.Active {
			key := directparty.Team{Scope: v.Scope, Epoch: v.Epoch}
			groups[key] = append(groups[key], v.ID)
		}
	}
	for key, ids := range groups {
		slices.Sort(ids)
		var team *teamTraffic
		if prev != nil {
			team = prev.byMember[ids[0]]
		}
		if team == nil || team.key != key || !slices.Equal(team.members, ids) {
			m.next++
			team = &teamTraffic{key: key, number: m.next, members: ids}
		}
		for _, id := range ids {
			roster.byMember[id] = team
		}
		roster.teams = append(roster.teams, team)
	}
	sort.Slice(roster.teams, func(i, j int) bool { return roster.teams[i].number < roster.teams[j].number })
	m.active.Store(roster)
}

func (m *mediaTraffic) frame(h Header, udp, out bool, size int, reference bool) {
	m.total.add(h, udp, out, size, reference)
	roster := m.active.Load()
	if roster == nil {
		return
	}
	team := roster.byMember[h.Source]
	if team == nil {
		return
	}
	// Session probes carry a reserved scope. Charge them to the session's
	// current roster only, never to another party via an untrusted scope.
	if h.Kind == 1 && (h.Scope != team.key.Scope || h.Epoch != team.key.Epoch || roster.byMember[h.Target] != team) {
		return
	}
	team.media.add(h, udp, out, size, reference)
}

// Report only aggregate topology for active direct paths. No addresses or IDs.
func peerTopology(a, b *relaySession, mode string) string {
	if a == nil || b == nil || a.closed.Load() || b.closed.Load() {
		return "unknown"
	}
	if mode == "peer_wss" && autoPublicListener(a, b) != nil {
		return "public_wss"
	}
	if a.directLAN && b.directLAN {
		return "lan"
	}
	if mode == "peer_udp" && wantPublic(a, b) {
		return "public_udp"
	}
	if a.directSource.IsLoopback() && b.directSource.IsLoopback() {
		return "same_host"
	}
	return "unknown"
}

type teamSample struct {
	PeerRoutes map[string]int          `json:"peer_routes_v2,omitempty"`
	GamePhases map[string]int          `json:"game_phases_v1,omitempty"`
	PeerPaths  map[string]int          `json:"peer_paths,omitempty"`
	Number     uint64                  `json:"team"`
	Size       int                     `json:"size"`
	Pairs      map[string]int          `json:"pairs"`
	Eligible   int                     `json:"eligible"`
	Media      map[string]byteSnapshot `json:"media"`
}

// Inspect the pair coordinator rather than inferring direct play from a
// member's transport to the relay. Never expose member IDs or addresses.
func (v *service) sampleTeam(team *teamTraffic, now time.Time, live bool) teamSample {
	row := teamSample{Number: team.number, Size: len(team.members), Pairs: map[string]int{}, Media: team.media.snapshot()}
	for i, id := range team.members {
		member := v.registry.byID[id]
		if member != nil && member.directSource.IsValid() && !member.closed.Load() {
			row.Eligible++
		}
		for _, peer := range team.members[i+1:] {
			pair := directparty.Pair{Low: id, High: peer}
			mode, route, phase := "expired", "unknown", "expired"
			if live {
				mode = v.pairMode(team.key, pair, now, &route)
				phase = observedGamePhase(v.registry.authority, pair, now)
				if v.peerOnly {
					other := v.registry.byID[peer]
					if member == nil || other == nil || !member.peerOnly || !other.peerOnly {
						mode = "incompatible"
					}
				}
			}
			row.Pairs[mode]++
			if row.GamePhases == nil {
				row.GamePhases = map[string]int{}
			}
			row.GamePhases[phase]++
			if mode == "peer_udp" || mode == "peer_wss" {
				if row.PeerPaths == nil {
					row.PeerPaths = make(map[string]int)
					row.PeerRoutes = make(map[string]int)
				}
				row.PeerPaths[legacyObservedRoute(route)]++
				row.PeerRoutes[route]++
			}
		}
	}
	return row
}

func (v *service) pairMode(key directparty.Team, pair directparty.Pair, now time.Time, route *string) string {
	absent := "legacy_relay"
	if v.peerOnly {
		absent = "negotiating"
	}
	if v.directParty == nil {
		return absent
	}
	lab := v.directParty
	lab.mu.Lock()
	team := lab.teams[key]
	if team == nil {
		lab.mu.Unlock()
		return absent
	}
	wire := team.wire[pair]
	view, ok := team.coordinator.Inspect(pair)
	if ok && (view.Mode == directparty.Direct || view.Mode == directparty.DirectWSS) {
		*route = committedRoute(team.pairs[pair], v.registry.byID[pair.Low], v.registry.byID[pair.High], view.Mode)
	}
	lab.mu.Unlock()
	if wire != nil {
		wire.mu.RLock()
		defer wire.mu.RUnlock()
	}
	if v.peerOnly && ok && (view.Mode == directparty.Relay || view.Mode == directparty.RelayUDP || view.Mode == directparty.LegacyRelay) {
		return "unavailable"
	}
	if !ok || view.Mode == directparty.LegacyRelay {
		return absent
	}
	if !view.Expires.IsZero() && !now.Before(view.Expires) {
		return "expired"
	}
	switch view.Mode {
	case directparty.Direct:
		return "peer_udp"
	case directparty.DirectWSS:
		return "peer_wss"
	case directparty.RelayUDP:
		return "relay_udp"
	case directparty.Relay:
		if wire != nil && wire.owned {
			return "relay_wss"
		}
		return "legacy_relay"
	default:
		return "negotiating"
	}
}

func (v *service) trafficPage(after uint64) map[string]any {
	reg := v.registry
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	a := reg.authority
	a.mu.RLock()
	defer a.mu.RUnlock()
	now := time.Now()
	live := now.Before(a.expires) && now.Sub(a.heartbeat) < 3*time.Second
	rows := make([]teamSample, 0, 16)
	var next uint64
	if roster := a.traffic.active.Load(); roster != nil {
		for _, team := range roster.teams {
			if team.number <= after {
				continue
			}
			if len(rows) == cap(rows) {
				next = rows[len(rows)-1].Number
				break
			}
			rows = append(rows, v.sampleTeam(team, now, live))
		}
	}
	return map[string]any{"version": 1, "boot": reg.boot, "view": reg.view, "at_ms": now.UnixMilli(),
		"teams": rows, "after": next, "media": a.traffic.total.snapshot(),
		"route_events_v1":          v.routeEvents(),
		"direct_actions_subset_v1": v.controlTraffic.signalSnapshot(),
		"http_body_traffic_v1":     v.controlTraffic.snapshot()}
}
