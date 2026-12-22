package main

import (
	"bytes"
	"math/rand"
	"net"
	"os"
	"testing"
	"time"
)

func TestPeerOnlyWindowsOrdered(t *testing.T) {
	old := os.Getenv("NINETYUS_TEST_IPV6_ALT") != ""
	m := newRecoveryMesh(t, 2, -1, true)
	m.rooms = []peerRoomMember{}
	m.batch = []uint32{}
	m.waitPairs(t, 1, 0, 0, 0)
	pair := meshLink{0, 1}
	m.fallback(t, pair, "probing_wss")
	m.waitPairs(t, 0, 1, 0, 0)
	before := m.stable(t)[pair]
	s := m.s.registry.lookup(m.members[0].ID)
	p := m.s.registry.lookup(m.members[1].ID)
	r := directSignalReply{Mode: "direct_wss", ValidForMS: 1000}
	m.s.advertisePeerMedia(&r, s, p, false)
	if r.PeerReference == old || r.TrialQuality == old || s.roomPack && p.roomPack == old || !s.roomPack {
		t.Fatal("wrong mutual capability")
	}
	m.rooms = []peerRoomMember{{m.members[0].ID, 75}, {m.members[1].ID, 75}}
	m.next = time.Time{}
	m.spin(t, 1350*time.Millisecond)
	rng := rand.New(rand.NewSource(350))
	n := 0
	for round := 0; round < 12; round++ {
		m.tick(t)
		for i, w := range m.workers {
			target := m.workers[1-i]
			port := w.ports[m.members[1-i].ID]
			full := make([]byte, 421)
			rng.Read(full)
			changed := bytes.Clone(full)
			changed[123]++
			// Nine identical records, forced refresh and changed data.
			for k := 0; k < 14; k++ {
				data := full
				switch k {
				case 10:
					data = changed
				case 11, 12:
					data = full[:8]
				case 13:
					data = append([]byte{255, 'P', 'C', '1', 6}, full...)
				}
				if _, err := w.native.WriteToUDP(data, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)}); err != nil {
					t.Fatal("send")
				}
				target.native.SetReadDeadline(time.Now().Add(700 * time.Millisecond))
				recv := make([]byte, 8193)
				read, _, err := target.native.ReadFromUDP(recv)
				if err != nil || !bytes.Equal(data, recv[:read]) {
					t.Fatalf("incorrect ordered delivery, step=%d", k)
				}
				n++
			}
		}
		if round == 5 {
			m.rooms = []peerRoomMember{}
			m.next = time.Time{}
		}
		m.spin(t, 75*time.Millisecond)
	}
	if before.Revision != m.stable(t)[pair].Revision {
		t.Fatal("unexpected route switch")
	}
	m.noRelay(t)
	t.Logf("old peer=%v reference=%v %d deliveries no relay", old, r.PeerReference, n)
}
