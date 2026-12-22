package ordered

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestReferenceLiteralRunsPreserveEveryNativeByte(t *testing.T) {
	var tx Sender
	var rx Receiver
	route := Route{1, 2, 30, 40, 5}
	base := fullRecord(1, 3, 91, 256, 0x27)
	if !tx.Track(route, 1, base) {
		t.Fatal("anchor")
	}
	if _, receipt, err := rx.Decode(route, 1, base, Anchor); err != nil || !receipt {
		t.Fatal("original")
	}
	tx.Receipt(1, false)
	ack := []byte{0, 3, 20, 0, 0, 0, 0, 0}
	changed := fullRecord(1, 3, 91, 256, 0x28)
	unreliable := fullRecord(2, 3, 90, 120, 0x29)
	newRecord := fullRecord(1, 3, 92, 190, 0x80)
	literals := [][]byte{bytes.Repeat(ack, 3), bytes.Join([][]byte{ack, changed, unreliable, newRecord}, nil), bytes.Repeat(ack, 2)}
	native := bytes.Join([][]byte{literals[0], base, literals[1], base, literals[2]}, nil)
	stream, mode := tx.Encode(route, native)
	if mode != Reference {
		t.Fatal("no verified references")
	}
	expected := 0
	for i, raw := range literals {
		if stream[expected] != 0 || int(binary.BigEndian.Uint16(stream[expected+1:])) != len(raw) ||
			!bytes.Equal(stream[expected+3:expected+3+len(raw)], raw) {
			t.Fatal("literal bytes or order changed")
		}
		expected += 3 + len(raw)
		if i < 2 {
			if stream[expected] != 1 || binary.BigEndian.Uint64(stream[expected+1:]) != 1 {
				t.Fatal("reference token")
			}
			expected += referenceSize
		}
	}
	if expected != len(stream) {
		t.Fatal("unintended token")
	}
	restored, receipt, err := rx.Decode(route, 2, stream, Reference)
	if err != nil || receipt || !bytes.Equal(restored, native) {
		t.Fatal("game bytes changed")
	}
	t.Logf("ordered stream bytes before=%d now=%d", len(stream)+3*(9-3), len(stream))
}
