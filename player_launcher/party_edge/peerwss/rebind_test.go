package partywss

import (
	"context"
	"testing"
	"time"
)

func TestORebindStream(t *testing.T) {
	for _, bad := range []bool{false, true} {
		a, b := testConfigs(t)
		l := testListen(t, b)
		x, y := testPair(t, a, l)
		if !l.Detach(y) {
			t.Fatal("detach")
		}
		l.Close()
		if x.Send([]byte{9}) != nil || x.SendControl("ab112233445566778899aabbccddeeff") != nil {
			t.Fatal("stale")
		}
		a.Route.Epoch++
		b.Route.Epoch++
		a.PairSecret[0]++
		b.PairSecret[0]++
		if bad {
			a.PairSecret[1]++
		}
		ctx, stop := context.WithTimeout(context.Background(), 300*time.Millisecond)
		done := make(chan error, 1)
		go func() { done <- y.Rebind(ctx, b) }()
		one, two := x.Rebind(ctx, a), <-done
		if bad {
			stop()
			if one == nil || two == nil {
				t.Fatal("disagreement accepted")
			}
			continue
		}
		if one != nil || two != nil {
			t.Fatal(one, two)
		}
		if x.Send([]byte{5}) != nil || x.SendControl("cd112233445566778899aabbccddeeff") != nil {
			t.Fatal("fresh")
		}
		got, err := y.Receive(ctx)
		control, err2 := y.ReceiveControl(ctx)
		stop()
		if err != nil || err2 != nil || len(got) != 1 || got[0] != 5 || control != "cd112233445566778899aabbccddeeff" {
			t.Fatal("old epoch leaked")
		}
	}
}
