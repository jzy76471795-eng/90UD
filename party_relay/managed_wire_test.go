package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

func managedWireCodec(label string, mtu int) *Codec {
	return newCodec(bytes.Repeat([]byte{0x4d}, 32), label, 17, 1, mtu, &Budget{limit: 512 * 1024})
}

func TestManagedWireRoundTripPreservesOriginalDatagram(t *testing.T) {
	for _, mtu := range []int{512, 1400} {
		sender, receiver := managedWireCodec("wire-test", mtu), managedWireCodec("wire-test", mtu)
		for _, size := range []int{1, 8, 256, 8192} {
			original := bytes.Repeat([]byte{byte(size % 255)}, size)
			frames, err := sender.encodeManagedTransport(1, 2, 9, 7, 14, original)
			if err != nil {
				t.Fatal("managed encoding failed")
			}
			var native []byte
			now := time.Now()
			for i := len(frames) - 1; i >= 0; i-- {
				frame := frames[i]
				if len(frame) > mtu || frame[4] != managedHeaderVersion ||
					binary.BigEndian.Uint16(frame[6:]) != managedHeaderSize ||
					binary.BigEndian.Uint64(frame[80:]) != 14 {
					t.Fatal("managed header or outer MTU changed")
				}
				h, p, err := receiver.decodeTransportProfile(frame, now, true, true, func(h Header) bool {
					return h.Kind == 1 && h.Source == 1 && h.Target == 2 && h.Scope == 9 &&
						h.Epoch == 7 && h.PairRevision == 14
				})
				if err != nil || h.PairRevision != 14 {
					t.Fatal("managed decoding failed")
				}
				if i > 0 && p != nil {
					t.Fatal("partial managed datagram was delivered")
				}
				native = p
			}
			if !bytes.Equal(native, original) {
				t.Fatal("managed carrier changed the native datagram")
			}
		}
	}
}

func TestManagedWireRevisionIsAuthenticatedAndCannotCrossGenerations(t *testing.T) {
	sender, receiver := managedWireCodec("wire-test", 512), managedWireCodec("wire-test", 512)
	now := time.Now()
	frames, err := sender.encodeManagedTransport(1, 2, 9, 7, 14, bytes.Repeat([]byte{0x21}, 900))
	if err != nil || len(frames) < 2 {
		t.Fatal("test did not create a fragmented datagram")
	}
	allow := func(h Header) bool { return h.PairRevision == 14 }
	called := false
	if _, _, err = receiver.decodeTransport(frames[0], now, false, func(h Header) bool {
		called = true
		return true
	}); !errors.Is(err, errWire) || called || receiver.global.bytes.Load() != 0 {
		t.Fatal("non-negotiated receiver accepted managed traffic")
	}
	tampered := bytes.Clone(frames[0])
	binary.BigEndian.PutUint64(tampered[80:], 15)
	if _, _, err = receiver.decodeTransportProfile(tampered, now, false, true, func(h Header) bool {
		called = true
		return true
	}); !errors.Is(err, errWire) || called || receiver.global.bytes.Load() != 0 {
		t.Fatal("tampered pair revision reached authorization or reassembly")
	}
	if _, p, err := receiver.decodeTransportProfile(frames[0], now, false, true, allow); err != nil || p != nil || receiver.global.bytes.Load() == 0 {
		t.Fatal("valid incomplete datagram failed its original generation")
	}
	allowCurrent := func(h Header) bool { return h.PairRevision == 15 }
	receiver.purgeInactiveRoutes(allowCurrent)
	for _, stale := range frames {
		if _, _, err := receiver.decodeTransportProfile(stale, now, false, true, allowCurrent); !errors.Is(err, errWire) {
			t.Fatal("in-flight datagram survived the pair transition")
		}
	}
	if receiver.global.bytes.Load() != 0 {
		t.Fatal("old fragments allocated new assembly storage")
	}
	fresh, err := sender.encodeManagedTransport(1, 2, 9, 7, 15, []byte("current"))
	if err != nil {
		t.Fatal("could not encode the current pair revision")
	}
	if _, p, err := receiver.decodeTransportProfile(fresh[0], now, false, true, allowCurrent); err != nil || string(p) != "current" {
		t.Fatal("fresh pair traffic was disturbed by prior generations")
	}
	if _, _, err := receiver.decodeTransportProfile(fresh[0], now, false, true, allowCurrent); !errors.Is(err, errWire) {
		t.Fatal("managed wire reused a replayed datagram")
	}
}

func TestManagedAndLegacyFramesCoexistWithoutPrefixInterpretation(t *testing.T) {
	sender, receiver := managedWireCodec("wire-test", 512), managedWireCodec("wire-test", 512)
	legacyPayload := []byte("RLV2\x04 native data is opaque")
	for _, compact := range []bool{true, false} {
		legacy, err := sender.encodeTransport(1, 2, 9, 7, legacyPayload, 1, compact)
		if err != nil {
			t.Fatal("legacy encoding failed")
		}
		wantVersion, wantHeaderSize := byte(2), headerSize
		if compact {
			wantVersion, wantHeaderSize = 3, compactUDPHeaderSize
		}
		if legacy[0][4] != wantVersion || len(legacy[0]) != wantHeaderSize+len(legacyPayload)+tagSize {
			t.Fatal("legacy wire shape changed")
		}
		h, native, err := receiver.decodeTransportProfile(legacy[0], time.Now(), compact, true,
			func(h Header) bool { return h.PairRevision == 0 })
		if err != nil || h.PairRevision != 0 || !bytes.Equal(native, legacyPayload) {
			t.Fatal("mixed-profile receiver changed legacy native data")
		}
	}
}
