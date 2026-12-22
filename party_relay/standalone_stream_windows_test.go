//go:build windows

package main

import (
	"bytes"
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// Measure encrypted H2 socket bytes during the stable interval. Do not
// include the fixture's HTTP/1 control channel or WebSocket media traffic.
type testH2Meter struct{ received, sent atomic.Uint64 }
type testH2Listener struct {
	net.Listener
	meter *testH2Meter
}
type testH2Conn struct {
	net.Conn
	meter *testH2Meter
	h2    atomic.Bool
}

func (m *testH2Meter) wrap(l net.Listener, s *http.Server) net.Listener {
	prev := s.ConnState
	s.ConnState = func(c net.Conn, state http.ConnState) {
		if prev != nil {
			prev(c, state)
		}
		if tc, ok := c.(*tls.Conn); ok && state == http.StateActive && tc.ConnectionState().NegotiatedProtocol == "h2" {
			tc.NetConn().(*testH2Conn).h2.Store(true)
		}
	}
	return &testH2Listener{l, m}
}
func (l *testH2Listener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &testH2Conn{Conn: c, meter: l.meter}, nil
}
func (c *testH2Conn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.h2.Load() {
		c.meter.received.Add(uint64(n))
	}
	return n, err
}
func (c *testH2Conn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if c.h2.Load() {
		c.meter.sent.Add(uint64(n))
	}
	return n, err
}

func TestStandalonePartyStreamWindows(t *testing.T) {
	exe := os.Getenv("NINETYUS_STANDALONE_PUSH_EXE")
	if exe == "" {
		t.Skip("set the updated Windows edge executable")
	}
	for _, tc := range []struct {
		name                                    string
		enabled, offersDirect, mixed, saturated bool
	}{
		{"disabled", false, true, false, false},
		{"not_allowlisted", true, true, false, false},
		{"no_direct_service", true, false, false, false},
		{"mixed_previous", true, true, true, false},
		{"capacity", true, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := os.Getenv("NINETYUS_STANDALONE_PREVIOUS_EXE")
			if tc.mixed && previous == "" {
				t.Skip("set the previous Windows executable")
			}
			var meter testH2Meter
			f := newPilotProofServerAt(t, netip.MustParseAddr("127.0.0.1"), &meter)
			close(f.allowSecond)
			f.s.standaloneStream = tc.enabled
			f.s.partyStateStream = true
			if tc.offersDirect {
				f.s.directParty.pilotAccounts = map[uint32]bool{17: true}
			} else {
				f.s.directParty = nil
				f.s.independentControl = false
			}
			if tc.saturated {
				f.s.stateStreams = make(chan struct{})
			}
			var workers [4]*normalPilotWorker
			var members []Member
			for i := range workers {
				account := uint32(i + 1)
				grant := f.grant(account)
				f.bind(grant, account, account+100, account+10, 1)
				old := tc.mixed && i == 0
				bin := exe
				if old {
					bin = previous
				}
				workers[i] = spawnNormalPilotWorker(t, f, bin, grant, account+100, 11+account%4, tc.offersDirect)
				members = append(members, Member{ID: grant.Member, Scope: 81, Active: true})
				s := f.s.registry.lookup(grant.Member)
				waitUDP(t, 1, func() bool { return s.connected.Load() })
				if s.directSource.IsValid() || s.directIngress.IsValid() || s.directLAN ||
					s.directWSS || s.directWire || s.httpsLease.active(time.Now()) {
					t.Fatal("state access unexpectedly granted direct or independent control")
				}
				if s.standaloneStream.Load() != (tc.enabled && !old) ||
					s.partyStateStream.Load() != s.standaloneStream.Load() {
					t.Fatal("wrong state stream policy")
				}
			}
			var roster []Member
			var next time.Time
			pump := func() bool {
				if !time.Now().Before(next) {
					if code, _ := f.routes(roster, nil); code != 200 {
						t.Fatal("route publication failed")
					}
					next = time.Now().Add(700 * time.Millisecond)
				}
				ok := true
				for i, w := range workers {
					w.exchange(t)
					want := 0
					if i < len(roster) {
						want = len(roster) - 1
					}
					if len(w.ports) != want {
						ok = false
					}
					if want > 0 {
						for j, m := range roster {
							if i != j && w.ports[m.ID] == 0 {
								ok = false
							}
						}
					}
				}
				return ok
			}
			hold := func(d time.Duration) {
				for until := time.Now().Add(d); time.Now().Before(until); {
					pump()
					time.Sleep(30 * time.Millisecond)
				}
			}
			hold(350 * time.Millisecond)
			if f.stateSubscriptions.Load() != 0 {
				t.Fatal("unnecessary solo subscription")
			}
			defer func() {
				if t.Failed() {
					t.Logf("players=%d active=%d subscriptions=%d polls=%d", len(roster), len(f.s.stateStreams), f.stateSubscriptions.Load(), f.legacyStateReads.Load())
				}
			}()
			for stage, n := range []int{2, 3, 4, 2} {
				roster = members[:n]
				for i := range roster {
					roster[i].Epoch = uint64(7 + stage)
				}
				next = time.Time{}
				wanted := n
				if !tc.enabled || tc.saturated {
					wanted = 0
				}
				if tc.mixed {
					wanted--
				}
				waitUDP(t, 4, func() bool { return pump() && len(f.s.stateStreams) == wanted })
				if n != 4 {
					continue
				}
				hold(750 * time.Millisecond)
				before := f.legacyStateReads.Load()
				bodyBefore := f.s.controlTraffic.snapshot()
				in, out := meter.received.Load(), meter.sent.Load()
				started := time.Now()
				hold(8 * time.Second)
				elapsed := time.Since(started).Seconds()
				rx := float64(meter.received.Load()-in) * .008 / elapsed
				tx := float64(meter.sent.Load()-out) * .008 / elapsed
				polls := f.legacyStateReads.Load() - before
				t.Logf("4 workers %.2fs H2 TLS rx=%.2f tx=%.2f total=%.2f Kbps streams=%d polls=%d", elapsed, rx, tx, rx+tx, len(f.s.stateStreams), polls)
				bodyAfter := f.s.controlTraffic.snapshot()
				for _, k := range []string{"report", "state", "state_stream"} {
					b, a := bodyBefore[k], bodyAfter[k]
					t.Logf("%s requests=%d rx_body=%d tx_body=%d", k, a.Requests-b.Requests, a.RequestBytes-b.RequestBytes, a.ResponseBytes-b.ResponseBytes)
				}
				if rx <= 0 || tx <= 0 || (wanted == 4 && polls > 1) || (wanted < 4 && polls == 0) {
					t.Fatal("control traffic or fallback incorrect")
				}
				if tc.saturated && f.stateSubscriptions.Load() != 4 {
					t.Fatal("expected one capacity failure per worker during backoff")
				}
				if !tc.enabled && f.stateSubscriptions.Load() != 0 {
					t.Fatal("server disabled yet client subscribed")
				}
				if f.directH2.Load() != 0 || f.directOther.Load() != 0 {
					t.Fatal("unexpected direct signaling")
				}
				if tc.offersDirect && wanted == 4 {
					close(f.stopStateStreams)
					before = f.legacyStateReads.Load()
					waitUDP(t, 1, func() bool { return pump() && f.legacyStateReads.Load() >= before+4 })
					return
				}
			}
			hold(300 * time.Millisecond)
			transferPilotBytes(t, workers[0], workers[1], bytes.Repeat([]byte{0x1a}, 8))
			transferPilotBytes(t, workers[1], workers[0], bytes.Repeat([]byte{0x1b}, 8192))
			roster = nil
			next = time.Time{}
			waitUDP(t, 2, func() bool { return pump() && len(f.s.stateStreams) == 0 })
			attempts := f.stateSubscriptions.Load()
			hold(400 * time.Millisecond)
			if attempts != f.stateSubscriptions.Load() {
				t.Fatal("solo re-subscribed")
			}
		})
	}
}
