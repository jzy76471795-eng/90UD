package main

import (
	"testing"
	"time"
)

func TestPendingStateCannotAttachAfterNativeBindingOrLeaseChanges(t *testing.T) {
	start := time.Unix(1500, 0)
	old := edgeStateFence{startedAt: start, priorDeadline: start.Add(400 * time.Millisecond), nativeGeneration: 4}
	e := &edgeClient{nativeGeneration: 4}
	view := remoteView{Lease: 750}
	if !old.permitsLocked(e, view, start.Add(200*time.Millisecond)) {
		t.Fatal("fresh response should be authorized by the current native generation")
	}
	if old.permitsLocked(e, view, start.Add(400*time.Millisecond)) {
		t.Fatal("an in-flight response revived the expired previous authority")
	}
	e.nativeGeneration++
	if old.permitsLocked(e, view, start.Add(200*time.Millisecond)) {
		t.Fatal("old application response escaped native generation fencing")
	}
}

func TestGuardedAckDoesNotCrossUDPPathOrAuthorityGeneration(t *testing.T) {
	start := time.Unix(1500, 0)
	path := pathView{Scope: 81, Epoch: 7, Mode: "udp", Revision: 3}
	fence := udpRenewalFence{version: 9, path: path, deadline: start.Add(400 * time.Millisecond), nativeGeneration: 11}
	edge := &edgeClient{
		remote:   remoteView{Version: 9, Active: true, Transport: path, guardedUDPRenew: true, Binding: binding{Actor: 15}},
		native:   nativeReport{Actor: 15, Installed: 9},
		deadline: start.Add(550 * time.Millisecond), nativeAt: start, nativeGeneration: 11, published: 9,
	}
	if !fence.routePermitsLocked(edge, start.Add(150*time.Millisecond)) {
		t.Fatal("a fresher lease for the same scope should not discard an otherwise current UDP renewal")
	}
	if fence.routePermitsLocked(edge, start.Add(400*time.Millisecond)) {
		t.Fatal("late guarded reply reused the newer authority's expiry")
	}
	edge.remote.Transport.Revision++
	if fence.routePermitsLocked(edge, start.Add(150*time.Millisecond)) {
		t.Fatal("stale reply crossed a path revision")
	}
	edge.remote.Transport = path
	edge.nativeGeneration++
	if fence.routePermitsLocked(edge, start.Add(150*time.Millisecond)) {
		t.Fatal("stale reply crossed a native binding generation")
	}
}
