package ordered

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

func fullRecord(kind, slot byte, sequence uint32, length int, fill byte) []byte {
	child := append([]byte{1, 0x2d, 0, 0, 0, 0, 0}, bytes.Repeat([]byte{fill}, length)...)
	body := append(binary.LittleEndian.AppendUint16(nil, uint16(len(child))), child...)
	row := binary.LittleEndian.AppendUint32([]byte{kind}, sequence)
	row = binary.LittleEndian.AppendUint16(row, uint16(len(body)))
	return append(append(row, slot, 0), body...)
}

func TestOrderedReferenceRequiresReceiptAndRestoresAckAndSibling(t *testing.T) {
	var source Sender
	var destination Receiver
	route := Route{1, 2, 30, 40, 5}
	first := fullRecord(1, 3, 91, 256, 0x27)
	if raw, mode := source.Encode(route, first); mode != Anchor || !bytes.Equal(raw, first) || !source.Track(route, 1, raw) {
		t.Fatal("first appearance should be a full native datagram")
	}
	if _, mode := source.Encode(route, first); mode != Anchor {
		t.Fatal("unacknowledged original was referenced")
	}
	if restored, receipt, err := destination.Decode(route, 1, first, Anchor); !receipt || err != nil || !bytes.Equal(restored, first) {
		t.Fatal("the original was not recorded for later references")
	}
	source.Receipt(1, false)
	ack := []byte{0, 3, 42, 0, 0, 0, 0, 0}
	newSibling := fullRecord(1, 3, 92, 190, 0x10)
	repeat := bytes.Join([][]byte{ack, first, newSibling}, nil)
	encoded, mode := source.Encode(route, repeat)
	if mode != Reference || len(encoded) >= len(repeat) {
		t.Fatal("the acknowledged exact record was not reduced")
	}
	decoded, receipt, err := destination.Decode(route, 2, encoded, mode)
	if err != nil || receipt || !bytes.Equal(decoded, repeat) {
		t.Fatal("the game ACK, retry or new sibling changed during recovery")
	}
	var cold Receiver
	if _, _, err := cold.Decode(route, 2, encoded, mode); !errors.Is(err, ErrReference) {
		t.Fatal("a missing dictionary was not independently rejected")
	}
	changedRoute := route
	changedRoute.Revision++
	if _, _, err := destination.Decode(changedRoute, 2, encoded, mode); !errors.Is(err, ErrReference) {
		t.Fatal("a previous revision's cached data was accepted on the new route")
	}
	if raw, mode := source.Encode(changedRoute, first); mode != Anchor || !bytes.Equal(raw, first) {
		t.Fatal("a transport change did not begin with a full original")
	}
	source.Receipt(2, true)
	if raw, mode := source.Encode(route, first); mode != Original || !bytes.Equal(raw, first) {
		t.Fatal("recovery did not return to the original WSS representation")
	}
}

func TestUncertainIdentityAndOtherNativeKindsRemainLiteral(t *testing.T) {
	var source Sender
	route := Route{1, 2, 30, 40, 5}
	first := fullRecord(1, 3, 91, 256, 0x27)
	changed := fullRecord(1, 3, 91, 256, 0x28)
	if !source.Track(route, 1, first) || !source.Track(route, 2, changed) {
		t.Fatal("synthetic reliable records could not be tracked")
	}
	source.Receipt(1, false)
	source.Receipt(2, false)
	for _, data := range [][]byte{
		first, changed, fullRecord(1, 3, 92, 256, 0x27), fullRecord(1, 4, 91, 256, 0x27),
		fullRecord(2, 3, 91, 256, 0x27), []byte{99, 98, 97},
	} {
		if raw, mode := source.Encode(route, data); mode == Reference || !bytes.Equal(raw, data) {
			t.Fatal("an uncertain or unrelated record was referenced")
		}
	}
}

func TestSenderOnlyReferencesRetainedSlotsDespiteSkippedAnchors(t *testing.T) {
	var source Sender
	var destination Receiver
	route := Route{1, 2, 30, 40, 5}
	first := fullRecord(1, 3, 91, 256, 0x27)
	var last []byte
	for i := uint64(1); i <= 85; i++ {
		data := first
		if i != 1 {
			data = fullRecord(1, 3, 91+uint32(i), 128, byte(i))
		}
		if !source.Track(route, i, data) {
			t.Fatal("bounded dictionary did not admit a new original")
		}
		if i%2 != 0 {
			if _, receipt, err := destination.Decode(route, i, data, Anchor); err != nil || !receipt {
				t.Fatal("anchored packet could not enter the receiving dictionary")
			}
			source.Receipt(i, false)
		}
		last = data
	}
	if _, mode := source.Encode(route, first); mode == Reference {
		t.Fatal("sender reused an anchor past its bound")
	}
	data, mode := source.Encode(route, last)
	if raw, _, err := destination.Decode(route, 86, data, mode); mode != Reference || err != nil || !bytes.Equal(raw, last) {
		t.Fatal("skipped (unacknowledged) anchors broke recovery of a retained reference")
	}
}
