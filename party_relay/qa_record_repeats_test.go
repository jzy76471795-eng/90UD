package main

import (
	"encoding/binary"
	"testing"
	"time"
)

func fixtureReliableRecord(sequence uint32, child []byte) []byte {
	p := make([]byte, 11+len(child))
	p[0] = nativeReliable
	binary.LittleEndian.PutUint32(p[1:5], sequence)
	binary.LittleEndian.PutUint16(p[5:7], uint16(len(child)+2))
	binary.LittleEndian.PutUint16(p[9:11], uint16(len(child)))
	copy(p[11:], child)
	return p
}

func TestClassifyRepeatedNativeAndApplicationRecords(t *testing.T) {
	var a nativeRecordRepeatStats
	now := time.Unix(1, 0)
	body := make([]byte, 289)
	body[1] = 0x42
	first := fixtureReliableRecord(1, body)
	second := fixtureReliableRecord(2, body)
	third := fixtureReliableRecord(2, append(body[:288], 0x44))
	fourth := fixtureReliableRecord(3, body)
	input := []Packet{
		{H: Header{Source: 1, Target: 2, Scope: 1, Epoch: 1}, Data: first, At: now},
		{H: Header{Source: 1, Target: 2, Scope: 1, Epoch: 1}, Data: first, At: now.Add(35 * time.Millisecond)},
		{H: Header{Source: 1, Target: 2, Scope: 1, Epoch: 1}, Data: second, At: now.Add(60 * time.Millisecond)},
		{H: Header{Source: 1, Target: 2, Scope: 1, Epoch: 1}, Data: third, At: now.Add(100 * time.Millisecond)},
		{H: Header{Source: 1, Target: 3, Scope: 1, Epoch: 1}, Data: fourth, At: now.Add(110 * time.Millisecond)},
	}
	for _, p := range input {
		a.observe(p)
	}
	for k, v := range map[string]uint64{
		"record_large_same_sequence_same_body_bytes":            300,
		"record_large_same_reliable_sequence_same_body_bytes":   300,
		"record_large_same_sequence_changed_body_bytes":         300,
		"record_large_new_sequence_same_body_bytes":             300,
		"record_large_new_sequence_same_body_under_250ms_bytes": 300,
		"record_large_app_0042_records":                         3,
		"record_large_app_0042_identical_in_new_sequence_bytes": 289,
	} {
		if a.totals[k] != v {
			t.Errorf("%s got %d, want %d", k, a.totals[k], v)
		}
	}
}

func TestClassifyTagOnlyChangesSeparately(t *testing.T) {
	var a nativeRecordRepeatStats
	now := time.Unix(4, 0)
	before := make([]byte, 300)
	before[0], before[1] = 2, 0x68
	after := append([]byte(nil), before...)
	after[3] = 0x29
	route := Header{Source: 1, Target: 2, Scope: 1, Epoch: 1}
	a.observe(Packet{H: route, Data: fixtureReliableRecord(1, before), At: now})
	a.observe(Packet{H: route, Data: fixtureReliableRecord(2, after), At: now.Add(50 * time.Millisecond)})
	if v := a.totals["record_large_app_0068_identical_payload_new_sequence_bytes"]; v != 293 {
		t.Fatalf("application payload byte count got %d, want 293", v)
	}
	if a.totals["record_large_new_sequence_same_body_bytes"] != 0 {
		t.Fatal("changed application tag counted as identical native record body")
	}
}
