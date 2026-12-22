package main

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestRetiredGate(t *testing.T) {
	if skipRetiredFallback {
		t.Fatal("default")
	}
	defer func() { skipRetiredFallback = false }()
	var e edgeClient
	e.cfg.peerOnly = true
	e.peerRecovery = true
	e.directWSSLab = true
	for _, wss := range []bool{false, true} {
		active := pilotReply{Peer: 1, Scope: 3, Epoch: 4, Revision: 9, Mode: "direct"}
		next := pilotReply{Peer: 1, Scope: 3, Epoch: 4, Revision: 10, Mode: "probing_wss"}
		var err error
		if wss {
			active.Mode = "direct_wss"
			next.Mode = "unavailable"
			err = errPeerTerminal
		}
		skipRetiredFallback = false
		if e.retiredAfterRenew(active, next, err) || !active.canRequestFallback() {
			t.Fatal("changed disabled behavior")
		}
		skipRetiredFallback = true
		if !e.retiredAfterRenew(active, next, err) {
			t.Fatal("new generation")
		}
		old := active
		old.retiredFallback = true
		if old.canRequestFallback() || !active.canRequestFallback() {
			t.Fatal("crossed attempt")
		}
		for _, mod := range []func(*pilotReply){
			func(a *pilotReply) { a.Peer++ }, func(a *pilotReply) { a.Epoch++ }, func(a *pilotReply) { a.Scope++ },
			func(a *pilotReply) { a.Revision = 0 }, func(a *pilotReply) { a.Revision = 8 }, func(a *pilotReply) { a.Revision = 9 },
			func(a *pilotReply) { a.Mode = "unknown" }, func(a *pilotReply) { a.Mode = active.Mode },
			func(a *pilotReply) { a.Mode = "incompatible" }, func(a *pilotReply) { a.Mode = "relay" },
		} {
			x := next
			mod(&x)
			if e.retiredAfterRenew(active, x, err) {
				t.Fatal("accepted mismatch")
			}
		}
		for _, bad := range []error{errors.New("conflict"), errors.New("timeout"), errPilotPrior, errPilotLeasePending} {
			if e.retiredAfterRenew(active, next, bad) {
				t.Fatal("inferred revision from failure")
			}
		}
		e.cfg.peerOnly = false
		if e.retiredAfterRenew(active, next, err) {
			t.Fatal("non peer-only")
		}
		e.cfg.peerOnly = true
		e.peerRecovery = false
		if e.retiredAfterRenew(active, next, err) {
			t.Fatal("no recovery")
		}
		e.peerRecovery = true
		if wss && e.retiredAfterRenew(active, next, nil) {
			t.Fatal("terminal code missing")
		}
		if !wss && e.retiredAfterRenew(active, next, errPeerTerminal) {
			t.Fatal("unexpected terminal")
		}
		for i := uint64(1); i < 2048; i++ {
			x := active
			x.Revision = i
			y := next
			y.Revision = i
			if e.retiredAfterRenew(x, y, err) || !x.canRequestFallback() {
				t.Fatal("same revision")
			}
		}
		v, _ := json.Marshal(active)
		u, _ := json.Marshal(old)
		if string(v) != string(u) {
			t.Fatal("wire format changed")
		}
		var received pilotReply
		if json.Unmarshal([]byte("{\"retiredFallback\":true,\"revision\":5}"), &received) != nil || !received.canRequestFallback() {
			t.Fatal("remote skip flag")
		}
	}
}
