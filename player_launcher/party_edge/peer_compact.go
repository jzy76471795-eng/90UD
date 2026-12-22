package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
)

// compact-v1 adds no cross-packet dictionary, ACK suppression or inference
// about room changes. Every incoming native datagram is encoded independently.
const (
	peerCompactHeader       = "X-Relay-Peer-Codec"
	peerCompactProfile      = "compact-v1"
	compactRepeatToken byte = 3
	compactEscapeToken byte = 4
	compactTag              = "\xffPC1"
	compactWSSMax           = 4096
)

const compactDeltaToken byte = 5
const compactNativeHeader = 9

// This shape check is only a compression hint. Keep the first entire row,
// then losslessly transpose the remaining byte differences by column. No
// field has a semantic default. Changes, counters, repeats and ordering are
// restored even if a non-event datagram happens to share this shape.
func compactShape(src []byte) (width, rows int) {
	if len(src) < packetDeflateMinimum || len(src) >= maxNative || int(binary.LittleEndian.Uint16(src[5:])) != len(src)-compactNativeHeader {
		return 0, 0
	}
	width = int(binary.LittleEndian.Uint16(src[compactNativeHeader:])) + 2
	if width < 8 || width > 128 || (len(src)-compactNativeHeader)%width != 0 {
		return 0, 0
	}
	rows = (len(src) - compactNativeHeader) / width
	if rows < 4 || rows > 256 {
		return 0, 0
	}
	return width, rows
}
func compactDeltas(src []byte) []byte {
	width, rows := compactShape(src)
	if width == 0 {
		return nil
	}
	for i := compactNativeHeader + width; i < len(src); i += width {
		if int(binary.LittleEndian.Uint16(src[i:]))+2 != width {
			return nil
		}
	}
	start := compactNativeHeader + width
	data := make([]byte, len(src))
	copy(data, src[:start])
	for row := 1; row < rows; row++ {
		for col := 0; col < width; col++ {
			i := compactNativeHeader + row*width + col
			data[start+col*(rows-1)+row-1] = src[i] - src[i-width]
		}
	}
	return packWSSToken(data, compactDeltaToken)
}
func expandCompactDeltas(src []byte) ([]byte, error) {
	data, err := unpackWSSToken(src, compactDeltaToken)
	if err != nil {
		return nil, errWire
	}
	width, rows := compactShape(data)
	if width == 0 {
		return nil, errWire
	}
	start := compactNativeHeader + width
	out := make([]byte, len(data))
	copy(out, data[:start])
	for row := 1; row < rows; row++ {
		for col := 0; col < width; col++ {
			i := compactNativeHeader + row*width + col
			out[i] = out[i-width] + data[start+col*(rows-1)+row-1]
		}
		if int(binary.LittleEndian.Uint16(out[compactNativeHeader+row*width:]))+2 != width {
			return nil, errWire
		}
	}
	return out, nil
}

// Only a negotiated pair reserves this bounded binary range. A colliding
// original datagram has an unambiguous M text escape that fits in MaxNative.
// Larger originals (including 8192) are never tagged or escaped.
func compactTagged(data []byte) bool {
	return len(data) >= len(compactTag) && len(data) <= compactWSSMax && string(data[:len(compactTag)]) == compactTag
}
func escapeCompact(data []byte) []byte {
	return peerMediaFrame(partyWireDirectWSS, append([]byte{compactEscapeToken}, data...))
}

// Token 3: original size, literal prefix, suffix and period sizes,
// then literal prefix, one repeating block, and literal suffix.
// Search bounded offsets for repeated state with changing edge bytes. No
// field structure is assumed. Every literal, event and partial tail survives.
func compactRuns(src []byte) []byte {
	n := len(src)
	if n < 24 || n >= maxNative {
		return nil
	}
	var best []byte
	for _, prefix := range [...]int{0, 8, 16, 24, 32, 48, 64} {
		if prefix+24 > n {
			break
		}
		end := min(n, prefix+255+16)
		idx := bytes.Index(src[prefix+1:end], src[prefix:prefix+16])
		if idx < 0 {
			continue
		}
		period := idx + 1
		if 2*period > n-prefix || len(best) > 0 && prefix+period+6 >= len(best) {
			continue
		}
		// Require the repeating region to continue to within 64 bytes of
		// the end. Save the remaining bytes from the first mismatch on.
		left, right := src[prefix:n-period], src[prefix+period:]
		from := max(0, len(left)-64)
		if !bytes.Equal(left[:from], right[:from]) {
			continue
		}
		for from < len(left) && left[from] == right[from] {
			from++
		}
		suffix := len(left) - from
		size := 6 + prefix + period + suffix
		if n-prefix-suffix < 2*period || size+packetDeflateSaving > n || len(best) > 0 && size >= len(best) {
			continue
		}
		best = make([]byte, size)
		best[0] = compactRepeatToken
		binary.BigEndian.PutUint16(best[1:], uint16(n))
		best[3], best[4], best[5] = byte(prefix), byte(suffix), byte(period)
		copy(best[6:], src[:prefix+period])
		copy(best[size-suffix:], src[n-suffix:])
		if size <= 12 {
			break
		}
	}
	return best
}

func expandCompactRuns(src []byte) ([]byte, error) {
	if len(src) < 7 || src[0] != compactRepeatToken {
		return nil, errWire
	}
	n := int(binary.BigEndian.Uint16(src[1:]))
	prefix, suffix := int(src[3]), int(src[4])
	period := int(src[5])
	if n < 24 || n >= maxNative || prefix > 64 || suffix > 64 || period < 1 || len(src) != 6+prefix+suffix+period || n-prefix-suffix < 2*period || len(src)+packetDeflateSaving > n {
		return nil, errWire
	}
	out := make([]byte, n)
	copy(out, src[6:6+prefix+period])
	// Each copy at most doubles the region that has already been filled.
	for i := prefix + period; i < n-suffix; {
		i += copy(out[i:n-suffix], out[prefix:i])
	}
	copy(out[n-suffix:], src[len(src)-suffix:])
	return out, nil
}

func packPeerCompact(mode partyWireMode, data []byte) []byte {
	if len(data) < 24 || len(data) >= maxNative {
		return nil
	}
	body := compactRuns(data)
	if delta := compactDeltas(data); delta != nil && (body == nil || len(delta) < len(body)) {
		body = delta
	}
	// A strong first-pass result already saves at least 90% of the
	// datagram. Skip a second independent DEFLATE pass on the hot path.
	if len(data) >= packetDeflateMinimum && (body == nil || len(body)*10 > len(data)) {
		packed := packPeerSingle(partyWireDirectUDP, data)
		if packed != nil && (body == nil || len(packed) < len(body)) {
			body = packed
		}
	}
	if body == nil || mode == partyWireDirectUDP {
		return body
	}
	if len(body)+len(compactTag) <= compactWSSMax && len(body)+len(compactTag)+packetDeflateSaving <= len(data) {
		return append([]byte(compactTag), body...)
	}
	if 1+base64.RawStdEncoding.EncodedLen(len(body))+packetDeflateSaving <= len(data) {
		return peerMediaFrame(partyWireDirectWSS, body)
	}
	return nil
}

func unpackPeerCompact(mode partyWireMode, body []byte) (a, b []byte, err error) {
	if len(body) < 2 || len(body) > maxNative {
		return nil, nil, errWire
	}
	if mode == partyWireDirectWSS {
		if compactTagged(body) {
			body = body[len(compactTag):]
			if len(body) < 2 || body[0] != compactRepeatToken && body[0] != packetDeflateToken && body[0] != compactDeltaToken {
				return nil, nil, errWire
			}
		} else {
			if body[0] != 'M' {
				return nil, nil, errWire
			}
			decoded, err := base64.RawStdEncoding.Strict().AppendDecode(nil, body[1:])
			if err != nil || len(decoded) < 2 || 1+base64.RawStdEncoding.EncodedLen(len(decoded)) != len(body) {
				return nil, nil, errWire
			}
			body = decoded
			if body[0] == compactEscapeToken {
				if !compactTagged(body[1:]) {
					return nil, nil, errWire
				}
				return body[1:], nil, nil
			}
		}
	} else if mode != partyWireDirectUDP {
		return nil, nil, errWire
	}
	if body[0] == compactDeltaToken {
		a, err = expandCompactDeltas(body)
		return a, nil, err
	}
	if body[0] == compactRepeatToken {
		a, err = expandCompactRuns(body)
		return a, nil, err
	}
	return unpackPeerMedia(partyWireDirectUDP, body)
}
