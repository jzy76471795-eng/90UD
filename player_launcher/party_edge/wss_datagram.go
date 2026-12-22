package main

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"io"
	"net/http"
	"sync"
)

// An optional hop-local encoding of ONE authenticated managed-WSS datagram.
// Ordered v7 reference streams begin with 0 or 1. Token 2 is disjoint and is
// sent only after negotiating both ordered v7 and this exact extension.
// Never carry DEFLATE state across datagrams, routes or room changes.
const packetDeflateHeader = "X-Relay-Packet-Deflate"
const packetDeflateProfile = "single-v1"
const packetDeflateToken = byte(2)
const packetDeflateMinimum = 192
const packetDeflateSaving = 16

func packetDeflateNegotiated(ordered bool, h http.Header) bool {
	values := h.Values(packetDeflateHeader)
	return ordered && len(values) == 1 && values[0] == packetDeflateProfile
}

var packetWriters = sync.Pool{New: func() any {
	writer, err := flate.NewWriter(io.Discard, flate.BestSpeed)
	if err != nil {
		panic(err)
	}
	return writer
}}

// A second, bounded pass for small, already-compressible datagrams only.
// Keep the same single-v1 token and length. No cross-packet dictionary,
// additional negotiation, buffering of events or dependence on delivery order.
const packetRefineMax = 1536

type packetRefiner struct {
	buf    bytes.Buffer
	writer *flate.Writer
}

var packetRefiners = sync.Pool{New: func() any {
	r := new(packetRefiner)
	w, err := flate.NewWriter(&r.buf, flate.DefaultCompression)
	if err != nil {
		panic(err)
	}
	r.writer = w
	return r
}}

func refinePackedPacket(src, fast []byte) []byte {
	// Avoid a second pass for nearly opaque data and tiny compressed frames.
	if len(src) > packetRefineMax || len(fast) < 64 || len(fast)*10 > len(src)*9 {
		return fast
	}
	return refinePackedBody(src, fast)
}

// No state is carried between calls. A pass can only shorten an already
// valid single-v1 body. Callers own the packet-size and CPU budgets.
func refinePackedBody(src, fast []byte) []byte {
	r := packetRefiners.Get().(*packetRefiner)
	r.buf.Reset()
	r.writer.Reset(&r.buf)
	_, writeErr := r.writer.Write(src)
	closeErr := r.writer.Close()
	if writeErr == nil && closeErr == nil && r.buf.Len()+3 < len(fast) {
		fast = fast[:r.buf.Len()+3]
		copy(fast[3:], r.buf.Bytes())
	}
	packetRefiners.Put(r)
	return fast
}

// Reader scratch space is relatively large compared with a native packet.
// Reset without a dictionary and detach all inputs before reusing it.
type packetReader struct {
	input  bytes.Reader
	stream io.ReadCloser
}

var packetReaders = sync.Pool{New: func() any {
	r := new(packetReader)
	r.stream = flate.NewReader(&r.input)
	return r
}}

// Returning nil preserves the exact existing v4 frame and dictionary logic.
func packWSSPacket(src []byte) []byte {
	return packWSSToken(src, packetDeflateToken)
}

func packWSSToken(src []byte, token byte) []byte {
	if len(src) < packetDeflateMinimum || len(src) > maxNative {
		return nil
	}
	var buf bytes.Buffer
	buf.Grow(len(src) + 32)
	buf.WriteByte(token)
	buf.Write(binary.BigEndian.AppendUint16(nil, uint16(len(src))))
	writer := packetWriters.Get().(*flate.Writer)
	writer.Reset(&buf)
	_, writeErr := writer.Write(src)
	closeErr := writer.Close()
	writer.Reset(io.Discard)
	packetWriters.Put(writer)
	if writeErr != nil || closeErr != nil || buf.Len()+packetDeflateSaving > len(src) {
		return nil
	}
	return refinePackedPacket(src, buf.Bytes())
}

func unpackWSSPacket(src []byte) ([]byte, error) {
	return unpackWSSToken(src, packetDeflateToken)
}

func unpackWSSToken(src []byte, token byte) ([]byte, error) {
	if len(src) < 4 || src[0] != token {
		return nil, errWire
	}
	want := int(binary.BigEndian.Uint16(src[1:]))
	if want < packetDeflateMinimum || want > maxNative || want < len(src)+packetDeflateSaving {
		return nil, errWire
	}
	// bytes.Reader provides ReadByte, so DEFLATE cannot consume a trailing
	// record. The extra byte distinguishes a valid EOF from a truncated cap.
	r := packetReaders.Get().(*packetReader)
	r.input.Reset(src[3:])
	if r.stream.(flate.Resetter).Reset(&r.input, nil) != nil {
		return nil, errWire
	}
	out, err := io.ReadAll(io.LimitReader(r.stream, int64(want)+1))
	closeErr := r.stream.Close()
	if err != nil || closeErr != nil || len(out) != want || r.input.Len() != 0 {
		return nil, errWire
	}
	r.input.Reset(nil)
	packetReaders.Put(r)
	return out, nil
}
