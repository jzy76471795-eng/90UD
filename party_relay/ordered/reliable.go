package ordered

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"sync"
)

const Header = "X-Relay-Ordered-Reliable"
const Profile = "record-v1"

type Mode uint8

const (
	Original Mode = iota
	Anchor
	Reference
)

const maxDatagram = 8192
const maxRows = 128
const maxAnchors = 64
const maxCacheBytes = 64 * 1024
const referenceSize = 11
const minRecordBytes = 64 // Do not invite a receipt for tiny records.

var ErrReference = errors.New("invalid or unavailable ordered reliable reference")

type Route struct {
	Source, Target         uint32
	Scope, Epoch, Revision uint64
}

type record struct {
	raw      []byte
	sequence uint32
	slot     uint8
	eligible bool
}

func childLengths(body []byte) bool {
	n := 0
	for len(body) != 0 {
		if len(body) < 2 {
			return false
		}
		size := int(binary.LittleEndian.Uint16(body))
		if size < 7 || size > len(body)-2 {
			return false
		}
		body = body[2+size:]
		n++
	}
	return n != 0
}

func records(data []byte) ([]record, bool) {
	if len(data) == 0 || len(data) > maxDatagram {
		return nil, false
	}
	rows := make([]record, 0, 4)
	for len(data) != 0 {
		if len(rows) >= maxRows {
			return nil, false
		}
		n, row := 0, record{}
		switch data[0] {
		case 0:
			if len(data) < 8 || data[1] > 9 || data[6] > 245 ||
				binary.LittleEndian.Uint32(data[2:]) > math.MaxUint32-uint32(data[6]) {
				return nil, false
			}
			n = 8 + int(data[6])/8
		case 1, 2:
			if len(data) < 9 || data[7] > 9 {
				return nil, false
			}
			size := int(binary.LittleEndian.Uint16(data[5:]))
			if size == 0 || size > len(data)-9 {
				return nil, false
			}
			n = size + 9
			row.slot = data[7]
			row.sequence = binary.LittleEndian.Uint32(data[1:])
			row.eligible = data[0] == 1 && n >= minRecordBytes && childLengths(data[9:n])
		case 8:
			if len(data) < 15 || data[7] > 9 || data[9] == 0 || data[10] >= data[9] {
				return nil, false
			}
			total := int(binary.LittleEndian.Uint16(data[5:]))
			offset := int(binary.LittleEndian.Uint16(data[11:]))
			part := int(binary.LittleEndian.Uint16(data[13:]))
			if part == 0 || part > len(data)-15 || offset+part > total {
				return nil, false
			}
			n = 15 + part
		default:
			return nil, false
		}
		if n > len(data) {
			return nil, false
		}
		row.raw = data[:n]
		rows = append(rows, row)
		data = data[n:]
	}
	return rows, true
}

type anchorRecord struct {
	index uint16
	record
}

type anchor struct {
	id       uint64
	route    Route
	records  []anchorRecord
	bytes    int
	received bool
}

type cache struct {
	anchors []anchor
	bytes   int
	last    uint64
}

func (c *cache) remember(route Route, id uint64, rows []record) bool {
	if id <= c.last {
		return false
	}
	known := anchor{id: id, route: route}
	for i, row := range rows {
		if row.eligible {
			row.raw = append([]byte(nil), row.raw...)
			known.records = append(known.records, anchorRecord{index: uint16(i), record: row})
			known.bytes += len(row.raw)
		}
	}
	if known.bytes == 0 {
		return false
	}
	for len(c.anchors) >= maxAnchors || c.bytes+known.bytes > maxCacheBytes {
		c.bytes -= c.anchors[0].bytes
		c.anchors[0] = anchor{}
		c.anchors = c.anchors[1:]
	}
	c.anchors = append(c.anchors, known)
	c.bytes += known.bytes
	c.last = id
	return true
}

type Sender struct {
	mu       sync.Mutex
	cache    cache
	disabled bool
}

func (s *Sender) reference(route Route, wanted record) (uint64, uint16, bool) {
	var id uint64
	var index uint16
	for _, item := range s.cache.anchors {
		if item.route != route {
			continue
		}
		for _, row := range item.records {
			if row.slot == wanted.slot && row.sequence == wanted.sequence {
				if !bytes.Equal(row.raw, wanted.raw) {
					return 0, 0, false
				}
				if item.received {
					id, index = item.id, row.index
				}
			}
		}
	}
	return id, index, id != 0
}

func (s *Sender) Encode(route Route, original []byte) ([]byte, Mode) {
	rows, ok := records(original)
	if !ok {
		return original, Original
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.disabled {
		return original, Original
	}
	var capable, squeezed bool
	type reference struct {
		id    uint64
		index uint16
	}
	var refs [maxRows]reference
	size := 0
	for i, row := range rows {
		capable = capable || row.eligible
		if row.eligible {
			id, index, ok := s.reference(route, row)
			if ok {
				refs[i] = reference{id, index}
				squeezed = true
				size += referenceSize
				continue
			}
		}
		// record-v1's literal token carries bytes, not a single parsed row.
		// Concatenate consecutive unreferenced bytes in their original order.
		if i == 0 || refs[i-1].id != 0 {
			size += 3
		}
		size += len(row.raw)
	}
	if squeezed && size+16 <= len(original) {
		packet := make([]byte, 0, size)
		lengthOffset := -1
		for i, row := range rows {
			if ref := refs[i]; ref.id != 0 {
				packet = binary.BigEndian.AppendUint64(append(packet, 1), ref.id)
				packet = binary.BigEndian.AppendUint16(packet, ref.index)
				lengthOffset = -1
			} else {
				if lengthOffset < 0 {
					lengthOffset = len(packet) + 1
					packet = append(packet, 0, 0, 0)
				}
				packet = append(packet, row.raw...)
				binary.BigEndian.PutUint16(packet[lengthOffset:], uint16(len(packet)-lengthOffset-2))
			}
		}
		return packet, Reference
	}
	if capable {
		return original, Anchor
	}
	return original, Original
}

// Track is called before the ordered write. No anchor may be referenced until
// the peer confirms the authenticated datagram reached its receive dictionary.
func (s *Sender) Track(route Route, id uint64, packet []byte) bool {
	rows, ok := records(packet)
	if !ok {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.disabled && s.cache.remember(route, id, rows)
}

func (s *Sender) Receipt(id uint64, reset bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if reset {
		s.disabled = true
		s.cache = cache{}
		return
	}
	for i := range s.cache.anchors {
		if s.cache.anchors[i].id == id {
			s.cache.anchors[i].received = true
			return
		}
	}
}

type Receiver struct{ cache cache }

// Decode is called only on complete authenticated datagrams received by the
// single ordered WSS reader, after checking the current media route.
func (r *Receiver) Decode(route Route, id uint64, data []byte, mode Mode) ([]byte, bool, error) {
	switch mode {
	case Original:
		return data, false, nil
	case Anchor:
		rows, ok := records(data)
		if !ok || !r.cache.remember(route, id, rows) {
			return nil, false, ErrReference
		}
		return data, true, nil
	case Reference:
		return r.expand(route, id, data)
	default:
		return nil, false, ErrReference
	}
}

func (r *Receiver) anchorRecord(route Route, before uint64, token uint64, index uint16) []byte {
	if token >= before {
		return nil
	}
	for _, item := range r.cache.anchors {
		if item.id == token && item.route == route {
			for _, row := range item.records {
				if row.index == index {
					return row.raw
				}
			}
		}
	}
	return nil
}

func (r *Receiver) expand(route Route, id uint64, data []byte) ([]byte, bool, error) {
	original := make([]byte, 0, len(data))
	compressed := len(data)
	used := false
	for len(data) > 0 {
		var row []byte
		switch data[0] {
		case 0:
			if len(data) < 3 {
				return nil, false, ErrReference
			}
			n := int(binary.BigEndian.Uint16(data[1:]))
			if n == 0 || n > len(data)-3 {
				return nil, false, ErrReference
			}
			row, data = data[3:3+n], data[3+n:]
		case 1:
			if len(data) < referenceSize {
				return nil, false, ErrReference
			}
			row = r.anchorRecord(route, id, binary.BigEndian.Uint64(data[1:]), binary.BigEndian.Uint16(data[9:]))
			data = data[referenceSize:]
			used = true
		default:
			return nil, false, ErrReference
		}
		if len(row) == 0 || len(row)+len(original) > maxDatagram {
			return nil, false, ErrReference
		}
		original = append(original, row...)
	}
	if !used || len(original) < compressed+16 {
		return nil, false, ErrReference
	}
	if _, ok := records(original); !ok {
		return nil, false, ErrReference
	}
	return original, false, nil
}
