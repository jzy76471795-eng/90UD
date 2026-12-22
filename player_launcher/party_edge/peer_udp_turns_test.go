package main

import (
	"fmt"
	"testing"
	"time"
)

func TestPeerScheduleAndBudget(t *testing.T) {
	for players := 2; players <= 4; players++ {
		t.Run(fmt.Sprintf("players%d", players), func(t *testing.T) {
			e := &edgeClient{nodes: make(map[uint32]*edgeRoute)}
			e.cfg.Grant.Member = 1
			e.cfg.peerOnly = true
			e.localMedia = localPeerFixture(t)
			queues := make([]chan Packet, players-1)
			for i := range queues {
				id := uint32(i + 2)
				n := &edgeRoute{Route: localRoute{Member: id, Scope: 9, Epoch: 1}}
				e.nodes[id] = n
				out := make(chan Packet, 16)
				queues[i] = out
				if !e.installPartyWire(partyWireRoute{node: n, mode: partyWireDirectUDP, revision: 1, until: time.Now().Add(time.Second), out: out}) {
					t.Fatal("install")
				}
				e.mu.Lock()
				for k := 0; k < 17; k++ {
					h := Header{Kind: 1, Source: 1, Target: id, Scope: 9, Epoch: 1}
					e.offerPartyWireLocked(n, h, []byte{byte(k)})
				}
				e.mu.Unlock()
				if len(out) != 16 || e.nativeDropped.Load() != uint64(i+1) {
					t.Fatal("queue budget")
				}
			}
			for i, out := range queues {
				audit := e.localMedia.lanes[i].dirs[0].counts.Encoded
				if audit.MaxPending != 16 || audit.QueueFull != 1 {
					t.Fatal("incorrect drop summary")
				}
				var s peerUDPTurns
				control := make(chan [probeFrameSize]byte, 16)
				optional := make(chan udpAckRequest, 1)
				optional <- udpAckRequest{}
				for k := 0; k < 16; k++ {
					control <- [probeFrameSize]byte{byte(k)}
				}
				for k := 0; k < 16; k++ {
					d, c, a := s.selectable(out, control, optional)
					if d == nil || a != nil || c != nil {
						t.Fatal("mandatory proof flood starved native")
					}
					p := <-d
					if p.H.Target != uint32(i+2) || p.Data[0] != byte(k) {
						t.Fatal("native order or isolation")
					}
					s.preferProof = true
					d, c, a = s.selectable(out, control, optional)
					if c == nil || a != nil || k < 15 && d != nil {
						t.Fatal("native flood starved proof")
					}
					if (<-c)[0] != byte(k) {
						t.Fatal("proof order")
					}
					s.preferProof = false
				}
				_, _, a := s.selectable(out, control, optional)
				if len(a) != 1 {
					t.Fatal("optional feedback lost")
				}
			}
			t.Logf("%d independent writers; %d accepted, %d excess rejected, %d mandatory proof turns", players-1, (players-1)*16, players-1, (players-1)*16)
		})
	}
}
