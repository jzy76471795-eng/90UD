// Package partypayload preserves opaque native UDP datagrams on a selected
// direct A/B party route. It does not choose paths or acknowledge game data.
package partypayload

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sync"
	"time"
)

const (
	MaxNative = maxNative
	MinMTU    = 512
	MaxMTU    = 1400
)

var (
	ErrConfig       = errors.New("invalid direct party payload configuration")
	ErrClosed       = errors.New("direct party payload route is closed")
	ErrDatagramSize = errors.New("invalid native UDP datagram size")
	ErrInvalidFrame = errors.New("invalid direct party UDP frame")
)

// Route is installed by the authenticated control plane. The other edge uses
// the same scope, epoch and revision with Local and Peer reversed.
type Route struct {
	Local, Peer            uint32
	Scope, Epoch, Revision uint64
}

// Pair is a single activation of a direct route. Create it once per issued
// incarnation. Do not reuse the same secret and route after resetting the
// sender sequence. Reconnection needs a newly granted revision or secret.
type Pair struct {
	mu      sync.RWMutex
	route   Route
	mtu     int
	send    *Codec
	receive *Codec
}

// New creates a codec for each direction using the independently provisioned
// pair secret. MTU is the agreed maximum size of the UDP payload on the wire.
func New(secret [32]byte, route Route, mtu int) (*Pair, error) {
	if route.Local == 0 || route.Peer == 0 || route.Local == route.Peer ||
		route.Scope == 0 || route.Epoch == 0 || route.Revision == 0 ||
		secret == [32]byte{} || mtu < MinMTU || mtu > MaxMTU {
		return nil, ErrConfig
	}
	return &Pair{
		route: route, mtu: mtu,
		send:    directionCodec(secret, route, route.Local, route.Peer, mtu),
		receive: directionCodec(secret, route, route.Peer, route.Local, mtu),
	}, nil
}

func directionCodec(secret [32]byte, route Route, sender, recipient uint32, mtu int) *Codec {
	// Fixed-width context prevents ambiguities. Direction and selected wire
	// size do not share a key even if the control plane rotates only revision.
	var context [34]byte
	binary.BigEndian.PutUint64(context[0:8], route.Scope)
	binary.BigEndian.PutUint64(context[8:16], route.Epoch)
	binary.BigEndian.PutUint64(context[16:24], route.Revision)
	binary.BigEndian.PutUint32(context[24:28], sender)
	binary.BigEndian.PutUint32(context[28:32], recipient)
	binary.BigEndian.PutUint16(context[32:34], uint16(mtu))
	mac := hmac.New(sha256.New, secret[:])
	mac.Write([]byte("90US/direct-party-payload/seed/v1"))
	mac.Write(context[:])
	seed := mac.Sum(nil)
	codec := newCodec(seed, "90US/direct-party-payload/wire/v1", route.Scope, route.Revision,
		mtu, &Budget{limit: 8 * MaxNative})
	codec.fixedKey = codec.key(Header{Scope: route.Scope, Epoch: route.Epoch})
	clear(seed)
	codec.secret = nil
	return codec
}

// Encode builds the transport frames for one original datagram. A writer
// sends the returned frames on one selected path and does not add an ACK.
func (p *Pair) Encode(native []byte) ([][]byte, error) {
	return p.encode(native, 1, false)
}

// EncodeMedia uses an authenticated, distinct kind on the SAME sequence space.
// Only for peers that negotiated bundle-v1 on this route incarnation.
func (p *Pair) EncodeMedia(data []byte) ([][]byte, error) { return p.encode(data, 2, false) }

// EncodeCompact is restricted to negotiated compact-v1 pairs. Raw and media
// share the original sequence space, authentication and fragmentation bounds.
func (p *Pair) EncodeCompact(data []byte, media bool) ([][]byte, error) {
	kind := uint8(1)
	if media {
		kind = 2
	}
	return p.encode(data, kind, true)
}
func (p *Pair) encode(native []byte, kind uint8, compact bool) ([][]byte, error) {
	if len(native) == 0 || len(native) > MaxNative {
		return nil, ErrDatagramSize
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.send == nil {
		return nil, ErrClosed
	}
	r := p.route
	return p.send.encodeTransport(r.Local, r.Peer, r.Scope, r.Epoch, native, kind, compact)
}

// Decode returns nil, nil for an authenticated incomplete datagram. Non-nil
// data is returned exactly once by this Pair. now is the receiver's clock.
func (p *Pair) Decode(frame []byte, now time.Time) ([]byte, error) {
	data, _, err := p.decode(frame, now, false, false)
	return data, err
}

// DecodeMedia returns a complete authenticated datagram and its framing.
// A legacy Decode never accepts media frames.
func (p *Pair) DecodeMedia(frame []byte, now time.Time) ([]byte, bool, error) {
	return p.decode(frame, now, true, false)
}

func (p *Pair) DecodeCompact(frame []byte, now time.Time) ([]byte, bool, error) {
	return p.decode(frame, now, true, true)
}
func (p *Pair) decode(frame []byte, now time.Time, media, compact bool) ([]byte, bool, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.receive == nil {
		return nil, false, ErrClosed
	}
	if len(frame) < compactUDPHeaderSize+tagSize+1 || len(frame) > p.mtu || (frame[4] != 2 && (!compact || frame[4] != 3)) || now.IsZero() {
		return nil, false, ErrInvalidFrame
	}
	r := p.route
	header, payload, err := p.receive.decodeTransport(frame, now, compact, func(h Header) bool {
		return (h.Kind == 1 || media && h.Kind == 2) && h.Source == r.Peer && h.Target == r.Local &&
			h.Scope == r.Scope && h.Epoch == r.Epoch
	})
	if err != nil {
		return nil, false, ErrInvalidFrame
	}
	return payload, payload != nil && header.Kind == 2, nil
}

// Close invalidates this route, discards in-progress reassembly and rejects
// further encoding or decoding. The caller also fences any pending socket I/O.
func (p *Pair) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.receive != nil {
		p.receive.clear()
	}
	p.receive = nil
	p.send = nil
}
