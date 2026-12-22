package main

import (
	"testing"
	"time"
)

func TestB3KeepBoundaries(t *testing.T) {
	for _, name := range []string{"stable", "ack_late", "ack_limit", "ack_slack", "ack_threshold", "near_state_deadline", "expired_state", "epoch", "version", "route_failed", "websocket_down", "handoff", "cut_gate", "pending_wire", "near_wire_deadline"} {
		t.Run(name, func(t *testing.T) {
			e, ctx, fail := nativeEdgeFixture(t)
			e.cfg.peerOnly = true
			v := peerView(1)
			v.Transport = pathView{Scope: 9, Epoch: 1, Revision: 1, Mode: "wss"}
			if err := e.installRemote(ctx, v, fail); err != nil {
				t.Fatal("fixture")
			}
			n := e.native
			n.Installed = 1
			e.nativeExchange(n)
			f := e.reportKeepFence(n)
			if f.node == nil {
				t.Fatal("missing fixture")
			}
			now := time.Now()
			e.mu.Lock()
			e.deadline = now.Add(2 * time.Second)
			e.mu.Unlock()
			elapsed := time.Duration(0)
			if name == "ack_late" {
				elapsed = 351 * time.Millisecond
			}
			if name == "ack_limit" {
				elapsed = 350 * time.Millisecond
			}
			e.noteReportKeep(f, now.Add(-elapsed), now)
			e.mu.Lock()
			switch name {
			case "ack_slack":
				now = now.Add(749 * time.Millisecond)
			case "ack_threshold":
				now = now.Add(750 * time.Millisecond)
			case "near_state_deadline":
				e.deadline = now.Add(300 * time.Millisecond)
			case "expired_state":
				e.deadline = now
			case "epoch":
				e.remote.Transport.Epoch++
			case "version":
				e.remote.Version++
			case "route_failed":
				e.pathFailed = true
			case "websocket_down":
				e.pilotWSSDown.Store(true)
			case "handoff":
				f.node.handoff = &pendingUDP{}
			case "cut_gate":
				f.node.cutGate = make(chan struct{})
			case "pending_wire":
				f.node.partyWire.mode = partyWireWaiting
			case "near_wire_deadline":
				f.node.partyWire.mode = partyWireDirectUDP
				f.node.partyWire.until = now.Add(300 * time.Millisecond)
			}
			e.mu.Unlock()

			want := name == "stable" || name == "ack_slack" || name == "ack_limit"
			if e.reportCoversKeep(now) != want {
				t.Fatal("unexpected keep decision")
			}
			e.mu.Lock()
			f.node.cutGate = nil
			f.node.handoff = nil
			f.node.partyWire = partyWireRoute{}
			e.mu.Unlock()
		})
	}
}

// Adapter for older tests which submit a completed synthetic report.
func (e *edgeClient) noteReportKeep(f pilotFence, start, now time.Time) {
	e.confirmReportAttempt(e.beginReportAttempt(f, start), start, now)
}
func TestWSequence(t *testing.T) {
	e, ctx, fail := nativeEdgeFixture(t)
	e.cfg.peerOnly = true
	v := peerView(1)
	v.Transport = pathView{Scope: 9, Epoch: 1, Revision: 1, Mode: "wss"}
	if err := e.installRemote(ctx, v, fail); err != nil {
		t.Fatal("fixture")
	}
	n := e.native
	n.Installed = 1
	e.nativeExchange(n)
	f := e.reportKeepFence(n)
	now := time.Now()
	e.mu.Lock()
	e.deadline = now.Add(4 * time.Second)
	e.mu.Unlock()
	first := e.beginReportAttempt(f, now)
	e.confirmReportAttempt(first, now, now)
	if !e.reportCoversKeep(now) {
		t.Fatal("stable")
	}
	next := e.beginReportAttempt(f, now)
	if e.reportCoversKeep(now) {
		t.Fatal("missing response reused old report")
	}
	e.confirmReportAttempt(first, now, now)
	if e.reportCoversKeep(now) {
		t.Fatal("late old response")
	}
	e.confirmReportAttempt(next, now, now.Add(351*time.Millisecond))
	if e.reportCoversKeep(now) {
		t.Fatal("late new response")
	}
	sent := e.beginReportAttempt(f, now)
	e.mu.Lock()
	f.node.partyWire.revision++
	e.mu.Unlock()
	e.confirmReportAttempt(sent, now, now)
	if e.reportCoversKeep(now) {
		t.Fatal("changed in flight")
	}
	e.noteReportKeep(f, now, now)
	if !e.reportCoversKeep(now) {
		t.Fatal("fresh response")
	}
	e.mu.Lock()
	f.node.partyWire.revision++
	e.mu.Unlock()
	if e.reportCoversKeep(now) {
		t.Fatal("changed after response")
	}
	for _, ms := range []int{400, 401} {
		e.mu.Lock()
		e.deadline = now.Add(time.Duration(ms) * time.Millisecond)
		e.mu.Unlock()
		e.noteReportKeep(f, now, now)
		if e.reportCoversKeep(now) != (ms > 400) {
			t.Fatal("deadline boundary")
		}
	}
}
