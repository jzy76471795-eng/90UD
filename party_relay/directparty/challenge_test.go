package directparty

import (
	"testing"
	"time"
)

func TestChallengeFence(t *testing.T) {
	for _, wss := range []bool{false, true} {
		now := time.Now()
		c, _ := New(6*time.Second, 3*time.Second)
		if err := c.Begin(Team{1, 1}, []Member{{1, true, true}, {2, true, true}, {3, true, true}, {4, true, true}}, now); err != nil {
			t.Fatal(err)
		}
		v, _ := c.Current(Pair{1, 2}, now)
		if wss {
			v, _ = c.Fallback(v, 1, now)
		}
		for _, m := range []uint32{1, 2} {
			v, _ = c.Verified(v, m, now)
		}
		for _, m := range []uint32{1, 2} {
			v, _ = c.Installed(v, m, now)
		}
		sibling, _ := c.Inspect(Pair{1, 3})
		if c.CanChallenge(v, 1, now) || c.CanChallenge(v, 2, now.Add(-time.Millisecond)) || c.CanChallenge(v, 3, now.Add(time.Second)) || c.CanChallenge(v, 1, v.Expires) {
			t.Fatal("stale challenge")
		}
		if _, ok := c.Consent(v, 1, now, now.Add(time.Second)); ok {
			t.Fatal("same clock tick accepted")
		}
		first := now.Add(time.Millisecond)
		if !c.CanChallenge(v, 1, first) {
			t.Fatal("missing later challenge")
		}
		u, ok := c.Consent(v, 1, first, first)
		if !ok || u != v || c.CanChallenge(u, 1, first) || !c.CanChallenge(u, 2, first) {
			t.Fatal("wrong direction or unilateral extension")
		}
		u, ok = c.Consent(u, 2, first, first)
		if !ok || u.Expires != first.Add(3*time.Second) {
			t.Fatal("wrong bilateral lease")
		}
		if _, ok := c.Consent(u, 2, first, first.Add(time.Second)); ok {
			t.Fatal("replayed challenge")
		}
		if _, ok := c.Fallback(u, 1, first); !ok || c.CanChallenge(u, 1, first.Add(time.Second)) {
			t.Fatal("retired route")
		}
		if other, _ := c.Inspect(Pair{1, 3}); other != sibling {
			t.Fatal("sibling changed")
		}
	}
}
