package directparty

import (
	"errors"
	"sync"
	"time"
)

// RecoveryWorker is the already authenticated live game/edge identity. The
// surrounding control service verifies the signed roster and actual proofs.
type RecoveryWorker struct {
	Member        uint32
	Actor         uint32
	Session       uint64
	Context       uint32
	RelayRecovery bool
	UDP           bool
	WSS           bool
}

type RecoveryTiming struct {
	Attempt  time.Duration
	ProofAge time.Duration
	Drain    time.Duration
	Retry    time.Duration
	Lease    time.Duration
}

// A Trial is control-plane state. Its candidate revision is never a data
// route until Commit. Later trials never reuse an aborted candidate revision.
type Trial struct {
	Relay     View
	Authority uint64
	Attempt   uint64
	Revision  uint64
	Target    Mode
	Deadline  time.Time
}

type pendingRecovery struct {
	trial   Trial
	opened  time.Time
	proofs  [2]time.Time
	armed   [2]bool
	drainBy time.Time
	frozen  [2]bool
	cutoff  [2]uint64
	drained [2]bool
}

type recoveryRoute struct {
	view            View
	authority       uint64
	authorityUntil  time.Time
	committedCutoff [2]uint64
	workers         [2]RecoveryWorker
	candidate       *pendingRecovery
	reserved        uint64
	retryAfter      time.Time
	udpTried        bool
}

// Rediscovery is a local protocol model for one signed roster. It does not
// add networking, change the existing Coordinator, or discover endpoints.
type Rediscovery struct {
	mu      sync.Mutex
	team    Team
	roster  map[uint32]RecoveryWorker
	routes  map[Pair]*recoveryRoute
	timing  RecoveryTiming
	attempt uint64
}

func NewRediscovery(team Team, roster []RecoveryWorker, timing RecoveryTiming) (*Rediscovery, error) {
	if team.Scope == 0 || team.Epoch == 0 || len(roster) < 2 || len(roster) > maxPartySize ||
		timing.Attempt <= 0 || timing.ProofAge <= 0 || timing.Drain <= 0 ||
		timing.Retry <= 0 || timing.Lease <= 0 {
		return nil, errors.New("invalid rediscovery authority or timing")
	}
	d := &Rediscovery{team: team, roster: make(map[uint32]RecoveryWorker, len(roster)),
		routes: make(map[Pair]*recoveryRoute), timing: timing}
	for _, worker := range roster {
		if worker.Member == 0 || worker.Actor == 0 || worker.Session == 0 ||
			worker.Context == 0 || d.roster[worker.Member].Member != 0 {
			return nil, errors.New("invalid recovery worker binding")
		}
		d.roster[worker.Member] = worker
	}
	return d, nil
}

// BindRelay is called only for authenticated currently usable relay authority.
// A changed roster or actor/session context requires a new signed team epoch
// and a new Rediscovery instance, as in the existing Coordinator.
func (d *Rediscovery) BindRelay(view View, authority uint64, authorityUntil, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if view.Team != d.team || authority == 0 || !now.Before(authorityUntil) ||
		view.Revision == 0 || view.Pair.Low >= view.Pair.High ||
		(view.Mode != Relay && view.Mode != RelayUDP && view.Mode != LegacyRelay) ||
		(!view.Expires.IsZero() && !now.Before(view.Expires)) {
		return false
	}
	low, high := d.roster[view.Pair.Low], d.roster[view.Pair.High]
	if low.Member == 0 || high.Member == 0 {
		return false
	}
	r := d.routes[view.Pair]
	if r == nil {
		d.routes[view.Pair] = &recoveryRoute{view: view, authority: authority, authorityUntil: authorityUntil,
			workers: [2]RecoveryWorker{low, high}, reserved: view.Revision}
		return true
	}
	if authority < r.authority || view.Revision < r.view.Revision ||
		(view.Revision == r.view.Revision && view.Mode != r.view.Mode) {
		return false
	}
	if r.authority != authority || r.view != view {
		d.cancel(r, now)
		if r.view.Revision != view.Revision {
			r.udpTried = false
			r.reserved = max(r.reserved, view.Revision)
		}
		r.view, r.authority = view, authority
	}
	r.authorityUntil = authorityUntil
	return true
}

// Offer keeps the current relay data route. The next eligible attempt is UDP
// first, then WSS after UDP could not be prepared. Old peers do not opt in.
func (d *Rediscovery) Offer(pair Pair, now time.Time) (Trial, bool) {
	return d.offer(pair, now, nil)
}

// OfferReserved burns the candidate revision inside the active carrier's authority.
func (d *Rediscovery) OfferReserved(pair Pair, now time.Time, reserve func(uint64) (uint64, bool)) (Trial, bool) {
	if reserve == nil {
		return Trial{}, false
	}
	return d.offer(pair, now, reserve)
}

func (d *Rediscovery) offer(pair Pair, now time.Time, reserve func(uint64) (uint64, bool)) (Trial, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.routes[pair]
	if r == nil {
		return Trial{}, false
	}
	d.expire(r, now)
	if (r.view.Mode != Relay && r.view.Mode != RelayUDP) || !d.current(r, now) ||
		r.candidate != nil || now.Before(r.retryAfter) ||
		!r.workers[0].RelayRecovery || !r.workers[1].RelayRecovery ||
		d.attempt == ^uint64(0) || r.reserved == ^uint64(0) {
		return Trial{}, false
	}
	target := Direct
	if !r.workers[0].UDP || !r.workers[1].UDP || r.udpTried {
		if !r.workers[0].WSS || !r.workers[1].WSS {
			if !r.workers[0].UDP || !r.workers[1].UDP {
				return Trial{}, false
			}
		} else {
			target = DirectWSS
		}
	}
	next := r.reserved + 1
	if reserve != nil {
		var ok bool
		next, ok = reserve(next)
		if !ok || next <= r.reserved {
			return Trial{}, false
		}
	}
	d.attempt++
	r.reserved = next
	deadline := minTime(now.Add(d.timing.Attempt), r.authorityUntil)
	if !r.view.Expires.IsZero() {
		deadline = minTime(deadline, r.view.Expires)
	}
	trial := Trial{Relay: r.view, Authority: r.authority, Attempt: d.attempt,
		Revision: r.reserved, Target: target, Deadline: deadline}
	r.candidate = &pendingRecovery{trial: trial, opened: now}
	return trial, true
}

// Verified records one direction's actual authenticated peer reachability.
// The edge receipt and both socket bindings are checked by the caller.
func (d *Rediscovery) Verified(trial Trial, worker RecoveryWorker, observed, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, p := d.pending(trial, now)
	if p == nil || observed.Before(p.opened) || observed.After(now) || now.Sub(observed) >= d.timing.ProofAge {
		return false
	}
	side := r.side(worker)
	if side < 0 || !observed.After(p.proofs[side]) {
		return false
	}
	p.proofs[side] = observed
	return true
}

// Armed means the edge installed an isolated receiver for the exact trial.
// Starting the drain still waits for both workers and both fresh proofs.
func (d *Rediscovery) Armed(trial Trial, worker RecoveryWorker, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, p := d.pending(trial, now)
	if p == nil || !d.proofsFresh(p, now) {
		return false
	}
	side := r.side(worker)
	if side < 0 {
		return false
	}
	p.armed[side] = true
	if p.armed[0] && p.armed[1] && p.drainBy.IsZero() {
		p.drainBy = minTime(p.trial.Deadline, now.Add(d.timing.Drain))
	}
	return true
}

// Frozen confirms the sender stopped emitting on the old relay and began
// buffering new application data. cutoff is the last logical datagram ID
// it issued on the old route, or zero if none has been issued.
func (d *Rediscovery) Frozen(trial Trial, sender RecoveryWorker, cutoff uint64, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, p := d.pending(trial, now)
	if p == nil || p.drainBy.IsZero() || !d.proofsFresh(p, now) {
		return false
	}
	side := r.side(sender)
	if side < 0 || cutoff < r.committedCutoff[side] {
		return false
	}
	if p.frozen[side] {
		return p.cutoff[side] == cutoff
	}
	p.frozen[side], p.cutoff[side] = true, cutoff
	return true
}

// Drained is signed by the receiver, not the sender. It confirms that every
// old logical datagram through this cutoff has been resolved by the carrier's
// ordering/delivery fence. A highest-seen UDP sequence alone cannot do this.
func (d *Rediscovery) Drained(trial Trial, receiver RecoveryWorker, through uint64, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, p := d.pending(trial, now)
	if p == nil || !d.proofsFresh(p, now) {
		return false
	}
	side := r.side(receiver)
	if side < 0 || !p.frozen[1-side] || through != p.cutoff[1-side] {
		return false
	}
	p.drained[1-side] = true
	return true
}

// Commit atomically selects the candidate only after both old directions are
// frozen and drained. Clients need this exact authenticated result before
// sending or delivering native traffic through the candidate.
func (d *Rediscovery) Commit(trial Trial, now time.Time) (View, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, p := d.pending(trial, now)
	if p == nil || !p.drained[0] || !p.drained[1] || !d.proofsFresh(p, now) {
		return View{}, false
	}
	r.view.Mode, r.view.Revision = p.trial.Target, p.trial.Revision
	r.view.Expires = minTime(now.Add(d.timing.Lease), r.authorityUntil)
	r.committedCutoff = p.cutoff
	r.candidate = nil
	return r.view, true
}

// Abort retains the existing relay. Workers need the authoritative outcome
// before releasing buffered datagrams onto either carrier.
func (d *Rediscovery) Abort(trial Trial, worker RecoveryWorker, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, p := d.pending(trial, now)
	if p == nil || r.side(worker) < 0 {
		return false
	}
	d.cancel(r, now)
	return true
}

func (d *Rediscovery) Current(pair Pair, now time.Time) (View, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.routes[pair]
	if r == nil {
		return View{}, false
	}
	d.expire(r, now)
	return r.view, d.current(r, now)
}

// Allows checks the exact media revision at admission or final send. During
// the drain old packets already issued up to their sender cutoff can finish.
func (d *Rediscovery) Allows(media View, from, to uint32, logicalDatagram uint64, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.routes[media.Pair]
	if r == nil || logicalDatagram == 0 {
		return false
	}
	d.expire(r, now)
	if !d.current(r, now) || !r.view.Allows(media, from, to) {
		return false
	}
	side := 0
	if from == r.view.Pair.High {
		side = 1
	}
	if logicalDatagram <= r.committedCutoff[side] {
		return false
	}
	p := r.candidate
	if p == nil {
		return true
	}
	return !p.frozen[side] || (!p.drained[side] && logicalDatagram <= p.cutoff[side])
}

func (d *Rediscovery) pending(trial Trial, now time.Time) (*recoveryRoute, *pendingRecovery) {
	r := d.routes[trial.Relay.Pair]
	if r == nil {
		return nil, nil
	}
	d.expire(r, now)
	if p := r.candidate; p != nil && d.current(r, now) && p.trial == trial &&
		r.view == trial.Relay && r.authority == trial.Authority {
		return r, p
	}
	return nil, nil
}

func (r *recoveryRoute) side(worker RecoveryWorker) int {
	for i, expected := range r.workers {
		if worker == expected {
			return i
		}
	}
	return -1
}

func (d *Rediscovery) current(r *recoveryRoute, now time.Time) bool {
	return now.Before(r.authorityUntil) && (r.view.Expires.IsZero() || now.Before(r.view.Expires))
}

func (d *Rediscovery) proofsFresh(p *pendingRecovery, now time.Time) bool {
	for _, t := range p.proofs {
		if t.IsZero() || now.Before(t) || now.Sub(t) >= d.timing.ProofAge {
			return false
		}
	}
	return true
}

func (d *Rediscovery) cancel(r *recoveryRoute, now time.Time) {
	if r.candidate == nil {
		return
	}
	r.udpTried = r.candidate.trial.Target == Direct
	r.candidate = nil
	r.retryAfter = now.Add(d.timing.Retry)
}

func (d *Rediscovery) expire(r *recoveryRoute, now time.Time) {
	p := r.candidate
	if p != nil && (!d.current(r, now) || !now.Before(p.trial.Deadline) ||
		(!p.drainBy.IsZero() && !now.Before(p.drainBy))) {
		d.cancel(r, now)
	}
}
