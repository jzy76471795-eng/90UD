package main

import (
	"encoding/binary"
	"sync"
	"time"
)

const nativeProgressFreshness = 2 * time.Second

// Local launcher IPC only. Bit i describes exactly Routes[i] from
// the same authenticated exchange. No native or relay wire format changes.
type nativeProgressReport struct {
	Routes uint32 `json:"routes"`
	AgeMS  uint32 `json:"age_ms"`
}

type nativeProgress struct {
	mu             sync.Mutex
	sent, received time.Time
}

func (p *nativeProgress) reset() {
	p.mu.Lock()
	p.sent, p.received = time.Time{}, time.Time{}
	p.mu.Unlock()
}

func (p *nativeProgress) observe(data []byte, outbound bool, now time.Time) {
	if !nativeGameDatagram(data) {
		return
	}
	p.mu.Lock()
	at := &p.received
	if outbound {
		at = &p.sent
	}
	if now.After(*at) {
		*at = now
	}
	p.mu.Unlock()
}

func (p *nativeProgress) age(now time.Time) (uint32, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	sent, received := now.Sub(p.sent), now.Sub(p.received)
	oldest := max(sent, received)
	if p.sent.IsZero() || p.received.IsZero() || sent < 0 || received < 0 || oldest >= nativeProgressFreshness {
		return 0, false
	}
	return uint32((oldest + time.Millisecond - 1) / time.Millisecond), true
}

// Use complete DFO application records only. Native ACKs, handshake, clock
// traffic, raw NAT and transport probes carry no gameplay for this decision.
// Unknown framing fails closed for this observation and still forwards.
func nativeGameDatagram(data []byte) bool {
	hasGame := false
	for len(data) > 0 {
		size := 0
		switch data[0] {
		case 0: // ACK control: 8-byte header followed by acknowledgment bits.
			if len(data) < 8 || data[1] > 9 {
				return false
			}
			size = 8 + int(data[6])/8
		case 1, 2: // Reliable aggregate or one direct application record.
			if len(data) < 9 || data[7] > 9 {
				return false
			}
			size = 9 + int(binary.LittleEndian.Uint16(data[5:7]))
			if size <= 9 || size > len(data) {
				return false
			}
			body := data[9:size]
			if data[0] == 2 {
				valid, game := nativeGameChild(body)
				if !valid {
					return false
				}
				hasGame = hasGame || game
				break
			}
			for len(body) > 0 {
				if len(body) < 2 {
					return false
				}
				n := int(binary.LittleEndian.Uint16(body))
				if n > len(body)-2 {
					return false
				}
				valid, game := nativeGameChild(body[2 : 2+n])
				if !valid {
					return false
				}
				hasGame = hasGame || game
				body = body[2+n:]
			}
		case 8: // Fragment: skip valid framing without counting unassembled data.
			if len(data) < 15 || data[7] > 9 || data[9] == 0 || data[10] >= data[9] {
				return false
			}
			total := int(binary.LittleEndian.Uint16(data[5:7]))
			offset := int(binary.LittleEndian.Uint16(data[11:13]))
			n := int(binary.LittleEndian.Uint16(data[13:15]))
			if n == 0 || offset+n > total {
				return false
			}
			size = 15 + n
		default:
			return false
		}
		if size > len(data) {
			return false
		}
		data = data[size:]
	}
	return hasGame
}

func nativeGameChild(child []byte) (valid, game bool) {
	if len(child) < 7 || child[0] > 2 {
		return false, false
	}
	opcode := binary.LittleEndian.Uint16(child[1:3])
	if opcode > 0xb9 {
		return false, false
	}
	return true, len(child) > 7 && opcode >= 4 && (opcode < 0x27 || opcode > 0x2c)
}
