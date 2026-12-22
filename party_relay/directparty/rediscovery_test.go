package directparty

import (
	"sync"
	"testing"
	"time"
)

func recoveryFixture(t *testing.T) (*Rediscovery, [4]RecoveryWorker, View, View, time.Time) {
	t.Helper()
	workers := [4]RecoveryWorker{
		{Member: 1, Actor: 11, Session: 111, Context: 21, RelayRecovery: true, UDP: true, WSS: true},
		{Member: 2, Actor: 12, Session: 112, Context: 22, RelayRecovery: true, UDP: true, WSS: true},
		{Member: 3, Actor: 13, Session: 113, Context: 23, RelayRecovery: true, UDP: true, WSS: true},
		{Member: 4, Actor: 14, Session: 114, Context: 24},
	}
	team := Team{Scope: 51, Epoch: 7}
	now := time.Now()
	d, err := NewRediscovery(team, workers[:], RecoveryTiming{
		Attempt: time.Second, ProofAge: 850 * time.Millisecond, Drain: 150 * time.Millisecond,
		Retry: 30 * time.Second, Lease: 3 * time.Second,
	})
	if err != nil {
		t.Fatal("fixture authority invalid")
	}
	ab := View{Team: team, Pair: Pair{1, 2}, Mode: RelayUDP, Revision: 8}
	ac := View{Team: team, Pair: Pair{1, 3}, Mode: Relay, Revision: 11}
	ad := View{Team: team, Pair: Pair{1, 4}, Mode: LegacyRelay, Revision: 2}
	for _, view := range []View{ab, ac, ad} {
		if !d.BindRelay(view, 9, now.Add(3*time.Second), now) {
			t.Fatal("signed relay view unavailable")
		}
	}
	return d, workers, ab, ac, now
}

func TestRediscoveryKeepsSameRelayUntilTwoDirectionalDrains(t *testing.T) {
	d, workers, ab, ac, now := recoveryFixture(t)
	trial, ok := d.Offer(ab.Pair, now)
	if !ok || trial.Target != Direct || trial.Revision <= ab.Revision {
		t.Fatal("UDP-first candidate unavailable")
	}
	direct := ab
	direct.Revision, direct.Mode = trial.Revision, trial.Target
	if !d.Allows(ab, 1, 2, 21, now) || !d.Allows(ab, 2, 1, 41, now) ||
		d.Allows(direct, 1, 2, 21, now) {
		t.Fatal("probing replaced the live relay or started candidate data")
	}
	now = now.Add(10 * time.Millisecond)
	impostor := workers[0]
	impostor.Session++
	if d.Verified(trial, impostor, now, now) ||
		!d.Verified(trial, workers[0], now, now) || d.Armed(trial, workers[0], now) {
		t.Fatal("one direction or a different authenticated session advanced preparation")
	}
	if !d.Verified(trial, workers[1], now, now) || !d.Armed(trial, workers[0], now) ||
		d.Frozen(trial, workers[0], 30, now) {
		t.Fatal("one prepared receiver advanced the drain")
	}
	if !d.Armed(trial, workers[1], now) || !d.Frozen(trial, workers[0], 30, now) ||
		d.Frozen(trial, workers[0], 31, now) {
		t.Fatal("could not install an immutable sender cutoff")
	}
	if !d.Allows(ab, 1, 2, 30, now) || d.Allows(ab, 1, 2, 31, now) ||
		!d.Allows(ab, 2, 1, 41, now) || !d.Allows(ac, 1, 3, 90, now) {
		t.Fatal("freeze lost an already-issued datagram or disturbed another direction or pair")
	}
	if _, ok := d.Commit(trial, now); ok || d.Drained(trial, workers[0], 30, now) ||
		d.Drained(trial, workers[1], 29, now) || !d.Drained(trial, workers[1], 30, now) {
		t.Fatal("a sender or mismatched cutoff was accepted as the receiver drain")
	}
	if d.Allows(ab, 1, 2, 30, now) || !d.Allows(ab, 2, 1, 41, now) ||
		d.Allows(direct, 2, 1, 42, now) {
		t.Fatal("old completed direction was allowed again or candidate emitted too early")
	}
	if !d.Frozen(trial, workers[1], 41, now) || !d.Drained(trial, workers[0], 41, now) {
		t.Fatal("reverse drain failed")
	}
	committed, ok := d.Commit(trial, now)
	if !ok || committed.Revision != trial.Revision || committed.Mode != Direct ||
		d.Allows(ab, 1, 2, 29, now) || d.Allows(ab, 2, 1, 40, now) ||
		d.Allows(committed, 1, 2, 30, now) || d.Allows(committed, 2, 1, 41, now) ||
		!d.Allows(committed, 1, 2, 31, now) || !d.Allows(committed, 2, 1, 42, now) ||
		!d.Allows(ac, 3, 1, 90, now) {
		t.Fatal("commit did not fence both old directions or disturbed another pair")
	}
}

func TestRediscoveryTimeoutKeepsRelayAndDoesNotReuseAbortedRevision(t *testing.T) {
	d, workers, ab, _, now := recoveryFixture(t)
	first, ok := d.Offer(ab.Pair, now)
	if !ok || !d.Verified(first, workers[0], now, now) || !d.Verified(first, workers[1], now, now) ||
		!d.Armed(first, workers[0], now) || !d.Armed(first, workers[1], now) || !d.Frozen(first, workers[0], 15, now) {
		t.Fatal("could not prepare timeout case")
	}
	timedOut := now.Add(151 * time.Millisecond)
	if _, ok := d.Commit(first, timedOut); ok || !d.Allows(ab, 1, 2, 16, timedOut) ||
		d.Drained(first, workers[1], 15, timedOut) {
		t.Fatal("timed-out transition did not keep the authorized relay")
	}
	if _, ok := d.Offer(ab.Pair, timedOut.Add(29*time.Second)); ok {
		t.Fatal("failed probe did not back off")
	}
	retry := timedOut.Add(30 * time.Second)
	if !d.BindRelay(ab, 9, retry.Add(3*time.Second), retry) {
		t.Fatal("current authority heartbeat unavailable after backoff")
	}
	second, ok := d.Offer(ab.Pair, retry)
	if !ok || second.Target != DirectWSS || second.Attempt == first.Attempt || second.Revision <= first.Revision ||
		second.Relay != ab {
		t.Fatal("secondary candidate reused stale authorization or interrupted relay")
	}
	if _, ok := d.Offer(Pair{1, 4}, now); ok {
		t.Fatal("legacy pair unexpectedly allocated a candidate")
	}
}

func TestConcurrentSignedRelayChangeWinsOverOldCommit(t *testing.T) {
	d, workers, ab, ac, now := recoveryFixture(t)
	trial, ok := d.Offer(ab.Pair, now)
	if !ok || !d.Verified(trial, workers[0], now, now) || !d.Verified(trial, workers[1], now, now) ||
		!d.Armed(trial, workers[0], now) || !d.Armed(trial, workers[1], now) ||
		!d.Frozen(trial, workers[0], 17, now) || !d.Frozen(trial, workers[1], 11, now) ||
		!d.Drained(trial, workers[0], 11, now) || !d.Drained(trial, workers[1], 17, now) {
		t.Fatal("fixture candidate not ready")
	}
	newer := ab
	newer.Revision = trial.Revision + 1
	var group sync.WaitGroup
	changed := make(chan struct{})
	group.Add(2)
	go func() {
		defer group.Done()
		if !d.BindRelay(newer, 10, now.Add(3*time.Second), now) {
			t.Error("newer signed relay change was rejected")
		}
		close(changed)
	}()
	go func() {
		defer group.Done()
		<-changed
		if _, ok := d.Commit(trial, now); ok || d.Allows(ab, 1, 2, 18, now) ||
			!d.Allows(newer, 1, 2, 18, now) || !d.Allows(ac, 3, 1, 24, now) {
			t.Error("a ready but stale candidate or media escaped its authority fence")
		}
	}()
	group.Wait()
}

func TestRediscoveryCannotOutliveSignedOwnership(t *testing.T) {
	d, workers, ab, _, now := recoveryFixture(t)
	expires := now.Add(250 * time.Millisecond)
	if !d.BindRelay(ab, 9, expires, now) {
		t.Fatal("authority expiry fixture was refused")
	}
	trial, ok := d.Offer(ab.Pair, now)
	if !ok || !trial.Deadline.Equal(expires) ||
		!d.Verified(trial, workers[0], now, now) || !d.Verified(trial, workers[1], now, now) ||
		!d.Armed(trial, workers[0], now) || !d.Armed(trial, workers[1], now) {
		t.Fatal("authority expiry fixture was not prepared")
	}
	if _, ok := d.Current(ab.Pair, expires); ok || d.Allows(ab, 1, 2, 2, expires) ||
		d.Frozen(trial, workers[0], 1, expires) {
		t.Fatal("relay or candidate survived expiration of signed authority")
	}
}
