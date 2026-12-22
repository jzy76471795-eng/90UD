package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestMaterialGate(t *testing.T) {
	var e edgeClient
	e.cfg.peerOnly = true
	e.peerRecovery = true
	f := pilotFence{routes: 3}
	var g materialGate
	if materialRecheckEnabled || g.due(&e, f, false, true) || g.due(&e, f, false, true) {
		t.Fatal("default")
	}
	materialRecheckEnabled = true
	defer func() { materialRecheckEnabled = false }()
	for _, n := range []int{0, 1, 2, 4, 5} {
		ff := pilotFence{routes: n}
		for j := 0; j < 3; j++ {
			if g.due(&e, ff, false, true) {
				t.Fatal("size")
			}
		}
	}
	e.peerRecovery = false
	if g.due(&e, f, false, true) || g.due(&e, f, false, true) {
		t.Fatal("no recovery")
	}
	e.peerRecovery = true
	e.cfg.peerOnly = false
	if g.due(&e, f, false, true) || g.due(&e, f, false, true) {
		t.Fatal("no direct")
	}
	e.cfg.peerOnly = true
	if g.due(&e, f, false, true) || g.due(&e, f, true, true) || g.due(&e, f, false, true) || g.due(&e, f, false, false) || g.due(&e, f, false, true) || !g.due(&e, f, false, true) {
		t.Fatal("two confirmations")
	}
	for i := 0; i < 100; i++ {
		if g.due(&e, f, false, true) {
			t.Fatal("spent")
		}
	}
}
func TestMaterialBound(t *testing.T) {
	count := 0
	cb := func(c context.Context, q pilotRequest) (pilotReply, error) {
		count++
		if !reflect.DeepEqual(q, pilotRequest{Action: "probe"}) {
			t.Fatal("not empty")
		}
		deadline, ok := c.Deadline()
		if !ok || time.Until(deadline) > 150*time.Millisecond {
			t.Fatal("unbounded")
		}
		return pilotReply{Revision: 13}, nil
	}
	closed, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := oneMaterialRead(closed, time.Now().Add(time.Second), cb); !errors.Is(e, context.Canceled) || count != 0 {
		t.Fatal("cancel")
	}
	if _, e := oneMaterialRead(context.Background(), time.Now().Add(-time.Second), cb); !errors.Is(e, context.DeadlineExceeded) || count != 0 {
		t.Fatal("late")
	}
	x, err := oneMaterialRead(context.Background(), time.Now().Add(140*time.Millisecond), cb)
	if err != nil || x.Revision != 13 || count != 1 {
		t.Fatal("single probe")
	}
}
