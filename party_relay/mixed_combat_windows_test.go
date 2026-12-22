package main

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

// Synthetic native records. A repeated byte string still represents a
// separate datagram. Reordering between different peers is permitted.
func TestPeerOnlyWindowsCombat(t *testing.T) {
	m := newRecoveryMesh(t, 4, -1, true)
	m.rooms = []peerRoomMember{}
	m.batch = []uint32{}
	m.waitPairs(t, 6, 0, 0, 0)
	for _, p := range []meshLink{{0, 1}, {0, 2}, {1, 3}} {
		m.fallback(t, p, "probing_wss")
	}
	m.waitPairs(t, 3, 3, 0, 0)
	before := m.stable(t)
	for _, member := range m.members {
		s := m.s.registry.lookup(member.ID)
		if s == nil || !s.peerCompact {
			t.Fatal("missing compact agreement")
		}
	}
	n := 0
	for round := 0; round < 12; round++ {
		for kind := 0; kind < 5; kind++ {
			m.tick(t)
			want := make([]map[string]bool, 4)
			for i := range want {
				want[i] = map[string]bool{}
			}
			for i, w := range m.workers {
				for j, dest := range m.members {
					if i == j {
						continue
					}
					data := make([]byte, 2289)
					tag := byte(i*4 + j + 1)
					data[0], data[1] = tag, byte(round)
					binary.LittleEndian.PutUint16(data[5:], 2280)
					for offset := 9; offset < len(data); offset += 38 {
						binary.LittleEndian.PutUint16(data[offset:], 36)
						data[offset+2] = 45
						binary.LittleEndian.PutUint32(data[offset+4:], uint32(offset+round))
						data[offset+11] = tag
					}
					switch kind {
					case 0, 1: // byte-identical resend
					case 2:
						data[len(data)-1]++ // only one changed byte
					case 3:
						copy(data, []byte{255, 'P', 'C', '1', tag, byte(round)}) // extension collision
					case 4:
						data = bytes.Repeat([]byte{tag, byte(round)}, 4)
					}
					want[j][string(data)] = true
					port := w.ports[dest.ID]
					if port == 0 {
						t.Fatal("missing route")
					}
					if _, err := w.native.WriteToUDP(data, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)}); err != nil {
						t.Fatal("send")
					}
				}
			}
			until := time.Now().Add(750 * time.Millisecond)
			for j, w := range m.workers {
				_ = w.native.SetReadDeadline(until)
				for len(want[j]) > 0 {
					b := make([]byte, 8193)
					k, _, err := w.native.ReadFromUDP(b)
					if err != nil || !want[j][string(b[:k])] {
						t.Fatalf("incorrect delivery round=%d kind=%d receiver_slot=%d", round, kind, j)
					}
					delete(want[j], string(b[:k]))
					n++
				}
			}
		}
		for p, v := range m.stable(t) {
			if before[p].Revision != v.Revision || before[p].Mode != v.Mode {
				t.Fatal("route changed")
			}
		}
		m.spin(t, 100*time.Millisecond)
	}
	m.noRelay(t)
	if n != 720 {
		t.Fatal("delivery count")
	}
	t.Logf("%d deliveries checked including 144 exact repeats, 144 one-byte changes and 144 marker collisions; zero server game bytes", n)
}
