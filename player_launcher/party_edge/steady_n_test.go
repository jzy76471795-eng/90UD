package main

import (
	"io"
	"net/http"
	"testing"
	"time"
)

func TestNRosterPhasing(t *testing.T) {
	for n := 2; n <= 4; n++ {
		seen := map[time.Duration]bool{}
		for i := 0; i < n; i++ {
			v := remoteView{Member: uint32(8*i + 5), Version: 1}
			for j := n - 1; j >= 0; j-- {
				if j != i {
					v.Peers = append(v.Peers, localRoute{Member: uint32(8*j + 5)})
				}
			}
			c := playerProbeClock{lead: proofLead(v)}
			last := time.Unix(123, 0)
			if _, force := c.plan(v, time.Time{}, last, warmEcho{}, true); !force {
				t.Fatal("initial verification deferred")
			}
			for k := 0; k < 4; k++ {
				echo := warmEcho{last, last.Add(time.Millisecond * 15)}
				due := 4750 * time.Millisecond
				if k == 0 {
					due -= c.lead
					seen[due] = true
				}
				for elapsed := edgePollTick; elapsed <= due; elapsed += edgePollTick {
					_, force := c.plan(v, last, last.Add(elapsed), echo, true)
					if force != (elapsed == due) {
						t.Fatalf("n=%d rank=%d cycle=%d elapsed=%v due=%v", n, i, k, elapsed, due)
					}
				}
				last = last.Add(due)
			}
			v.Version++
			if _, force := c.plan(v, last, last.Add(edgePollTick), warmEcho{}, true); !force {
				t.Fatal("old grant reused")
			}
		}
		if len(seen) != n {
			t.Fatal("proof slots collide")
		}
	}
}

func TestNStreamRotation(t *testing.T) {
	r := &http.Response{Trailer: http.Header{}}
	ok := func() bool { return plannedRotation(r, 120*time.Second, 1, nil) }
	if ok() {
		t.Fatal("ordinary eof")
	}
	r.Trailer.Add(rotationHeader, "v1")
	if !ok() || plannedRotation(r, time.Second, 1, nil) || plannedRotation(r, 120*time.Second, 0, nil) || plannedRotation(r, 120*time.Second, 1, io.ErrUnexpectedEOF) {
		t.Fatal("bad rotation")
	}
	r.Trailer.Add(rotationHeader, "v1")
	if ok() {
		t.Fatal("duplicate trailer")
	}
}
