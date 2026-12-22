package main

import (
	"testing"
	"time"
)

func TestPushedStateRespectsNativeChangeAndLaterPoll(t *testing.T) {
	now := time.Unix(17200, 0)
	e := &edgeClient{nativeGeneration: 4, nativeChangedAt: now.Add(-120 * time.Millisecond)}
	if _, ok := e.pushedStateFence(now.Add(-edgeStateStreamTimeout-time.Millisecond).UnixMilli(), now); ok {
		t.Fatal("buffered frame crossed freshness bound")
	}
	if _, ok := e.pushedStateFence(now.Add(101*time.Millisecond).UnixMilli(), now); ok {
		t.Fatal("future server frame crossed clock bound")
	}
	if _, ok := e.pushedStateFence(now.Add(-100*time.Millisecond).UnixMilli(), now); ok {
		t.Fatal("stream state issued before the native binding is reusable")
	}
	fresh, ok := e.pushedStateFence(now.Add(-20*time.Millisecond).UnixMilli(), now)
	if !ok || !fresh.permitsLocked(e, remoteView{Lease: 750}, now) {
		t.Fatal("fresh state for the current native binding was rejected")
	}
	e.lastStateSample = now.Add(-30 * time.Millisecond)
	if fresh.permitsLocked(e, remoteView{Lease: 750}, now) {
		t.Fatal("queued push replaced a later authenticated polling view")
	}
}
