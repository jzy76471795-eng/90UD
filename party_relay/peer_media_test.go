package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestPeerMediaNegotiation(t *testing.T) {
	for _, other := range []string{"bundle", "v1", "duplicate-media", "bad-media"} {
		t.Run(other, func(t *testing.T) {
			f := newPeerMonitorFixture(t, true, true, "bundle", other)
			a, b := f.actors[0], f.actors[1]
			both := other == "bundle"
			town := false
			setTown := func(ids ...uint32) {
				roster := []Member{{ID: a.grant.Member, Scope: 81, Epoch: 7, Active: true}, {ID: b.grant.Member, Scope: 81, Epoch: 7, Active: true}}
				if code, _ := f.routesWithTown(roster, nil, true, ids); code != http.StatusOK {
					t.Fatal("town update")
				}
				f.s.registry.mu.RLock()
				f.view = f.s.registry.view
				f.s.registry.mu.RUnlock()
				town = len(ids) == 2
			}
			call := func(src, dst directFixtureActor, q directSignalRequest, code int) directSignalReply {
				t.Helper()
				time.Sleep(80 * time.Millisecond)
				f.refresh(t, src)
				f.refresh(t, dst)
				r := f.signal(t, src, dst, q, code)
				want := both && (r.Mode == "direct" || r.Mode == "direct_wss")
				if (r.PeerMedia == peerMediaProfile) != want || r.PeerBatch != (want && town) {
					t.Fatalf("bad media or batch flags for %s in phase %s town=%v", q.Action, r.Mode, town)
				}
				wire, err := json.Marshal(r)
				if err != nil || bytes.Contains(wire, []byte(`"peer_media"`)) != want || bytes.Contains(wire, []byte(`"peer_batch"`)) != (want && town) {
					t.Fatal("legacy JSON changed")
				}
				return r
			}
			udp := exerciseSignedPeerICE(t, f.actors, func(i int, q directSignalRequest) directSignalReply {
				return call(f.actors[i], f.actors[1-i], q, http.StatusOK)
			})
			if udp.Mode != "direct" {
				t.Fatal("UDP commit")
			}
			poll := directSignalRequest{Action: "probe"}
			setTown(a.grant.Member)
			call(a, b, poll, 200)
			setTown(a.grant.Member, b.grant.Member)
			call(a, b, poll, 200)
			call(b, a, poll, 200)
			trial := call(a, b, directSignalRequest{Action: "fallback", Revision: udp.Revision}, 200)
			tls := exerciseSignedPeerWSS(t, a, b, call, trial, nil)
			if tls.Mode != "direct_wss" {
				t.Fatal("WSS commit")
			}
			call(b, a, poll, 200)
			setTown(b.grant.Member)
			call(a, b, poll, 200)
			end := call(a, b, directSignalRequest{Action: "fallback", Revision: tls.Revision}, 200)
			if end.Mode != "unavailable" {
				t.Fatal("unexpected fallback")
			}
		})
	}
}
