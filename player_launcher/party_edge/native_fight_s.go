package main

import "encoding/binary"

// Decode opaque lengths only. Count selected original client operations, not
// their values or actor identifiers. Receiving a record is not evidence that
// the engine applied a checkpoint. Never use these counters as authorization.
type syncCountsS struct {
	Request   uint64 `json:"request"`
	Response  uint64 `json:"response"`
	Object    uint64 `json:"object"`
	Dungeon   uint64 `json:"dungeon"`
	Map       uint64 `json:"map"`
	HP        uint64 `json:"hp"`
	AI        uint64 `json:"ai"`
	RetryTail uint64 `json:"older_tail"`
}

func (c *syncCountsS) child(b []byte) bool {
	valid, _ := nativeGameChild(b)
	if !valid {
		return false
	}
	switch binary.LittleEndian.Uint16(b[1:]) {
	case 7:
		c.AI++
	case 12:
		c.HP++
	case 116:
		c.Request++
	case 117:
		c.Response++
	case 118:
		c.Object++
	case 119:
		c.Dungeon++
	case 120:
		c.Map++
	}
	return true
}
func (c *syncCountsS) observe(data []byte) {
	if len(data) == 0 || len(data) > maxNative {
		return
	}
	tmp := *c
	var prev []byte
	for len(data) > 0 {
		if data[0] == 0 {
			if len(data) < 8 || data[1] > 9 || data[6] > 245 {
				return
			}
			n := 8 + int(data[6])/8
			if n > len(data) {
				return
			}
			data = data[n:]
			prev = nil
			continue
		}
		if len(data) < 10 || data[7] > 9 || (data[0] != 1 && data[0] != 2) {
			return
		}
		n := 9 + int(binary.LittleEndian.Uint16(data[5:]))
		if n <= 9 || n > len(data) {
			return
		}
		payload := data[9:n]
		if data[0] == 2 {
			if !tmp.child(payload) {
				return
			}
			prev = nil
		} else {
			if len(prev) > 0 && prev[7] == data[7] && seqS(prev) > seqS(data) {
				tmp.RetryTail++
			}
			prev = data[:n]
			for len(payload) > 0 {
				if len(payload) < 2 {
					return
				}
				end := 2 + int(binary.LittleEndian.Uint16(payload))
				if end > len(payload) || !tmp.child(payload[2:end]) {
					return
				}
				payload = payload[end:]
			}
		}
		data = data[n:]
	}
	*c = tmp
}
func seqS(b []byte) uint32 { return binary.LittleEndian.Uint32(b[1:]) }

// Preserve original datagram boundaries. A native record can carry an ACK
// prefix and one previous reliable item. Never place two copies of the
// same reliable sequence into one UDP failure domain.
type fightShapeS struct{ first, tail, ack []byte }

func decodeFightS(b []byte) (v fightShapeS, ok bool) {
	if len(b) < 10 || len(b) > fightMax {
		return
	}
	if b[0] == 0 {
		if !plainAck(b[:8]) {
			return
		}
		v.ack = b[:8]
		b = b[8:]
	}
	if len(b) < 10 || b[0] != 1 || b[7] > 9 {
		return
	}
	n := 9 + int(binary.LittleEndian.Uint16(b[5:]))
	if n <= 9 || n > len(b) {
		return
	}
	v.first = b[:n]
	if n < len(b) {
		t := b[n:]
		if len(t) < 10 || t[0] != 1 || t[7] != b[7] || t[8] != b[8] || seqS(t) >= seqS(b) || int(binary.LittleEndian.Uint16(t[5:])) != len(t)-9 {
			return
		}
		v.tail = t
	}
	if (v.tail != nil || v.ack != nil) && !nativeGameDatagram(b) {
		return
	}
	return v, true
}
func fightSmall(b []byte) bool { _, ok := decodeFightS(b); return ok }
func fightNeighbours(a, b []byte) bool {
	x, xok := decodeFightS(a)
	y, yok := decodeFightS(b)
	if !xok || !yok || x.first[7] != y.first[7] || x.first[8] != y.first[8] || uint64(seqS(x.first))+1 != uint64(seqS(y.first)) {
		return false
	}
	if (x.ack == nil) != (y.ack == nil) || x.ack != nil && !ackNeighbours(x.ack, y.ack) {
		return false
	}
	return y.tail == nil || seqS(x.first) != seqS(y.tail) && (x.tail == nil || seqS(x.tail) != seqS(y.tail))
}
