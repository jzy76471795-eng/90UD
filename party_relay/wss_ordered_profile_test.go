package main

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	ordered "90us.local/ordered-reliable"
)

func TestOrderedCodecRejectsUnnegotiatedOrUDPReference(t *testing.T) {
	secret := bytes.Repeat([]byte{42}, 32)
	tx := newCodec(secret, "ordered-test", 1, 1, 1200, &Budget{limit: 1024 * 1024})
	rx := newCodec(secret, "ordered-test", 1, 1, 1200, &Budget{limit: 1024 * 1024})
	data := []byte{4, 1, 9}
	frames, err := tx.encodeProfile(1, 2, 3, 4, 5, data, 1, false, true)
	if err != nil || len(frames) != 1 {
		t.Fatal("reference profile encoding failed")
	}
	authorize := func(Header) bool { return true }
	if _, _, err := rx.decodeTransportProfile(frames[0], time.Now(), false, true, authorize); err == nil {
		t.Fatal("legacy or managed UDP accepted the WSS-only header")
	}
	if _, _, err := rx.decodeProfile(frames[0], time.Now(), false, true, true, func(Header) bool { return false }); err == nil {
		t.Fatal("the WSS capability overrode the existing media authorization")
	}
	h, decoded, err := rx.decodeProfile(frames[0], time.Now(), false, true, true, authorize)
	if err != nil || !h.Ordered || !bytes.Equal(decoded, data) {
		t.Fatal("authorized WSS did not recover the bounded reference envelope")
	}
}

func TestOrderedAnchorReceiptUsesMatchingAuthenticatedDirection(t *testing.T) {
	route := ordered.Route{Source: 1, Target: 2, Scope: 3, Epoch: 4, Revision: 5}
	key, other := bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{3}, 32)
	s := &wssOrderedReliable{peerKey: key}
	child := append([]byte{1, 45, 0, 0, 0, 0, 0}, bytes.Repeat([]byte{17}, 250)...)
	body := append(binary.LittleEndian.AppendUint16(nil, uint16(len(child))), child...)
	header := binary.LittleEndian.AppendUint32([]byte{1}, 9)
	header = binary.LittleEndian.AppendUint16(header, uint16(len(body)))
	data := append(append(header, 3, 0), body...)
	if !s.tx.Track(route, 11, data) {
		t.Fatal("could not track the raw anchor")
	}
	var receipt [orderedReceiptLength]byte
	copy(receipt[:4], "ORA1")
	receipt[4] = 'a'
	binary.BigEndian.PutUint64(receipt[5:13], 11)
	copy(receipt[13:], orderedReceiptMAC(other, receipt[:13]))
	_ = s.receiveReceipt(string(receipt[:]))
	if _, mode := s.tx.Encode(route, data); mode == ordered.Reference {
		t.Fatal("anchor was granted by the wrong authenticated direction")
	}
	copy(receipt[13:], orderedReceiptMAC(key, receipt[:13]))
	_ = s.receiveReceipt(string(receipt[:]))
	if _, mode := s.tx.Encode(route, data); mode != ordered.Reference {
		t.Fatal("authenticated receipt did not make the exact original available")
	}
}
