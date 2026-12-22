package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// This drives the normal local game sockets and the original parent RIPC v1.
// Never send a NEV2 message or feed the edge's outgoing queues directly.
func TestRFightSocket(t *testing.T)     { runFightSocket(t, false) }
func TestSCompositeSocket(t *testing.T) { runFightSocket(t, true) }
func runFightSocket(t *testing.T, composite bool) {
	cost, label := 75, "fight records"
	if composite {
		cost, label = 110, "composite records"
	}
	if os.Getenv("NINETYUS_PEER_ONLY_EXE") == "" {
		t.Skip("two local edge processes needed")
	}
	for _, mode := range []string{"both", "one", "off", "revoked", "dual"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("Q_ACK_TEST", "both")
			t.Setenv("R_FIGHT_TEST", mode)
			if mode == "revoked" {
				t.Setenv("R_FIGHT_TEST", "both")
			}
			t.Setenv("P_TEST_EVENTS", "")
			if mode == "dual" {
				t.Setenv("P_TEST_EVENTS", "both")
				t.Setenv("R_FIGHT_TEST", "both")
			}
			m := newRecoveryMesh(t, 2, -1, true)
			m.rooms = []peerRoomMember{}
			m.batch = []uint32{}
			m.waitPairs(t, 1, 0, 0, 0)
			const phase = uint64(1<<63 + 431)
			m.pSource = true
			m.combat = []peerRoomMember{{m.members[0].ID, phase}, {m.members[1].ID, phase}}
			m.next = time.Time{}
			m.spin(t, 1600*time.Millisecond)
			if mode == "revoked" {
				m.pSource = false
				m.next = time.Time{}
				m.spin(t, time.Second)
			}
			wave := func(i int, rows [][]byte) {
				t.Helper()
				sender, receiver := m.workers[i], m.workers[1-i]
				dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(sender.ports[m.members[1-i].ID])}
				for _, b := range rows {
					if _, err := sender.native.WriteToUDP(b, dst); err != nil {
						t.Fatal("send failed")
					}
				}
				buf := make([]byte, 512)
				receiver.native.SetReadDeadline(time.Now().Add(750 * time.Millisecond))
				for j, b := range rows {
					n, _, err := receiver.native.ReadFromUDP(buf)
					if err != nil || !bytes.Equal(b, buf[:n]) {
						t.Fatal("unexpected native delivery", i, j)
					}
				}
			}
			for round := 0; round < 12; round++ {
				m.tick(t)
				var data, acks [][]byte
				for j := 0; j < 12; j++ {
					seq := uint32(100 + round*12 + j)
					b := []byte{1, 0, 0, 0, 0, 2, 0, 3, 0, 20, byte(j)}
					binary.LittleEndian.PutUint32(b[1:], seq)
					if composite {
						row := []byte{1, 0, 0, 0, 0, 10, 0, 3, 0, 8, 0, 1, 12, 0, 0, 0, 0, 0, byte(j)}
						binary.LittleEndian.PutUint32(row[1:], seq)
						tail := bytes.Clone(row)
						binary.LittleEndian.PutUint32(tail[1:], seq-28)
						tail[12] = 7
						b = []byte{0, 2, 0, 0, 0, 0, 0, 0}
						binary.LittleEndian.PutUint32(b[2:], seq+1)
						b = append(append(b, row...), tail...)
					}
					data = append(data, b)
					a := []byte{0, 2, 0, 0, 0, 0, 0, 0}
					binary.LittleEndian.PutUint32(a[2:], seq+1)
					acks = append(acks, a)
				}
				wave(1, data)
				wave(0, acks)
			}
			m.noRelay(t)
			w := m.workers[1]
			w.finishInput()
			var reports []string
			waitUDP(t, 3, func() bool {
				reports, _ = filepath.Glob(filepath.Join(w.mediaDir, "peer-media-*.json"))
				return len(reports) > 0
			})
			var count, total, frames int
			for _, p := range reports {
				b, err := os.ReadFile(p)
				var r struct {
					Pairs []struct {
						UDPOut struct {
							Transport struct {
								Count  int `json:"reliable_fight_pairs"`
								Bytes  int
								Frames int
							}
						}
					}
				}
				if err != nil || json.Unmarshal(b, &r) != nil {
					t.Fatal("metrics missing")
				}
				for _, pair := range r.Pairs {
					count += pair.UDPOut.Transport.Count
					total += pair.UDPOut.Transport.Bytes
					frames += pair.UDPOut.Transport.Frames
				}
			}
			t.Logf("legacy game socket: 144 %s delivered; merged=%d frames=%d encoded=%d", label, count, frames, total)
			if (mode == "both" || mode == "dual") != (count > 0) || frames+count != 144 || total != 144*cost-count*54 {
				t.Fatal("wire count or opt-in")
			}
		})
	}
}
