package directparty

import (
	"errors"
	"sync"
	"time"
)

const maxPartySize = 4

// Team refers to the existing signed game authority, independent of the data carrier.
type Team struct {
	Scope uint64
	Epoch uint64
}

type Member struct {
	ID        uint32
	Direct    bool // Peer UDP capability.
	DirectWSS bool // Peer WSS capability.
}

// Pair identifies one bidirectional route. Low and High are ordered member IDs.
type Pair struct {
	Low  uint32
	High uint32
}

type Mode uint8

const (
	Probing Mode = iota + 1
	Installing
	Direct
	Relay // WSS is the first server path.
	RelayUDP
	LegacyRelay
	ProbingWSS
	InstallingWSS
	DirectWSS
)

// View is an authenticated control-plane decision once encoded by the caller.
// Only Direct and Relay permit game payload, and only for the exact revision.
type View struct {
	Team     Team
	Pair     Pair
	Revision uint64
	Mode     Mode
	Expires  time.Time
}

func (v View) Allows(other View, from, to uint32) bool {
	if (v.Mode != Direct && v.Mode != DirectWSS && v.Mode != Relay && v.Mode != RelayUDP && v.Mode != LegacyRelay) || v.Team != other.Team ||
		v.Pair != other.Pair || v.Revision != other.Revision || v.Mode != other.Mode {
		return false
	}
	return (from == v.Pair.Low && to == v.Pair.High) ||
		(from == v.Pair.High && to == v.Pair.Low)
}

type route struct {
	revisionFloor uint64
	view          View
	deadline      time.Time
	peerWSS       bool
	proved        uint8
	installed     uint8
	consent       [2]time.Time
}

const bothSides uint8 = 3

type Coordinator struct {
	mu     sync.Mutex
	team   Team
	routes map[Pair]*route
	probe  time.Duration
	lease  time.Duration
}

func New(probe, lease time.Duration) (*Coordinator, error) {
	if probe <= 0 || lease <= 0 {
		return nil, errors.New("direct party timings must be positive")
	}
	return &Coordinator{probe: probe, lease: lease}, nil
}

// Begin is called only from fresh signed game authority. Routine authority
// heartbeats must not call it. A new roster must come with a new team epoch.
func (c *Coordinator) Begin(team Team, members []Member, now time.Time) error {
	return c.BeginScoped(team, members, now, nil)
}
func (c *Coordinator) BeginScoped(team Team, members []Member, now time.Time, allowWSS func(Pair) bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if team.Scope == 0 || team.Epoch <= c.team.Epoch || len(members) > maxPartySize {
		return errors.New("invalid direct party authority")
	}
	membersByID := make(map[uint32]bool, len(members))
	for _, member := range members {
		if _, exists := membersByID[member.ID]; exists || member.ID == 0 {
			return errors.New("invalid direct party member")
		}
		membersByID[member.ID] = member.Direct
	}
	routes := make(map[Pair]*route)
	for i, low := range members {
		for _, high := range members[i+1:] {
			pair := Pair{Low: min(low.ID, high.ID), High: max(low.ID, high.ID)}
			r := &route{
				view:    View{Team: team, Pair: pair, Revision: 1, Mode: LegacyRelay},
				peerWSS: low.DirectWSS && high.DirectWSS && (allowWSS == nil || allowWSS(pair)),
			}
			switch {
			case low.Direct && high.Direct:
				r.startProbe(Probing, now.Add(c.probe))
			case r.peerWSS:
				r.startProbe(ProbingWSS, now.Add(c.probe))
			}
			routes[pair] = r
		}
	}
	c.team, c.routes = team, routes
	return nil
}

// Inspect never expires a trial or changes the selected route. Callers report
// past deadlines separately instead of making a traffic sample trigger fallback.
func (c *Coordinator) Inspect(pair Pair) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.routes[pair]
	if r == nil {
		return View{}, false
	}
	return r.view, true
}

func (c *Coordinator) Current(pair Pair, now time.Time) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.routes[pair]
	if r == nil {
		return View{}, false
	}
	r.expire(now, c.probe)
	return r.view, true
}

// Verified reports one side's authenticated round trip over the actual
// candidate link. The caller verifies the peer and challenge outside this type.
func (c *Coordinator) Verified(ref View, member uint32, now time.Time) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, side := c.get(ref, member, ref.Mode, now)
	if r == nil || (r.view.Mode != Probing && r.view.Mode != ProbingWSS) {
		return View{}, false
	}
	r.proved |= 1 << side
	if r.proved == bothSides {
		mode := Installing
		if r.view.Mode == ProbingWSS {
			mode = InstallingWSS
		}
		r.advance(mode, r.deadline)
	}
	return r.view, true
}

// Installed confirms the receive path is ready for the next committed
// revision. Both endpoints must install before any direct payload is sent.
func (c *Coordinator) Installed(ref View, member uint32, now time.Time) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, side := c.get(ref, member, ref.Mode, now)
	if r == nil || (r.view.Mode != Installing && r.view.Mode != InstallingWSS) {
		return View{}, false
	}
	r.installed |= 1 << side
	if r.installed == bothSides {
		mode := Direct
		if r.view.Mode == InstallingWSS {
			mode = DirectWSS
		}
		r.consent[0], r.consent[1] = now, now
		r.advance(mode, now.Add(c.lease))
	}
	return r.view, true
}

// CanChallenge is read-only. A post-install poll may share the exact clock
// tick of commit or arrive out of order. Do not issue a challenge that
// Consent cannot accept. The named member will *return* the challenge.
func (c *Coordinator) CanChallenge(ref View, member uint32, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.routes[ref.Pair]
	if r == nil || ref.Team != c.team || r.view.Revision != ref.Revision || r.view.Mode != ref.Mode ||
		(ref.Mode != Direct && ref.Mode != DirectWSS) || !now.Before(r.view.Expires) {
		return false
	}
	if member == ref.Pair.Low {
		return now.After(r.consent[0])
	}
	return member == ref.Pair.High && now.After(r.consent[1])
}

// Consent updates one side's proof of continued direct reachability.
func (c *Coordinator) Consent(ref View, member uint32, observed, now time.Time) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, side := c.get(ref, member, ref.Mode, now)
	if r == nil || (r.view.Mode != Direct && r.view.Mode != DirectWSS) || !observed.After(r.consent[side]) || observed.After(now) {
		return View{}, false
	}
	r.consent[side] = observed
	r.view.Expires = minTime(r.consent[0], r.consent[1]).Add(c.lease)
	return r.view, true
}

// Fallback lets either authorized endpoint abandon its own path. It is
// terminal for this team/pair episode. Other pairs keep their revisions.
func (c *Coordinator) Fallback(ref View, member uint32, now time.Time) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, _ := c.get(ref, member, ref.Mode, now)
	if r == nil || !r.fallback(now, c.probe) {
		return View{}, false
	}
	return r.view, true
}

// WSSUnavailable is called only after the service confirms the WSS leg cannot
// carry this pair. It cannot be used to skip direct probes or the WSS route.
func (c *Coordinator) WSSUnavailable(ref View, member uint32, now time.Time) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, _ := c.get(ref, member, Relay, now)
	if r == nil {
		return View{}, false
	}
	r.advance(RelayUDP, time.Time{})
	return r.view, true
}

func (c *Coordinator) get(ref View, member uint32, mode Mode, now time.Time) (*route, uint8) {
	if ref.Team != c.team || (member != ref.Pair.Low && member != ref.Pair.High) {
		return nil, 0
	}
	r := c.routes[ref.Pair]
	if r == nil {
		return nil, 0
	}
	r.expire(now, c.probe)
	if r.view.Revision != ref.Revision || r.view.Mode != mode || ref.Mode != mode {
		return nil, 0
	}
	if member == ref.Pair.High {
		return r, 1
	}
	return r, 0
}

// ReserveRecoveryRevision is called with the product media publication fence.
// Current and transmitted media keep their existing revision until a route transition.
func (c *Coordinator) ReserveRecoveryRevision(ref View, minimum uint64, now time.Time) (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, _ := c.get(ref, ref.Pair.Low, ref.Mode, now)
	if r == nil || (ref.Mode != Relay && ref.Mode != RelayUDP) ||
		minimum == 0 || minimum >= ^uint64(0)-1 || r.revisionFloor >= ^uint64(0)-2 {
		return 0, false
	}
	r.revisionFloor = max(minimum, max(r.revisionFloor, r.view.Revision)+1)
	return r.revisionFloor, true
}

func (r *route) advance(mode Mode, expires time.Time) {
	r.view.Revision = max(r.view.Revision, r.revisionFloor) + 1
	r.view.Mode, r.view.Expires = mode, expires
}

func (r *route) startProbe(mode Mode, deadline time.Time) {
	r.view.Mode, r.view.Expires, r.deadline = mode, deadline, deadline
	r.proved, r.installed = 0, 0
}

func (r *route) fallback(now time.Time, probe time.Duration) bool {
	switch r.view.Mode {
	case Probing, Installing, Direct:
		if r.peerWSS {
			r.view.Revision++
			r.startProbe(ProbingWSS, now.Add(probe))
			return true
		}
	case ProbingWSS, InstallingWSS, DirectWSS:
	default:
		return false
	}
	r.advance(Relay, time.Time{})
	return true
}

func (r *route) expire(now time.Time, probe time.Duration) {
	if !r.view.Expires.IsZero() && !now.Before(r.view.Expires) {
		r.fallback(now, probe)
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
