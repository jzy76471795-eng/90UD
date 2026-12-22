package directparty

import "time"

// RestartPeer starts a new bilateral trial. No retired receipt, secret or revision carries over.
func (c *Coordinator) RestartPeer(v View, now time.Time) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, _ := c.get(v, v.Pair.Low, Relay, now)
	if r == nil || r.revisionFloor > ^uint64(0)-4 || v.Revision > ^uint64(0)-4 {
		return View{}, false
	}
	r.advance(Probing, now.Add(c.probe))
	r.startProbe(Probing, now.Add(c.probe))
	r.consent = [2]time.Time{}
	return r.view, true
}

// StageUDP gives an independent, short-lived UDP trial a reserved revision range.
// No media decision or lease on the live WSS route is modified.
func (c *Coordinator) StageUDP(v View, now time.Time) (*Coordinator, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, _ := c.get(v, v.Pair.Low, DirectWSS, now)
	if r == nil || max(r.view.Revision, r.revisionFloor) > ^uint64(0)-5 {
		return nil, false
	}
	rev := max(r.view.Revision, r.revisionFloor) + 1
	r.revisionFloor = rev + 2
	probe := &route{view: View{Team: v.Team, Pair: v.Pair, Revision: rev}}
	probe.startProbe(Probing, now.Add(c.probe))
	return &Coordinator{team: c.team, probe: c.probe, lease: c.lease, routes: map[Pair]*route{v.Pair: probe}}, true
}
func (c *Coordinator) FinishUDP(v View, trial *Coordinator, now time.Time) (View, bool) {
	if trial == nil || trial == c {
		return View{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r, _ := c.get(v, v.Pair.Low, DirectWSS, now)
	if r == nil {
		return View{}, false
	}
	trial.mu.Lock()
	defer trial.mu.Unlock()
	p := trial.routes[v.Pair]
	if p == nil || p.view.Team != v.Team || p.view.Pair != v.Pair || p.view.Mode != Direct ||
		p.view.Revision != r.revisionFloor || p.view.Revision <= v.Revision || p.proved != bothSides || p.installed != bothSides || !now.Before(p.view.Expires) {
		return View{}, false
	}
	r.view = p.view
	r.proved = p.proved
	r.installed = p.installed
	r.consent = p.consent
	return r.view, true
}
