//go:build nativeeventprocess && !localackdiag

package main

import (
	"crypto/rand"
	"testing"
	"time"
)

func armQProcessDiagnostic(t *testing.T, e *edgeClient, n *edgeRoute) func() edgeACKSummary {
	e.mu.RLock()
	audit := &edgeACKDiagnostic{node: n, path: e.remote.Transport, view: e.remote.Version, nativeSocket: e.native.Socket, start: time.Now(), until: time.Now().Add(3 * time.Second), slots: [2]ackDiagnosticSlots{{2, 5}, {4, 6}}}
	e.mu.RUnlock()
	if _, err := rand.Read(audit.key[:]); err != nil {
		t.Fatal(err)
	}
	if !e.ackDiagnostic.CompareAndSwap(nil, audit) {
		t.Fatal("diagnostic busy")
	}
	return func() edgeACKSummary { e.ackDiagnostic.CompareAndSwap(audit, nil); return audit.finish() }
}
