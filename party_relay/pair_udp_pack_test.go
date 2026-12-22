package main

import (
	"bytes"
	"math/rand"
	"testing"
	"time"
)

func TestPairPackedUDP(t *testing.T) {
	raw := make([]byte, 8192)
	rand.New(rand.NewSource(110)).Read(raw)
	partial := append(append([]byte{}, raw[:2000]...), raw[:2000]...)
	h := Header{Source: 1, Target: 2, Scope: 3, Epoch: 4, PairRevision: 7, Kind: 1}
	for _, tc := range []struct {
		name            string
		data            []byte
		enabled, packed bool
	}{
		{"small", raw[:8], true, false}, {"old", partial, false, false}, {"random", raw, true, false},
		{"repeated", partial, true, true}, {"max", bytes.Repeat([]byte{42}, 8192), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, rx, b := codecs(512)
			legacy, err := tx.encodePairUDP(h, tc.data, false)
			if err != nil {
				t.Fatal(err)
			}
			frames, err := tx.encodePairUDP(h, tc.data, tc.enabled)
			if err != nil {
				t.Fatal(err)
			}
			logical := func(frames [][]byte) int {
				n := 0
				for _, f := range frames {
					n += len(f)
				}
				return n
			}
			if tc.packed && logical(frames) >= logical(legacy) || !tc.packed && logical(frames) != logical(legacy) {
				t.Fatal("size")
			}
			t.Logf("wire %d -> %d", logical(legacy), logical(frames))
			permit := func(x Header) bool {
				return x.PairRevision == h.PairRevision && x.Epoch == h.Epoch && x.Scope == h.Scope
			}
			var payload []byte
			for j := len(frames) - 1; j >= 0; j-- {
				f := frames[j]
				if tc.packed {
					if _, _, err := rx.decodeProfile(f, time.Now(), false, true, true, permit); err == nil {
						t.Fatal("accepted on WSS or legacy")
					}
				}
				got, data, err := rx.decodeDatagram(f, time.Now(), false, true, false, tc.enabled, permit)
				if err != nil || got.PackedUDP != tc.packed || got.Ordered {
					t.Fatal("wire mismatch")
				}
				if data != nil {
					payload = data
				}
			}
			if tc.packed {
				payload, err = unpackWSSPacket(payload)
			}
			if err != nil || !bytes.Equal(tc.data, payload) || b.bytes.Load() != 0 {
				t.Fatal("not restored")
			}
			if _, _, err := rx.decodeDatagram(frames[0], time.Now(), false, true, false, true, permit); err == nil {
				t.Fatal("duplicate")
			}
		})
	}
}
