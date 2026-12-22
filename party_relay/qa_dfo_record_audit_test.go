package main

import "testing"

func TestGameNativeRecordLengths(t *testing.T) {
	ack := []byte{0, 0, 1, 0, 0, 0, 0, 0}
	reliable := []byte{1, 3, 0, 0, 0, 7, 0, 0, 0, 1, 0, 23, 2, 0, 45, 67}
	direct := []byte{2, 4, 0, 0, 0, 2, 0, 0, 0, 12, 34}
	fragment := []byte{8, 5, 0, 0, 0, 0x90, 1, 0, 0, 2, 1, 0x2c, 1, 2, 0, 56, 78}
	for _, c := range []struct {
		data []byte
		kind int
	}{
		{ack, nativeAck}, {reliable, nativeReliable}, {direct, nativeDirect}, {fragment, nativeFragment},
	} {
		counts, ok := countNativeRecords(c.data)
		if !ok || counts.Count[c.kind] != 1 || counts.Bytes[c.kind] != uint64(len(c.data)) {
			t.Fatalf("wrong length for kind %d", c.kind)
		}
		if _, ok := countNativeRecords(c.data[:len(c.data)-1]); ok {
			t.Fatalf("truncated kind %d counted", c.kind)
		}
	}
	acksAndData := append(append(append([]byte{}, ack...), reliable...), direct...)
	counts, ok := countNativeRecords(acksAndData)
	if !ok || counts.Count[nativeAck] != 1 || counts.Count[nativeReliable] != 1 || counts.Count[nativeDirect] != 1 || counts.reliableChildren != 2 {
		t.Fatalf("mixed datagram and child records: got %+v", counts)
	}
}
