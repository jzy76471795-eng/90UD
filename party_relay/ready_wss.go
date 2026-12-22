package main

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"time"
)

// The envelope is only a WSS representation of two consecutive complete
// managed RLV2 frames. Both original authentication tags and payloads survive.
// Nothing here infers rooms, native opcodes, acknowledgments or redundancy.
const readyWSSHeader = "X-Relay-Ready-Pair"
const readyWSSProfile = "wss-v1"
const readyMagic = "RWP1"
const readyPrefix = 7
const readyMax = 256
const readyWireMax = readyPrefix + managedHeaderSize + 2*(readyMax+tagSize)

func readyNegotiated(managed bool, headers http.Header) bool {
	return managed && len(headers.Values(readyWSSHeader)) == 1 && headers.Get(readyWSSHeader) == readyWSSProfile
}

func readySingle(raw []byte) (Header, bool) {
	h, err := parseHeader(raw)
	return h, err == nil && h.Kind == 1 && h.PairRevision != 0 && !h.PackedUDP && h.Session != 0 &&
		h.Source != 0 && h.Target != 0 && h.Source != h.Target && h.Scope != 0 && h.Epoch != 0 &&
		h.Count == 1 && h.Offset == 0 && h.Index == 0 && h.Sequence != 0 && h.Sequence == h.Datagram &&
		h.Length > 0 && h.Total == uint32(h.Length) && h.Total <= readyMax
}

func readyNext(h Header, n int, version byte) []byte {
	if n < 1 || n > readyMax || h.Sequence == ^uint64(0) ||
		(version != managedHeaderVersion && version != orderedWSSHeaderVersion) {
		return nil
	}
	h.Sequence++
	h.Datagram = h.Sequence
	h.Total = uint32(n)
	h.Length = uint16(n)
	h.Ordered = version == orderedWSSHeaderVersion
	return h.bytes()
}

func readyJoin(a, b []byte, mtu int) []byte {
	h, ok := readySingle(a)
	if !ok {
		return nil
	}
	if _, ok = readySingle(b); !ok {
		return nil
	}
	size := readyPrefix + len(a) + len(b) - managedHeaderSize
	if size > mtu || size > readyWireMax ||
		!bytes.Equal(readyNext(h, len(b)-managedHeaderSize-tagSize, b[4]), b[:managedHeaderSize]) {
		return nil
	}
	out := make([]byte, 0, size)
	out = append(out, readyMagic...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(a)))
	out = append(out, b[4])
	out = append(out, a...)
	return append(out, b[managedHeaderSize:]...)
}

// Deliver separately through the unchanged frame decoder, route check, replay
// window and byte/packet quotas. A parser result alone is never a native frame.
func readyRead(wire []byte, enabled bool, mtu int, deliver func([]byte, int) error) error {
	if len(wire) < 4 || string(wire[:4]) != readyMagic {
		return deliver(wire, len(wire))
	}
	if !enabled || len(wire) < readyPrefix || len(wire) > mtu || len(wire) > readyWireMax {
		return errWire
	}
	end := readyPrefix + int(binary.BigEndian.Uint16(wire[4:]))
	if end >= len(wire)-tagSize {
		return errWire
	}
	a := wire[readyPrefix:end:end]
	h, ok := readySingle(a)
	if !ok {
		return errWire
	}
	head := readyNext(h, len(wire)-end-tagSize, wire[6])
	if head == nil {
		return errWire
	}
	b := append(head, wire[end:]...)
	if err := deliver(a, len(a)); err != nil {
		return err
	}
	return deliver(b, len(wire)-len(a))
}

// Caller owns a validated managed WSS route read fence through the write.
// Peek at the FIFO head once, never wait for a mate or bypass a boundary.
// The second packet shares exactly the same authority inputs as the first.
func (q *Queue) readyPop(p Packet, mtu int, rate *Rate, now time.Time) (Packet, bool) {
	if p.UDP || p.H.Kind != 1 || p.H.PairRevision == 0 || len(p.Data) < 1 || len(p.Data) > readyMax ||
		now.Sub(p.At) >= 100*time.Millisecond || !q.mu.TryLock() {
		return Packet{}, false
	}
	defer q.mu.Unlock()
	if q.closed || len(q.items) == 0 {
		return Packet{}, false
	}
	x := q.items[0]
	if x.UDP || x.H.Kind != 1 || len(x.Data) < 1 || len(x.Data) > readyMax ||
		now.Sub(x.At) >= 100*time.Millisecond || x.H.Source != p.H.Source || x.H.Target != p.H.Target ||
		x.H.Scope != p.H.Scope || x.H.Epoch != p.H.Epoch || x.H.PairRevision != p.H.PairRevision ||
		readyPrefix+managedHeaderSize+2*tagSize+len(p.Data)+len(x.Data) > mtu {
		return Packet{}, false
	}
	if rate != nil {
		trial := *rate
		if !trial.allow(len(x.Data), now) {
			return Packet{}, false
		}
		*rate = trial
	}
	q.items[0] = Packet{}
	q.items = q.items[1:]
	q.bytes -= len(x.Data)
	if q.budget != nil {
		q.budget.bytes.Add(-int64(len(x.Data)))
	}
	return x, true
}

// Never retry after a write was attempted. A pre-write encoding mismatch
// retains both exact encoded messages, in FIFO order, on the original WSS.
func readyWrite(a []byte, b [][]byte, encodeErr error, mtu int, write func([]byte) error) (sent int, err error) {
	if encodeErr == nil && len(b) == 1 {
		if pair := readyJoin(a, b[0], mtu); pair != nil {
			if err = write(pair); err != nil {
				return 0, err
			}
			return 2, nil
		}
	}
	if err = write(a); err != nil {
		return 0, err
	}
	if encodeErr != nil {
		return 1, encodeErr
	}
	if len(b) == 0 {
		return 1, errWire
	}
	for _, frame := range b {
		if err = write(frame); err != nil {
			return 1, err
		}
	}
	return 2, nil
}
