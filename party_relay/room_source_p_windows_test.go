package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"
	"time"
)

type eventP struct {
	Magic, Op                                           uint32
	Serial                                              uint64
	PID, Peer                                           uint32
	Birth                                               uint64
	Context, Status                                     uint32
	Scope, Epoch, Revision, Room, Ticket, First, Second uint64
	Data                                                [40]byte
	Size, Socket                                        uint32
}

func testVisitNow() uint64 { return uint64(time.Now().UnixNano()/100) + 116444736000000000 }

func TestSourceMeshP(t *testing.T) {
	if os.Getenv("NINETYUS_PEER_ONLY_EXE") == "" {
		t.Skip("uses two test processes")
	}
	for _, mode := range []string{"both", "one"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("P_TEST_EVENTS", mode)
			m := newRecoveryMesh(t, 2, -1, true)
			m.rooms = []peerRoomMember{}
			m.batch = []uint32{}
			m.waitPairs(t, 1, 0, 0, 0)
			m.spin(t, 900*time.Millisecond)
			w := m.workers[0]
			fd, err := os.OpenFile(w.eventPath, os.O_RDWR, 0)
			if err != nil {
				t.Fatal("event process unavailable")
			}
			defer fd.Close()
			var serial uint64
			ask := func(q eventP) eventP {
				t.Helper()
				serial++
				q.Serial = serial
				q.Magic = 0x3256454e
				q.PID = w.game.PID
				q.Birth = w.game.Created
				q.Context = w.context
				q.Peer = m.members[1].ID
				q.Scope = m.members[0].Scope
				q.Epoch = m.members[0].Epoch
				q.Socket = w.actor + 100
				var a eventP
				if binary.Write(fd, binary.LittleEndian, q) != nil || binary.Read(fd, binary.LittleEndian, &a) != nil || a.Serial != q.Serial {
					t.Fatal("event IPC", serial)
				}
				return a
			}
			if ask(eventP{Op: 5, First: testVisitNow(), Room: 45}).Status != 1 {
				t.Fatal("enter")
			}
			grant := func() eventP { return ask(eventP{Op: 1, First: 45}) }
			if grant().Status != 0 {
				t.Fatal("early grant")
			}
			const phase = uint64(1<<63 + 732)
			m.pSource = true
			m.combat = []peerRoomMember{{m.members[0].ID, phase}, {m.members[1].ID, phase}}
			m.next = time.Time{}
			m.spin(t, 1600*time.Millisecond)
			g := grant()
			if mode == "one" {
				if g.Status != 0 {
					t.Fatal("mixed version got grant")
				}
				if m.burst(t, 4) != 4 {
					t.Fatal("v1 traffic failed")
				}
				m.noRelay(t)
				return
			}
			if g.Status != 1 || g.Ticket == 0 || g.Room != phase {
				t.Fatal("no bilateral grant", g.Status)
			}
			send := func() eventP {
				q := eventP{Op: 2, Size: 16, Ticket: g.Ticket, Revision: g.Revision, Room: g.Room, First: testVisitNow()}
				copy(q.Data[:], "0123456789abcdef")
				q.Second = testVisitNow()
				return ask(q)
			}
			if send().Status != 1 {
				t.Fatal("created packets not accepted")
			}
			peer := m.workers[1].native
			peer.SetReadDeadline(time.Now().Add(350 * time.Millisecond))
			for i := 0; i < 2; i++ {
				b := make([]byte, 40)
				n, _, err := peer.ReadFromUDP(b)
				if err != nil || n != 8 || !bytes.Equal(b[:n], []byte("0123456789abcdef")[i*8:i*8+8]) {
					t.Fatal("room delivery", i)
				}
			}
			m.combat = nil
			m.next = time.Time{}
			m.spin(t, 900*time.Millisecond)
			if send().Status != 0 || grant().Status != 0 {
				t.Fatal("stale grant")
			}
			m.noRelay(t)
			t.Log("both edges: fresh room delivered 2 x 8 B, old ticket rejected")
		})
	}
}
