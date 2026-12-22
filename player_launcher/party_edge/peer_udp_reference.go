package main

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"time"

	partypayload "90us.local/direct-party-payload"
)

const (
	peerUDPReferenceHeader       = "X-Relay-Peer-UDP-Reference"
	peerUDPReferenceProfile      = "confirmed-v1"
	udpHaveToken            byte = 7
	udpRefToken             byte = 8
	udpRefSize                   = 23
	udpRefMin                    = 256
	udpRefWindow                 = 400 * time.Millisecond
	udpRefDistance               = 64
	udpRefUses                   = 8
	udpRefSlots                  = 16
	udpAckSpacing                = 250 * time.Millisecond
	// Receiver pins remain usable for late authenticated references until
	// even the last permitted reference lies outside Pair's reorder window.
	udpPinDistance = udpRefDistance + 1024
)

type udpRefID struct {
	id         uint64
	descriptor uint16
	check      uint32
}

func (k udpRefID) encode(token byte, revision uint64) []byte {
	b := make([]byte, udpRefSize)
	b[0] = token
	binary.BigEndian.PutUint64(b[1:], revision)
	binary.BigEndian.PutUint64(b[9:], k.id)
	binary.BigEndian.PutUint16(b[17:], k.descriptor)
	binary.BigEndian.PutUint32(b[19:], k.check)
	return b
}
func parseUDPRef(b []byte, revision uint64) (udpRefID, error) {
	if len(b) != udpRefSize || (b[0] != udpHaveToken && b[0] != udpRefToken) || binary.BigEndian.Uint64(b[1:]) != revision {
		return udpRefID{}, errWire
	}
	k := udpRefID{binary.BigEndian.Uint64(b[9:]), binary.BigEndian.Uint16(b[17:]), binary.BigEndian.Uint32(b[19:])}
	if k.id == 0 || !udpRefEligible(int(k.descriptor&0x7fff)) {
		return udpRefID{}, errWire
	}
	return k, nil
}
func udpRefEligible(n int) bool { return n >= udpRefMin && n < maxNative }

type udpRefEntry struct {
	key       udpRefID
	data      []byte
	at        time.Time
	confirmed bool
	uses      int
}

func (e *udpRefEntry) store(id uint64, data []byte, media bool, at time.Time) {
	desc := uint16(len(data))
	if media {
		desc |= 1 << 15
	}
	buf := e.data
	if cap(buf) < len(data) {
		buf = make([]byte, len(data))
	} else {
		buf = buf[:len(data)]
	}
	copy(buf, data)
	*e = udpRefEntry{key: udpRefID{id, desc, crc32.ChecksumIEEE(data)}, data: buf, at: at}
}
func (e *udpRefEntry) media() bool { return e.key.descriptor&0x8000 != 0 }
func (e *udpRefEntry) matches(data []byte, media bool) bool {
	return e.key.id != 0 && e.media() == media && bytes.Equal(e.data, data)
}

type udpRefHistory struct {
	entries [udpRefSlots]udpRefEntry
	next    int
}

func (h *udpRefHistory) remember(id uint64, data []byte, media bool, at time.Time) {
	if !udpRefEligible(len(data)) {
		return
	}
	h.entries[h.next].store(id, data, media, at)
	h.next = (h.next + 1) % len(h.entries)
}

// No shared map: the single ordered socket writer owns all sender state,
// the authenticated socket reader owns all receiver state. Feedback is
// optional. Dropping it causes more complete literals, never missing natives.
type udpAckRequest struct {
	udpRefID
	queued time.Time
}
type udpRefFeedback struct {
	send     chan udpAckRequest
	received chan udpRefID
	unsent   chan udpRefID
}

func newUDPFeedback(route partyWireRoute) udpRefFeedback {
	if route.peerUDPReference && route.peerCompact && route.peerMedia && route.mode == partyWireDirectUDP && route.revision != 0 {
		return udpRefFeedback{make(chan udpAckRequest, 1), make(chan udpRefID, 4), make(chan udpRefID, udpRefSlots)}
	}
	return udpRefFeedback{}
}

type udpReferenceTX struct {
	udpRefHistory
	last          uint64
	lastReference bool
}

// Keep confirmed reusable entries in the existing 16 slots during a burst
// of unrelated literals. A confirmation is useful only inside both original
// sequence and age bounds. Skip at most half the table per insertion.
func (tx *udpReferenceTX) storeLiteral(id uint64, data []byte, media bool, at time.Time) {
	if !udpRefEligible(len(data)) {
		return
	}
	for i := 0; i < udpRefSlots/2; i++ {
		e := &tx.entries[tx.next]
		if !e.confirmed || e.uses >= udpRefUses || e.key.id == 0 || id <= e.key.id ||
			id-e.key.id >= udpRefDistance || at.Before(e.at) || at.Sub(e.at) >= udpRefWindow {
			break
		}
		tx.next = (tx.next + 1) % len(tx.entries)
	}
	tx.remember(id, data, media, at)
}

func (tx *udpReferenceTX) feedback(c <-chan udpRefID) {
	for i := 0; i < cap(c); i++ {
		select {
		case ack := <-c:
			for j := range tx.entries {
				entry := &tx.entries[j]
				if entry.key == ack && ack.id != 0 {
					entry.confirmed = true
					break
				}
			}
		default:
			return
		}
	}
}
func (tx *udpReferenceTX) find(data []byte, media bool, at time.Time) *udpRefEntry {
	if !udpRefEligible(len(data)) {
		return nil
	}
	for i := range tx.entries {
		e := &tx.entries[i]
		if e.confirmed && e.uses < udpRefUses && tx.last >= e.key.id && tx.last-e.key.id < udpRefDistance &&
			!at.Before(e.at) && at.Sub(e.at) < udpRefWindow && e.matches(data, media) {
			return e
		}
	}
	return nil
}

// Called only from the established, single socket writer. One native send
// causes exactly one logical data send even when it is an exact retry.
func (tx *udpReferenceTX) write(codec *partypayload.Pair, revision uint64, data []byte, media bool, feedback udpRefFeedback, emit func([][]byte) error) error {
	at := time.Now()
	tx.feedback(feedback.received)
	entry := tx.find(data, media, at)
	if entry != nil {
		data = entry.key.encode(udpRefToken, revision)
		media = true
	}
	frames, id, err := codec.EncodeCompactID(data, media)
	if err != nil {
		return err
	}
	// The codec already consumed these sequence numbers, even if an
	// optional feedback write times out. Never undercount the reference age.
	tx.last = id + uint64(len(frames)-1)
	if err = emit(frames); err != nil {
		return err
	}
	tx.lastReference = entry != nil
	if entry != nil {
		entry.uses++
	} else {
		tx.storeLiteral(id, data, media, at)
	}
	return nil
}

type udpReferenceRX struct {
	udpRefHistory
	pins    [udpRefSlots]udpRefEntry
	nextAck time.Time
}

// Only a feedback message definitively skipped BEFORE socket write can
// release its receiver pin. Never reclaim one on a timeout or lost ACK.
func (fb udpRefFeedback) skip(key udpRefID) {
	select {
	case fb.unsent <- key:
	default:
	}
}
func (rx *udpReferenceRX) drainSkipped(fb udpRefFeedback) {
	for j := 0; j < cap(fb.unsent); j++ {
		select {
		case key := <-fb.unsent:
			for i := range rx.pins {
				p := &rx.pins[i]
				if p.key.id != 0 && p.key == key && p.uses == 0 {
					*p = udpRefEntry{}
					break
				}
			}
		default:
			return
		}
	}
}

// Only acknowledge an eligible literal on its third identical occurrence
// in one second. A pin is installed BEFORE queuing feedback. A full pin
// table or a busy feedback queue leaves the remote sender on literals.
func (rx *udpReferenceRX) observe(id uint64, data []byte, media bool, now time.Time, feedback udpRefFeedback) {
	if !udpRefEligible(len(data)) {
		return
	}
	defer rx.remember(id, data, media, now)
	rx.drainSkipped(feedback)
	if now.Before(rx.nextAck) {
		return
	}
	matches := 0
	for i := range rx.entries {
		e := &rx.entries[i]
		if now.Sub(e.at) < time.Second && e.matches(data, media) {
			matches++
		}
	}
	if matches < 2 {
		return
	}
	var free *udpRefEntry
	for i := range rx.pins {
		pin := &rx.pins[i]
		if pin.matches(data, media) && now.Sub(pin.at) < 2*udpRefWindow {
			return
		}
		if pin.key.id == 0 || id > pin.key.id && id-pin.key.id >= udpPinDistance {
			free = pin
		}
	}
	if free == nil {
		return
	}
	free.store(id, data, media, now)
	select {
	case feedback.send <- udpAckRequest{free.key, now}:
		rx.nextAck = now.Add(udpAckSpacing)
	default:
		*free = udpRefEntry{}
	}
}

// Control and references are disjoint from the existing opaque native kind.
// An accepted reference re-enters normal full media decoding and game-facing
// authorization. No literal ACK is synthesized for a reference.
func (rx *udpReferenceRX) unpack(id, revision uint64, data []byte, media bool, feedback udpRefFeedback) (body []byte, framed, literal bool, err error) {
	if !media || len(data) == 0 || data[0] != udpHaveToken && data[0] != udpRefToken {
		return data, media, true, nil
	}
	key, err := parseUDPRef(data, revision)
	if err != nil {
		return nil, false, false, err
	}
	if data[0] == udpHaveToken {
		select {
		case feedback.received <- key:
		default:
		}
		return nil, false, false, nil
	}
	if id <= key.id || id-key.id > udpRefDistance {
		return nil, false, false, errWire
	}
	for i := range rx.pins {
		pin := &rx.pins[i]
		if pin.key == key && pin.uses < udpRefUses {
			pin.uses++
			return pin.data, pin.media(), false, nil
		}
	}
	return nil, false, false, errWire
}
