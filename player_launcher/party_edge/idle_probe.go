package main

import "time"

const (
	idleProbeHeader    = "X-Relay-Probe-Policy"
	idleProbeRoute     = "/v1/control/routes/idle-probe-v1"
	activeProbeAge     = 2 * time.Second
	idleProbeInterval  = 4 * time.Second
	idleReportInterval = 4 * time.Second
	idleStatePollTicks = 3
)

func (a *Authority) idleProbes(member uint32, now time.Time) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.idleProbesLocked(member, now)
}

// Caller holds the authority lock. Pending attempts need fresh full probes
// before they receive a route. An old or absent controller falls back to full.
func (a *Authority) idleProbesLocked(member uint32, now time.Time) bool {
	return a.idleProbePolicy && now.Before(a.expires) && now.Sub(a.heartbeat) < 3*time.Second &&
		a.members[member].ID == 0 && a.pending[member].ID == 0 && !a.warmProbeMembers[member]
}
