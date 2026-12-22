package main

import (
	"time"
)

// All accesses occur inside the existing authority, team and pair fences.
// Both reports are required. A retry may advance delivery, never change
// the sent cutoff or rewrite the contents for a given delivery count.
func (state *directRecoveryState) cutover(team *directTeam, side int, report cutProof, now time.Time) (bool, bool) {
	trial := state.trial
	if !state.proofsFresh(now) || state.ready != [2]bool{true, true} || trial.Revision == 0 {
		return false, false
	}
	if prev := state.cuts[side]; prev != nil {
		if report.Sent != prev.Sent || report.Out != prev.Out || report.Delivered < prev.Delivered || (report.Delivered == prev.Delivered && report.In != prev.In) {
			return false, false
		}
	}
	if !state.model.Frozen(trial, state.workers[side], report.Sent, now) {
		return false, false
	}
	state.cuts[side] = &report
	other := state.cuts[1-side]
	if other == nil || !report.matches(*other) {
		return false, true
	}
	for i, w := range state.workers {
		if !state.model.Drained(trial, w, state.cuts[i].Delivered, now) {
			return false, false
		}
	}
	view, ok := team.coordinator.PromoteRecovery(state.model, trial, now)
	if !ok {
		return false, false
	}
	record := state.exchange
	record.actors = state.actors
	team.pairs[view.Pair] = &record
	return true, true
}
