package main

import (
	"context"
	"time"
)

// Publication and native installation can trail a roster update. Recheck
// locally before spending a shared signaling slot and waiting 500ms on an
// uninstalled view. No connection, key or proof survives a changed binding.
// pilotCall still validates the live lease before and after every request.
func (e *edgeClient) waitRosterInstall(ctx context.Context, f pilotFence) error {
	started := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		e.mu.RLock()
		same := f.sameBindingLocked(e)
		ready := same && f.currentLocked(e, time.Now())
		e.mu.RUnlock()
		if !same {
			return errPilotPrior
		}
		if ready {
			return nil
		}
		// Short local checks only for the first normal multiplayer interval.
		delay := pilotCadence
		if time.Since(started) < f.cadence(pilotCadence) {
			delay = 20 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}
