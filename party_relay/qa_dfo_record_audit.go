package main

import "encoding/binary"

const (
	nativeAck      = 0
	nativeReliable = 1
	nativeDirect   = 2
	nativeFragment = 8
)

type nativeRecordTotals struct {
	Count                          [9]uint64
	Bytes                          [9]uint64
	reliableChildren               uint64
	reliableBodiesWithChildLengths uint64
}

func nativeChildren(body []byte) (uint64, bool) {
	var count uint64
	for len(body) != 0 {
		if len(body) < 2 {
			return 0, false
		}
		size := int(binary.LittleEndian.Uint16(body))
		if size == 0 || size > len(body)-2 {
			return 0, false
		}
		body = body[2+size:]
		count++
	}
	return count, count != 0
}

// Only count slices whose header lengths consume the whole original datagram.
func countNativeRecords(data []byte) (nativeRecordTotals, bool) {
	var totals nativeRecordTotals
	if len(data) == 0 {
		return totals, false
	}
	for len(data) != 0 {
		kind := data[0]
		var size int
		switch kind {
		case nativeAck:
			if len(data) < 8 || data[1] > 9 {
				return nativeRecordTotals{}, false
			}
			size = 8 + int(data[6])/8
		case nativeReliable, nativeDirect:
			if len(data) < 9 || data[7] > 9 {
				return nativeRecordTotals{}, false
			}
			bodySize := int(binary.LittleEndian.Uint16(data[5:]))
			if bodySize == 0 || bodySize > len(data)-9 {
				return nativeRecordTotals{}, false
			}
			size = 9 + bodySize
			if kind == nativeReliable {
				if children, ok := nativeChildren(data[9:size]); ok {
					totals.reliableChildren += children
					totals.reliableBodiesWithChildLengths++
				}
			}
		case nativeFragment:
			if len(data) < 15 || data[7] > 9 || data[9] == 0 || data[10] >= data[9] {
				return nativeRecordTotals{}, false
			}
			fullSize := int(binary.LittleEndian.Uint16(data[5:]))
			offset := int(binary.LittleEndian.Uint16(data[11:]))
			bodySize := int(binary.LittleEndian.Uint16(data[13:]))
			if bodySize == 0 || bodySize > len(data)-15 || offset+bodySize > fullSize {
				return nativeRecordTotals{}, false
			}
			size = 15 + bodySize
		default:
			return nativeRecordTotals{}, false
		}
		if size > len(data) {
			return nativeRecordTotals{}, false
		}
		totals.Count[kind]++
		totals.Bytes[kind] += uint64(size)
		data = data[size:]
	}
	return totals, true
}

func (a *payloadAudit) countGameNative(p Packet) {
	group := &a.gameNative[0]
	if len(p.Data) > 256 {
		group = &a.gameNative[1]
	}
	totals, ok := countNativeRecords(p.Data)
	if !ok {
		group.unknown++
		group.unknownBytes += uint64(len(p.Data))
		return
	}
	group.parsed++
	for kind := range totals.Count {
		group.Count[kind] += totals.Count[kind]
		group.Bytes[kind] += totals.Bytes[kind]
	}
	group.reliableChildren += totals.reliableChildren
	group.reliableBodiesWithChildLengths += totals.reliableBodiesWithChildLengths
}

type nativeAuditGroup struct {
	nativeRecordTotals
	parsed, unknown, unknownBytes uint64
}
