package main

import (
	"testing"
	"time"
)

func TestMReportLeaseFence(t *testing.T) {
	e, ctx, fail := nativeEdgeFixture(t)
	e.cfg.peerOnly = true
	view := peerView(1)
	view.Transport = pathView{Scope: 9, Epoch: 1, Revision: 1, Mode: "wss"}
	if err := e.installRemote(ctx, view, fail); err != nil {
		t.Fatal(err)
	}
	n := e.native
	n.Installed = 1
	e.nativeExchange(n)
	now := time.Now()
	f := e.reportKeepFence(n)
	if f.node == nil || e.reportCoversKeep(now) {
		t.Fatal("bad fixture or premature skip")
	}
	attempt := e.beginReportAttempt(f, now)
	e.confirmReportAttempt(attempt, now.Add(-400*time.Millisecond), now)
	if e.reportCoversKeep(now) {
		t.Fatal("late response")
	}
	attempt = e.beginReportAttempt(f, now)
	e.confirmReportAttempt(attempt, now, now)
	if !e.reportCoversKeep(now) || e.reportCoversKeep(now.Add(751*time.Millisecond)) {
		t.Fatal("wrong fallback threshold")
	}
	e.pilotWSSDown.Store(true)
	if e.reportCoversKeep(now) {
		t.Fatal("lost WSS must run independent keep")
	}
	e.pilotWSSDown.Store(false)
	e.mu.Lock()
	e.remote.Transport.Epoch++
	e.mu.Unlock()
	if e.reportCoversKeep(now) {
		t.Fatal("stale binding")
	}
}
