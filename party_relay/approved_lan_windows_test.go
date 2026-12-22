//go:build windows

package main

import (
	"net"
	"net/netip"
	"os"
	"testing"
	"time"
)

func TestApprovedLANWindows(t *testing.T) {
	if os.Getenv("NINETYUS_ROUTE_LAN_K") != "1" || os.Getenv("NINETYUS_PEER_ONLY_EXE") == "" || os.Getenv("NINETYUS_TEST_IPV6_ALT") == "" {
		t.Skip("requires K x86 loopback fixtures")
	}
	rows, _ := net.InterfaceAddrs()
	own := map[netip.Addr]bool{}
	for _, row := range rows {
		if ip, ok := row.(*net.IPNet); ok {
			if addr, ok := netip.AddrFromSlice(ip.IP); ok && global6(addr) {
				own[addr] = true
			}
		}
	}
	for _, tc := range []struct {
		name             string
		exact            uint32
		busyUDP, busyTCP bool
	}{
		{"auto-first", 2, false, false},
		{"exact-first", 1, false, false},
		{"mixed-wss", 2, true, false},
		{"parallel-lan", 0, false, false},
		{"parallel-ipv6", 0, true, false},
		{"dual-lan-first", 0, false, false},
		{"dual-wss-first", 0, true, false},
		{"dual-failed-lan", 0, true, true},
		{"exact-no-v6", 1, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.exact == 0 && len(own) < 2 {
				t.Skip("requires two local IPv6 addresses")
			}
			f := newExactLANProofServer(t)
			close(f.allowSecond)
			c := f.s.directParty
			c.pilotAccounts = nil
			c.allowLANWSS = true
			f.s.enablePeerOnly(true, true, true, true)
			f.s.peerRecovery = true
			m := &meshFixture{pilotProofServer: f, down: map[meshLink]bool{}}
			var release string
			if tc.name == "dual-failed-lan" {
				release = os.Getenv("NINETYUS_ROUTE_K_RELEASE")
			}
			var unblock []func() error
			defer func() {
				if t.Failed() {
					t.Log("anonymous counters", m.s.peerMetrics.snapshot())
				}
			}()
			for id := uint32(1); id <= 2; id++ {
				addr := c.lanEndpoints[id]
				if tc.busyUDP {
					sock, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(addr))
					if err != nil {
						t.Fatal("test UDP bind")
					}
					defer sock.Close()
					if release == "udp" {
						unblock = append(unblock, sock.Close)
					}
				}
				if tc.busyTCP {
					sock, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(addr))
					if err != nil {
						t.Fatal("test TCP bind")
					}
					defer sock.Close()
					if release == "tcp" {
						unblock = append(unblock, sock.Close)
					}
				}
				g := f.grant(id)
				f.bind(g, id, id+100, id+10, 1)
				m.workers = append(m.workers, spawnProfileWorker(t, f, g, id, false, tc.exact == id))
				m.members = append(m.members, Member{ID: g.Member, Scope: 81, Epoch: 7, Active: true})
			}
			reg := f.s.registry
			parallel := tc.name == "parallel-lan" || tc.name == "parallel-ipv6"
			lost6 := parallel && os.Getenv("NINETYUS_LAN6_TIMEOUT") == "1"
			reg.mu.Lock()
			a, b := reg.byID[m.members[0].ID], reg.byID[m.members[1].ID]
			_, mixed := c.mixedLANPair(a, b)
			_, auto := c.autoLANPair(a, b)
			dual := a.lan6Retry && b.lan6Retry && own[a.peer6] && own[b.peer6] && a.peer6 != b.peer6
			rankReady := a.rankLAN && b.rankLAN
			// Before publishing any team, model the negotiated serial-only case too.
			if !parallel {
				a.rankLAN = false
				b.rankLAN = false
			}
			reg.mu.Unlock()
			if parallel && !rankReady {
				t.Fatal("LAN ranking capability missing")
			}
			if mixed != (tc.exact != 0) || auto != (tc.exact == 0) || dual != (tc.exact == 0) {
				t.Fatal("wrong LAN eligibility")
			}
			if tc.busyTCP && tc.exact != 0 {
				m.spin(t, 5*time.Second)
				ev := f.s.peerMetrics.snapshot()
				if ev["retry_started"] == 0 || ev["approved_lan_dual_retry_started"] != 0 || ev["ipv6_both_verified"] != 0 || ev["udp_active_committed"] != 0 || ev["wss_active_committed"] != 0 {
					t.Fatal("restricted LAN escaped")
				}
				m.noRelay(t)
				return
			}
			if release != "" {
				waitUDP(t, 7, func() bool {
					m.tick(t)
					return f.s.peerMetrics.snapshot()["approved_lan_dual_retry_started"] == 1
				})
				if len(unblock) != 2 {
					t.Fatal("bad release fixture")
				}
				for _, closeSocket := range unblock {
					if closeSocket() != nil {
						t.Fatal("release pinned endpoint")
					}
				}
			}
			if (!parallel || lost6) && tc.busyUDP && !tc.busyTCP || release == "tcp" {
				m.waitPairs(t, 0, 1, 0, 0)
			} else {
				m.waitPairs(t, 1, 0, 0, 0)
			}
			p := meshLink{0, 1}
			initial := m.stable(t)[p]
			sent := m.burst(t, 1)
			m.spin(t, 3200*time.Millisecond)
			sent += m.burst(t, 2)
			if m.stable(t)[p].Revision != initial.Revision || sent != 8 || m.status[429].Load() != 0 {
				t.Fatal("unstable LAN selection")
			}
			ev := f.s.peerMetrics.snapshot()
			if parallel {
				if ev["parallel_approved_lan_started"] != 1 || ev["approved_lan_dual_retry_started"] != 0 || (ev["ipv6_both_verified"] == 1) != (tc.busyUDP && !lost6) || (ev["rank_ipv4_preferred"] == 1) != (!tc.busyUDP && !lost6) {
					t.Fatal("bad LAN parallel selection")
				}
			} else if (ev["approved_lan_dual_retry_started"] == 1) != tc.busyTCP || (ev["approved_lan_dual_retry_verified"] == 1) != (tc.busyTCP && release == "") || (ev["ipv6_both_verified"] == 1) != (tc.busyTCP && release == "") || (ev["approved_lan_dual_retry_declined"] == 1) != (release != "") || ev["parallel_mapping_offered"] != 0 || ev["parallel_loopback_offered"] != 0 {
				t.Fatal("wrong IPv6 path")
			}
			m.noRelay(t)
			expect := "lan_udp"
			if parallel && tc.busyUDP && !lost6 {
				expect = "wan6_udp"
			} else if release == "tcp" || tc.busyUDP && !tc.busyTCP {
				expect = "lan_wss"
			} else if tc.busyTCP && release == "" {
				expect = "wan6_udp"
			}
			page := f.s.trafficPage(0)
			rows := page["teams"].([]teamSample)
			if len(rows) != 1 || rows[0].PeerRoutes[expect] != 1 || len(rows[0].GamePhases) != 1 {
				t.Fatal("route attribution mismatch")
			}
			signals := page["direct_actions_subset_v1"].(map[string]controlBodySnapshot)
			if signals["probe"].Requests == 0 || signals["consent"].ResponseBytes == 0 {
				t.Fatal("missing signal breakdown")
			}
			t.Logf("%d exact deliveries, no relay, path=%s timeout=%v", sent, expect, lost6)
		})
	}
}
