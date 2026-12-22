package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestConsentPacerGuards(t *testing.T) {
	var p udpConsentPacer
	p.observe("probe", true, 0)
	p.observe("consent", true, 10*time.Millisecond)
	if p != 1 {
		t.Fatal("poll counted as consent")
	}
	p.observe("consent", true, 0)
	if p != 2 {
		t.Fatal("steady exchange not detected")
	}
	p.observe("probe", true, 150*time.Millisecond)
	if p != 0 {
		t.Fatal("slow signal did not reset pacing")
	}
	p = 2
	p.observe("consent", false, 0)
	if p != 0 {
		t.Fatal("missing challenge or town batch not protected")
	}
	now := time.Now()
	c := newPartyUDPConsent(partyUDPChallenge{})
	c.confirmed, c.peerReceipt, c.peerSeen = true, [16]byte{8}, now
	next := now.Add(200 * time.Millisecond)
	until := now.Add(2 * time.Second)
	if c.pollHold(now, next, until) != 250*time.Millisecond {
		t.Fatal("steady tick")
	}
	if c.pollHold(now, now, until) != 0 || c.pollHold(now, next, now.Add(1300*time.Millisecond)) != 0 ||
		c.pollHold(now, now.Add(time.Second), until) != 0 {
		t.Fatal("timing guard")
	}
	c.confirmed = false
	if c.pollHold(now, next, until) != 0 {
		t.Fatal("unconfirmed")
	}
	c.confirmed = true
	c.peerSeen = now.Add(-500 * time.Millisecond)
	if c.pollHold(now, next, until) != 0 {
		t.Fatal("old challenge")
	}
	c.peerSeen = now
	c.used(c.peerReceipt)
	if c.pollHold(now, next, until) != 0 {
		t.Fatal("already consumed")
	}
}

// In-memory signed-request transport, with the server's 1.5s receipt
// lifetime and 3s earlier-of-two consent lease. No socket or wall clock.
type consentModel struct {
	mu                              sync.Mutex
	at, accepted                    [2]time.Time
	token                           [2][16]byte
	seq                             byte
	calls, probes, rejected, proofs int
	batch                           bool
}

type consentModelTransport struct {
	server *consentModel
	side   int
	delay  time.Duration
}

func (rt consentModelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	var q pilotRequest
	if err := json.NewDecoder(req.Body).Decode(&q); err != nil {
		return nil, err
	}
	s, i, j := rt.server, rt.side, 1-rt.side
	select {
	case <-time.After(rt.delay):
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.calls++
	status := 200
	expires := minTime(s.accepted[0], s.accepted[1]).Add(3 * time.Second)
	if !now.Before(expires) {
		status = 409
	} else if q.Action == "consent" {
		if q.Revision != 5 || !s.at[j].After(s.accepted[i]) || now.Sub(s.at[j]) >= 1500*time.Millisecond || hex.EncodeToString(s.token[j][:]) != q.Receipt {
			status = 409
		} else {
			s.accepted[i], s.at[j] = s.at[j], time.Time{}
			expires = minTime(s.accepted[0], s.accepted[1]).Add(3 * time.Second)
			s.proofs++
		}
	} else if q.Action == "probe" {
		s.probes++
	} else {
		status = 400
	}
	if status != 200 {
		s.rejected++
	}
	if now.After(s.accepted[j]) && (s.at[i].IsZero() || now.Sub(s.at[i]) >= 1500*time.Millisecond) {
		s.seq++
		s.at[i], s.token[i] = now, [16]byte{s.seq, byte(i + 1)}
	}
	r := pilotReply{Mode: "direct", Revision: 5, Scope: q.Scope, Epoch: q.Epoch, Peer: q.Peer, Key: "test", Attempt: "pair",
		ValidForMS: expires.Sub(now).Milliseconds(), PeerMedia: peerMediaProfile, PeerBatch: s.batch}
	if !s.at[i].IsZero() {
		r.Receipt = hex.EncodeToString(s.token[i][:])
	}
	body, _ := json.Marshal(r)
	h := make(http.Header)
	h.Set(pilotSignalHeader, pilotSignalProfile)
	h.Set("Cache-Control", "no-store")
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

func TestConsentPacerPair(t *testing.T) {
	old := consentPacingEnabled
	consentPacingEnabled = true
	defer func() { consentPacingEnabled = old }()
	for _, test := range []struct {
		name           string
		stagger, delay time.Duration
		batch, loss    bool
	}{
		{"close", 20 * time.Millisecond, 0, false, false},
		{"stagger", 220 * time.Millisecond, 0, false, false},
		{"batch", 20 * time.Millisecond, 0, true, false},
		{"loss", 20 * time.Millisecond, 0, false, true},
		{"delayed", 125 * time.Millisecond, 45 * time.Millisecond, false, false},
		{"slow", 125 * time.Millisecond, 155 * time.Millisecond, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				start := time.Now()
				s := &consentModel{batch: test.batch, accepted: [2]time.Time{start, start}}
				var c [2]*partyUDPConsent
				done := make(chan error, 2)
				for i := range 2 {
					c[i] = newPartyUDPConsent(partyUDPChallenge{attempt: [16]byte{1}, key: [32]byte{2}, local: uint32(1 + i), peer: uint32(2 - i), revision: 5})
				}
				for i := range 2 {
					go func() {
						for {
							select {
							case b := <-c[i].out:
								select {
								case <-time.After(test.delay / 3):
								case <-ctx.Done():
									return
								}
								if !test.loss || time.Since(start) < 12*time.Second {
									c[1-i].consume(b[:])
								}
							case <-ctx.Done():
								return
							}
						}
					}()
					go func() {
						time.Sleep(time.Millisecond + time.Duration(i)*test.stagger)
						n := &edgeRoute{Context: 1, NativePort: 2, Actor: 3}
						n.Route.Member, n.Route.Scope, n.Route.Epoch = uint32(2-i), 1, 2
						e := &edgeClient{directPilot: true, peerRecovery: true, peerMedia: true, published: 1, deadline: start.Add(time.Minute)}
						e.cfg.peerOnly, e.cfg.Relay, e.cfg.Grant.Member = true, "https://in-memory.invalid", uint32(1+i)
						e.nodes = map[uint32]*edgeRoute{n.Route.Member: n, 3: {}}
						e.remote.Version, e.remote.Active, e.remote.Transport.Scope, e.remote.Transport.Epoch = 1, true, 1, 2
						e.native.Installed, e.native.Context, e.native.Socket, e.native.Port, e.native.Actor = 1, 1, 1, 2, 3
						e.http = &http.Client{Transport: consentModelTransport{s, i, test.delay}}
						f := pilotFence{node: n, context: 1, socket: 1, view: 1, routes: 2}
						r := partyWireRoute{node: n, mode: partyWireDirectUDP, revision: 5, pilot: &f, peerMedia: true, until: start.Add(3 * time.Second), out: make(chan Packet)}
						n.partyWire = r
						a := pilotReply{Revision: 5, Attempt: "pair", Key: "test", PeerMedia: peerMediaProfile}
						done <- e.refreshPilotUDP(ctx, f, r, a, c[i])
					}()
				}
				time.Sleep(12 * time.Second)
				synctest.Wait()
				if len(done) != 0 || s.rejected != 0 || s.proofs < 20 {
					t.Fatalf("unstable: stopped=%d rejected=%d proofs=%d", len(done), s.rejected, s.proofs)
				}
				t.Logf("12s signals=%d probes=%d accepted=%d", s.calls, s.probes, s.proofs)
				if !test.batch && test.delay < 150*time.Millisecond && s.calls >= 60 {
					t.Fatal("no reduction")
				}
				if (test.batch || test.delay >= 150*time.Millisecond) && s.calls != 60 {
					t.Fatal("batch lease cadence changed")
				}
				if test.loss {
					time.Sleep(4 * time.Second)
					synctest.Wait()
					if len(done) != 2 {
						t.Fatal("lost proof extended route")
					}
				}
				cancel()
				synctest.Wait()
				if len(done) != 2 {
					t.Fatal("cancellation delayed")
				}
			})
		})
	}
}
