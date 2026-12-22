package main

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"io"
	"math/rand"
	"testing"
)

// Original single-v1 encoder. Compare the *actual* retained wire size,
// including the raw fallback for packets that never qualify.
func equipmentBaseline1537(src []byte) []byte {
	if len(src) < packetDeflateMinimum || len(src) > maxNative {
		return nil
	}
	var buf bytes.Buffer
	buf.Grow(len(src) + 32)
	buf.WriteByte(packetDeflateToken)
	buf.Write(binary.BigEndian.AppendUint16(nil, uint16(len(src))))
	w := packetWriters.Get().(*flate.Writer)
	w.Reset(&buf)
	_, e := w.Write(src)
	c := w.Close()
	w.Reset(io.Discard)
	packetWriters.Put(w)
	if e != nil || c != nil || buf.Len()+packetDeflateSaving > len(src) {
		return nil
	}
	return buf.Bytes()
}

func equipmentOpaqueFixture(n int, seq uint32) []byte {
	p := syntheticEventPacket(seq, n)
	rng := rand.New(rand.NewSource(int64(seq)))
	for k := 18; k+29 <= len(p); k += 38 {
		rng.Read(p[k : k+29])
	}
	return p
}

func equipmentShapes() []struct {
	name string
	p    []byte
} {
	op := equipmentOpaqueFixture(8, 123456)
	return []struct {
		name string
		p    []byte
	}{
		{"ack", make([]byte, 8)},
		{"shape8", syntheticEventPacket(123456, 8)},
		{"shape16", syntheticEventPacket(123456, 16)},
		{"shape30", syntheticEventPacket(123456, 30)},
		{"opaque8", op},
		{"opaque30", equipmentOpaqueFixture(30, 123456)},
		{"opaque8_twice", append(bytes.Clone(op), op...)},
		{"large", syntheticEventPacket(123456, 46)},
	}
}

func equipmentCheck(t *testing.T, p []byte) (int, int) {
	t.Helper()
	old, now := equipmentBaseline1537(p), packWSSPacket(p)
	if (old == nil) != (now == nil) || len(now) > len(old) {
		t.Fatalf("unexpected fallback or expansion native=%d old=%d new=%d", len(p), len(old), len(now))
	}
	if old == nil {
		return len(p), len(p)
	}
	if (len(p) > packetRefineMax || len(old) < 64 || len(old)*10 > len(p)*9) && !bytes.Equal(old, now) {
		t.Fatal("ineligible output changed")
	}
	// Reuse both writer pools before independent, reverse-order decoding.
	packWSSPacket(syntheticEventPacket(9, 15))
	for _, data := range [][]byte{now, old} {
		got, e := unpackWSSPacket(data)
		if e != nil || !bytes.Equal(p, got) {
			t.Fatalf("decode native=%d: %v", len(p), e)
		}
	}
	return len(old), len(now)
}

func TestEquipmentPacketSavings(t *testing.T) {
	improved := 0
	for _, s := range equipmentShapes() {
		a, b := equipmentCheck(t, s.p)
		if b < a {
			improved++
		}
		t.Logf("%s native=%d encoded=%d->%d wire=%d->%d", s.name, len(s.p), a, b, managedWSSWireSize(1200, a), managedWSSWireSize(1200, b))
	}
	if improved == 0 {
		t.Fatal("no reduction")
	}
}

func TestEquipmentPacketMixed(t *testing.T) {
	rng := rand.New(rand.NewSource(1538))
	for _, n := range []int{0, 8, 191, 192, 193, 313, 617, 1096, 1149, 1535, 1536, 1537, 8192, 8193} {
		for i := 0; i <= 16; i++ {
			p := make([]byte, n)
			rng.Read(p[:n*i/16])
			equipmentCheck(t, p)
		}
	}
	for i := uint32(1); i <= 96; i++ {
		p := syntheticEventPacket(i, 8)
		p[32] = byte(i)
		equipmentCheck(t, p)
	}
}

func BenchmarkEquipmentEncode(b *testing.B) {
	for _, s := range equipmentShapes() {
		for _, enc := range []struct {
			name string
			fn   func([]byte) []byte
		}{{"base", equipmentBaseline1537}, {"refine", packWSSPacket}} {
			b.Run(s.name+"/"+enc.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					enc.fn(s.p)
				}
			})
		}
	}
}
