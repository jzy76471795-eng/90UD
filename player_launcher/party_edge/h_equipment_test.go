package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"math/rand"
	"testing"
)

func hBeforePeer(mode partyWireMode, data []byte) []byte {
	if len(data) >= maxNative || len(data) < packetDeflateMinimum {
		return nil
	}
	body := packWSSPacket(data)
	if body == nil || mode == partyWireDirectWSS && 1+base64.RawStdEncoding.EncodedLen(len(body))+packetDeflateSaving > len(data) {
		return nil
	}
	return peerMediaFrame(mode, body)
}
func hLen(raw, packed []byte) int {
	if packed == nil {
		return len(raw)
	}
	return len(packed)
}
func hRoundtrip(t *testing.T, mode partyWireMode, data []byte) (int, int) {
	t.Helper()
	orig := bytes.Clone(data)
	before, after := hBeforePeer(mode, data), packPeerSingle(mode, data)
	if !bytes.Equal(orig, data) {
		t.Fatal("input changed")
	}
	for _, p := range [][]byte{after, before} {
		if p == nil {
			continue
		}
		restored, second, err := unpackPeerMedia(mode, p)
		if err != nil || !bytes.Equal(restored, orig) || second != nil {
			t.Fatal("not an independent exact single", len(data), mode)
		}
	}
	oldLen, newLen := hLen(data, before), hLen(data, after)
	if newLen > oldLen {
		t.Fatal("regression", oldLen, newLen)
	}
	if (len(data) <= 1536 || len(data) > 3072) && !bytes.Equal(before, after) {
		t.Fatal("changed outside budget")
	}
	return oldLen, newLen
}
func TestHEquipCoverage(t *testing.T) {
	rows := equipmentShapes()
	for _, count := range []int{41, 48, 60, 80, 81, 100} {
		rows = append(rows, struct {
			name string
			p    []byte
		}{fmt.Sprintf("shape%d", count), syntheticEventPacket(123456, count)})
	}
	for _, row := range rows {
		u, v := hRoundtrip(t, partyWireDirectUDP, row.p)
		w, z := hRoundtrip(t, partyWireDirectWSS, row.p)
		t.Logf("%s native=%d UDP=%d->%d WSS=%d->%d", row.name, len(row.p), u, v, w, z)
	}
}
func TestHEquipDatagrams(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	improved := 0
	for _, mode := range []partyWireMode{partyWireDirectUDP, partyWireDirectWSS} {
		for _, size := range []int{8, 191, 192, 255, 256, 1535, 1536, 1537, 1900, 2800, 3071, 3072, 3073, 8191, 8192} {
			for j := 0; j < 12; j++ {
				d := make([]byte, size)
				if j == 0 {
					rng.Read(d)
				} else if j < 6 {
					for k := 0; k < len(d); k++ {
						d[k] = byte(rng.Intn(1 << j))
					}
				} else {
					copy(d, syntheticEventPacket(uint32(j), size/38+1))
				}
				a, b := hRoundtrip(t, mode, d)
				if b < a {
					improved++
				}
			}
		}
		// Preserve a duplicate with new invocation and a one-byte change.
		p := syntheticEventPacket(5, 60)
		frames := [][]byte{packPeerSingle(mode, p), packPeerSingle(mode, p)}
		other := bytes.Clone(p)
		other[170]++
		frames = append(frames, packPeerSingle(mode, other))
		// Decode the independent later frame first. No earlier frame is needed.
		for _, i := range []int{2, 0, 1} {
			want := p
			if i == 2 {
				want = other
			}
			got, b, err := unpackPeerMedia(mode, frames[i])
			if err != nil || b != nil || !bytes.Equal(want, got) {
				t.Fatal("cross-frame dependency")
			}
		}
	}
	if improved == 0 {
		t.Fatal("no gain")
	}
	t.Logf("tested=360 improved=%d", improved)
}
func BenchmarkHEquip(b *testing.B) {
	for _, n := range []int{46, 60, 80} {
		data := syntheticEventPacket(123456, n)
		for _, implementation := range []struct {
			name string
			pack func(partyWireMode, []byte) []byte
		}{{"before", hBeforePeer}, {"candidate", packPeerSingle}} {
			b.Run(fmt.Sprintf("n%d/%s", n, implementation.name), func(b *testing.B) {
				for b.Loop() {
					implementation.pack(partyWireDirectUDP, data)
				}
			})
		}
	}
}
