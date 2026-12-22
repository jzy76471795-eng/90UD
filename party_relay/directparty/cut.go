package directparty

import "time"

// Only a completed recovery for the still active relay and the latest
// reserved revision may take over. Never promote a proof-only trial directly.
func (c *Coordinator) PromoteRecovery(d *Rediscovery, t Trial, now time.Time) (View, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, _ := c.get(t.Relay, t.Relay.Pair.Low, t.Relay.Mode, now)
	if d == nil || r == nil || r.view != t.Relay || r.revisionFloor != t.Revision || t.Revision <= r.view.Revision ||
		(t.Relay.Mode != Relay && t.Relay.Mode != RelayUDP) ||
		(t.Target != Direct && (t.Target != DirectWSS || !r.peerWSS)) {
		return View{}, false
	}
	v, ok := d.Commit(t, now)
	if !ok || v.Team != r.view.Team || v.Pair != r.view.Pair || v.Revision != t.Revision || v.Mode != t.Target || !now.Before(v.Expires) {
		return View{}, false
	}
	r.view = v
	r.consent = [2]time.Time{now, now}
	r.proved, r.installed = bothSides, bothSides
	return v, true
}
