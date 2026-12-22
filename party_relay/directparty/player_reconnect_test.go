package directparty

import (
	"testing"
	"time"
)

func TestPeerStageIsFenced(t *testing.T) {
	now := time.Now()
	c, _ := New(6*time.Second, 3*time.Second)
	if err := c.Begin(Team{1, 1}, []Member{{1, true, true}, {2, true, true}}, now); err != nil {
		t.Fatal(err)
	}
	pair := Pair{1, 2}
	start, _ := c.Current(pair, now)
	w, _ := c.Fallback(start, 1, now)
	finish := func(k *Coordinator, v View) View {
		for _, id := range []uint32{1, 2} {
			v, _ = k.Verified(v, id, now)
		}
		for _, id := range []uint32{1, 2} {
			v, _ = k.Installed(v, id, now)
		}
		return v
	}
	w = finish(c, w)
	if w.Mode != DirectWSS {
		t.Fatal("WSS fixture")
	}
	a, _ := c.StageUDP(w, now)
	if _, ok := c.FinishUDP(w, a, now); ok {
		t.Fatal("unproven trial accepted")
	}
	v, _ := a.Current(pair, now)
	finish(a, v)
	b, _ := c.StageUDP(w, now)
	if _, ok := c.FinishUDP(w, a, now); ok {
		t.Fatal("retired trial accepted")
	}
	if live, _ := c.Current(pair, now); live != w {
		t.Fatal("staging disturbed WSS")
	}
	v, _ = b.Current(pair, now)
	v = finish(b, v)
	if live, ok := c.FinishUDP(w, b, now); !ok || live != v {
		t.Fatal("missing commit")
	}
	if _, ok := c.FinishUDP(w, b, now); ok {
		t.Fatal("double commit")
	}
	v, _ = c.Fallback(v, 1, now)
	v, _ = c.Fallback(v, 2, now)
	if fresh, ok := c.RestartPeer(v, now); !ok || fresh.Revision <= v.Revision || fresh.Mode != Probing {
		t.Fatal("restart failed")
	}
	if _, ok := c.RestartPeer(v, now); ok {
		t.Fatal("stale restart")
	}
}
