package main

import (
	"encoding/base64"
	"encoding/binary"
	"time"
)

const wssScopedProfile = "bundle-phase-v2"
const wssScopedTwin byte = 12

func (e *edgeClient) wssPhaseLive(n *edgeRoute, phase uint64, now time.Time) bool {
	return n != nil && e.roomPack && phase != 0 && phase != 1<<63 && (phase>>63 == 0 || e.combatPack) &&
		n.batchPhase == phase && now.Before(n.batchUntil) && n.cutGate == nil && n.handoff == nil
}

// A recognized frame with phase zero is invalid. Never inspect the first byte
// of an opaque native binary frame as if it were a text media envelope.
func decodeWSSTwin(data []byte) (a, b []byte, phase uint64, recognized bool) {
	if len(data) != 35 || data[0] != 'M' {
		return
	}
	raw, err := base64.RawStdEncoding.Strict().AppendDecode(nil, data[1:])
	if err != nil || len(raw) != 25 || raw[0] != wssScopedTwin {
		return
	}
	phase = binary.BigEndian.Uint64(raw[1:9])
	a, b = raw[9:17:17], raw[17:25:25]
	if phase == 1<<63 || phase>>63 == 1 && (!plainAck(a) || !plainAck(b) || a[1] != b[1] || !ackNeighbours(a, b)) {
		return nil, nil, 0, true
	}
	return a, b, phase, true
}
