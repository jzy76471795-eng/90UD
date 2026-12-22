package main

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"time"
)

const (
	peerReferenceHeader       = "X-Relay-Peer-Reference"
	peerReferenceProfile      = "ordered-v1"
	peerReferenceToken   byte = 6
	peerReferenceSize         = len(compactTag) + 1 + 8 + 8 + 2 + 4
	peerReferenceMin          = 48
	peerReferenceSlots        = 16
	peerReferenceUses         = 8
	peerReferenceAge          = 2 * time.Second
)

// One instance per direction of a single authenticated player WSS stream.
// Entries hold the exact application message AFTER independent compression
// and any compact-tag escaping. No cache survives a handoff or reconnect.
// Only full messages consume a serial. References never create references.
type peerReferenceEntry struct {
	serial uint64
	wire   []byte
	text   bool
	check  uint32
	sent   time.Time
	uses   int
}
type peerReferenceCache struct {
	revision uint64
	last     uint64
	slots    [peerReferenceSlots]peerReferenceEntry
}

func newPeerReferences(route partyWireRoute) *peerReferenceCache {
	if !route.peerReference || !route.peerCompact || !route.peerMedia || route.mode != partyWireDirectWSS || route.revision == 0 {
		return nil
	}
	return &peerReferenceCache{revision: route.revision}
}

func referenceEligible(p []byte) bool { return len(p) >= peerReferenceMin && len(p) < maxNative }

func (c *peerReferenceCache) remember(p []byte, text bool, at time.Time) {
	if !referenceEligible(p) || c.last == ^uint64(0) {
		return
	}
	c.last++
	i := (c.last - 1) % peerReferenceSlots
	// Bound retained storage at 16 * 8191 bytes per direction.
	buf := c.slots[i].wire
	if cap(buf) < len(p) {
		buf = make([]byte, len(p))
	} else {
		buf = buf[:len(p)]
	}
	copy(buf, p)
	c.slots[i] = peerReferenceEntry{serial: c.last, wire: buf, text: text, check: crc32.ChecksumIEEE(p), sent: at}
}

func (c *peerReferenceCache) find(p []byte, text bool, now time.Time) *peerReferenceEntry {
	if !referenceEligible(p) || c.last == ^uint64(0) {
		return nil
	}
	for i := uint64(0); i < peerReferenceSlots && i < c.last; i++ {
		entry := &c.slots[(c.last-1-i)%peerReferenceSlots]
		if entry.text != text || !bytes.Equal(entry.wire, p) {
			continue
		}
		// Refresh with a literal even if an older identical entry remains.
		if entry.uses >= peerReferenceUses || now.Before(entry.sent) || now.Sub(entry.sent) >= peerReferenceAge {
			return nil
		}
		return entry
	}
	return nil
}

func (entry *peerReferenceEntry) descriptor() uint16 {
	size := uint16(len(entry.wire))
	if entry.text {
		size |= 1 << 15
	}
	return size
}

func (c *peerReferenceCache) encode(entry *peerReferenceEntry) []byte {
	b := make([]byte, 0, peerReferenceSize)
	b = append(b, compactTag...)
	b = append(b, peerReferenceToken)
	b = binary.BigEndian.AppendUint64(b, c.revision)
	b = binary.BigEndian.AppendUint64(b, entry.serial)
	b = binary.BigEndian.AppendUint16(b, entry.descriptor())
	// A consistency check only. The authenticated WSS stream provides integrity.
	return binary.BigEndian.AppendUint32(b, entry.check)
}

// The transport's Send and SendMedia serialize WriteMessage and synchronously
// return a write error. The reader has a single FIFO for binary, media and
// handoff frames. Overflow ends the connection instead of skipping a frame.
// Never anchor on a queue offer, reference or failed write.
func (c *peerReferenceCache) send(p []byte, text bool, write func([]byte, bool) error) error {
	if c == nil || !referenceEligible(p) {
		return write(p, text)
	}
	if entry := c.find(p, text, time.Now()); entry != nil {
		if err := write(c.encode(entry), false); err != nil {
			return err
		}
		entry.uses++
		return nil
	}
	if err := write(p, text); err != nil {
		return err
	}
	c.remember(p, text, time.Now())
	return nil
}

// Only authenticated, ordered application messages enter here. Consent and
// handoff markers do not change either dictionary. No receiver wall clock is
// involved in eviction. A desynchronized stream cannot safely guess or skip
// the requested datagram: stop it and require fresh route authorization.
func (c *peerReferenceCache) receive(packet []byte, marker string) ([]byte, string, error) {
	if c == nil {
		return packet, marker, nil
	}
	if marker != "" {
		if marker[0] == 'M' && len(marker) >= peerReferenceMin {
			c.remember([]byte(marker), true, time.Time{})
		}
		return packet, marker, nil
	}
	if !compactTagged(packet) || len(packet) <= len(compactTag) || packet[len(compactTag)] != peerReferenceToken {
		c.remember(packet, false, time.Time{})
		return packet, "", nil
	}
	if len(packet) != peerReferenceSize {
		return nil, "", errWire
	}
	fields := packet[len(compactTag)+1:]
	serial := binary.BigEndian.Uint64(fields[8:])
	if binary.BigEndian.Uint64(fields) != c.revision || serial == 0 || serial > c.last || c.last-serial >= peerReferenceSlots {
		return nil, "", errWire
	}
	entry := &c.slots[(serial-1)%peerReferenceSlots]
	if entry.serial != serial || entry.uses >= peerReferenceUses || entry.descriptor() != binary.BigEndian.Uint16(fields[16:]) || entry.check != binary.BigEndian.Uint32(fields[18:]) {
		return nil, "", errWire
	}
	entry.uses++
	if entry.text {
		return nil, string(entry.wire), nil
	}
	return bytes.Clone(entry.wire), "", nil
}
