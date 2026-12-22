package main

import (
	"bytes"
	"github.com/gorilla/websocket"
	"net/http"
	"testing"
	"time"
)

func TestReadyWSSLoopback(t *testing.T) {
	for _, mixed := range []bool{true, false} {
		t.Run(map[bool]string{true: "mixed", false: "both"}[mixed], func(t *testing.T) {
			h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{1: true, 2: true, 3: true})
			profiles := []string{readyWSSProfile}
			if mixed {
				profiles = append(profiles, "mixed")
			}
			actors, endpoints, version := newManagedRelayFixture(t, h, false, profiles...)
			signal := func(i, j int, action string, rev uint64) directSignalReply {
				req := directSignalRequest{Peer: actors[j].grant.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch,
					View: version, Context: actors[i].ctx, Action: action, Revision: rev}
				r := directSignedRequest(t, h.http.URL, directSignalPath, actors[i].grant, req)
				return directExpectResponse(t, h2, r, 2, http.StatusOK)
			}
			a, b := endpoints[0], endpoints[1]
			probe := signal(0, 1, "probe", 0)
			signal(1, 0, "probe", 0)
			r := signal(0, 1, "fallback", probe.Revision)
			if r.Mode != "relay" {
				t.Fatal("route")
			}
			header := Header{Kind: 1, Source: a.g.Member, Target: b.g.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, PairRevision: r.Revision}
			encode := func(data []byte) []byte {
				x, err := a.up.encodeManagedTransport(header.Source, header.Target, header.Scope, header.Epoch, header.PairRevision, data)
				if err != nil {
					t.Fatal(err)
				}
				return x[0]
			}
			one, two := bytes.Repeat([]byte{1}, 8), bytes.Repeat([]byte{2}, 31)
			inbound := readyJoin(encode(one), encode(two), a.g.MTU)
			if len(inbound) != 166 || a.c.WriteMessage(websocket.BinaryMessage, inbound) != nil {
				t.Fatal("input")
			}
			read := func(expectPair bool) {
				count, writes := 0, 0
				for count < 2 {
					b.c.SetReadDeadline(time.Now().Add(time.Second))
					kind, raw, err := b.c.ReadMessage()
					if err != nil || kind != websocket.BinaryMessage {
						t.Fatal("read")
					}
					writes++
					if err := readyRead(raw, !mixed, b.g.MTU, func(frame []byte, n int) error {
						_, data, err := b.down.decodeTransportProfile(frame, time.Now(), false, true, func(x Header) bool {
							return x.PairRevision == r.Revision && x.Source == header.Source && x.Target == header.Target
						})
						if err != nil || count > 1 || !bytes.Equal(data, [][]byte{one, two}[count]) {
							t.Fatal("wrong data")
						}
						count++
						return nil
					}); err != nil {
						t.Fatal("invalid envelope")
					}
				}
				if expectPair && writes != 1 || mixed && writes != 2 {
					t.Fatal("wrong writes", writes)
				}
			}
			read(false)
			// Stage exactly two records before waking the writer, to remove scheduling variance.
			q := h.s.registry.lookup(b.g.Member).q
			q.mu.Lock()
			for _, d := range [][]byte{one, two} {
				if q.budget != nil && !q.budget.reserve(int64(len(d))) {
					q.mu.Unlock()
					t.Fatal("budget")
				}
				q.items = append(q.items, Packet{H: header, Data: d, At: time.Now()})
				q.bytes += len(d)
			}
			q.mu.Unlock()
			select {
			case q.wake <- struct{}{}:
			default:
			}
			read(!mixed)
			await(t, func() bool {
				snap := h.s.registry.authority.traffic.total.wssGame.snapshot()
				return snap.In == 166 && (snap.Out == 332 || snap.Out == 413 || snap.Out == 494)
			})
			snap := h.s.registry.authority.traffic.total.wssGame.snapshot()
			if mixed && snap.Out != 494 || !mixed && snap.Out > 413 {
				t.Fatal("wire accounting", snap)
			}
			t.Logf("loopback TLS WSS mixed=%t ingress=%d egress=%d (two pairs)", mixed, snap.In, snap.Out)
		})
	}
}
