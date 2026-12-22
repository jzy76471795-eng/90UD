package partypayload

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

var testRoute = Route{Local: 11, Peer: 23, Scope: 7, Epoch: 22, Revision: 40}

func testSecret(marker byte) (key [32]byte) {
	for i := range key {
		key[i] = marker + byte(i)
	}
	return key
}

func openPair(t *testing.T, key [32]byte, route Route, mtu int) *Pair {
	t.Helper()
	p, err := New(key, route, mtu)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func otherSide(route Route) Route {
	route.Local, route.Peer = route.Peer, route.Local
	return route
}

func encode(t *testing.T, p *Pair, data []byte) [][]byte {
	t.Helper()
	frames, err := p.Encode(data)
	if err != nil {
		t.Fatal(err)
	}
	return frames
}

func reject(t *testing.T, p *Pair, wire []byte, now time.Time) {
	t.Helper()
	got, err := p.Decode(wire, now)
	if got != nil || !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("accepted an invalid frame: bytes=%d error=%v", len(got), err)
	}
}

func TestPreservesNativeDatagramsWithInterleavedReverseFragments(t *testing.T) {
	for _, mtu := range []int{MinMTU, 1200, MaxMTU} {
		sender := openPair(t, testSecret(1), testRoute, mtu)
		receiver := openPair(t, testSecret(1), otherSide(testRoute), mtu)
		first := make([]byte, MaxNative)
		for i := range first {
			first[i] = byte(i) ^ byte(i>>6)
		}
		second := first[:mtu+31]
		a, b := encode(t, sender, first), encode(t, sender, second)
		now := time.Now()
		for i := len(a) - 1; i >= 0; i-- {
			for reverse := 0; reverse < 2; reverse++ {
				frames, original := a, first
				if reverse == 1 {
					frames, original = b, second
				}
				if i >= len(frames) {
					continue
				}
				if len(frames[i]) > mtu {
					t.Fatal("fragment exceeds agreed MTU")
				}
				got, err := receiver.Decode(frames[i], now)
				if err != nil || (i != 0 && got != nil) || (i == 0 && !bytes.Equal(got, original)) {
					t.Fatalf("fragment %d, wire MTU %d, result bytes=%d error=%v", i, mtu, len(got), err)
				}
				reject(t, receiver, frames[i], now)
			}
		}
		// An identical original game datagram is still a new transport item.
		// Its ACK or retry semantics remain entirely inside the game.
		ack := []byte{0, 3, 6, 9, 1, 2, 4, 8}
		for range 2 {
			got, err := receiver.Decode(encode(t, sender, ack)[0], now)
			if err != nil || !bytes.Equal(got, ack) {
				t.Fatal("equal game datagrams were collapsed")
			}
		}
		reply := []byte{8, 7, 6}
		got, err := sender.Decode(encode(t, receiver, reply)[0], now)
		if err != nil || !bytes.Equal(got, reply) {
			t.Fatal("opposite direction did not deliver")
		}
	}
}

func TestRejectsReflectionTamperingAndWrongPairWithoutBurningSequence(t *testing.T) {
	key := testSecret(7)
	sender := openPair(t, key, testRoute, 1200)
	receiver := openPair(t, key, otherSide(testRoute), 1200)
	now := time.Now()
	data := []byte("original payload")
	wire := encode(t, sender, data)[0]
	reject(t, sender, wire, now)
	for _, offset := range []int{4, 5, 12, 30, 38, 44, 54, 70, headerSize, len(wire) - 1} {
		copy := bytes.Clone(wire)
		copy[offset] ^= 1
		reject(t, receiver, copy, now)
	}
	reject(t, receiver, wire[:len(wire)-1], now)

	for _, variant := range []struct {
		key   [32]byte
		route Route
		mtu   int
	}{
		{testSecret(8), testRoute, 1200},
		{key, Route{Local: 10, Peer: 23, Scope: 7, Epoch: 22, Revision: 40}, 1200},
		{key, Route{Local: 11, Peer: 23, Scope: 8, Epoch: 22, Revision: 40}, 1200},
		{key, Route{Local: 11, Peer: 23, Scope: 7, Epoch: 23, Revision: 40}, 1200},
		{key, testRoute, 1300},
	} {
		foreign := openPair(t, variant.key, variant.route, variant.mtu)
		reject(t, receiver, encode(t, foreign, data)[0], now)
	}
	got, err := receiver.Decode(wire, now)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("a rejected packet affected the valid packet")
	}
	reject(t, receiver, wire, now)
}

func TestRevisionRevokesLateFragmentsAndExistingInstance(t *testing.T) {
	key := testSecret(9)
	sendOld := openPair(t, key, testRoute, MinMTU)
	recvOld := openPair(t, key, otherSide(testRoute), MinMTU)
	now := time.Now()
	data := bytes.Repeat([]byte{8}, 700)
	old := encode(t, sendOld, data)
	if got, err := recvOld.Decode(old[0], now); err != nil || got != nil {
		t.Fatal("old route emitted incomplete datagram")
	}

	fresh := testRoute
	fresh.Revision++
	sendNew := openPair(t, key, fresh, MinMTU)
	recvNew := openPair(t, key, otherSide(fresh), MinMTU)
	recvOld.Close()
	sendOld.Close()
	for _, wire := range old {
		reject(t, recvNew, wire, now)
		if _, err := recvOld.Decode(wire, now); !errors.Is(err, ErrClosed) {
			t.Fatal("retired instance kept accepting traffic")
		}
	}
	if _, err := sendOld.Encode(data); !errors.Is(err, ErrClosed) {
		t.Fatal("retired sender kept accepting traffic")
	}
	newFrames := encode(t, sendNew, data)
	for i, wire := range newFrames {
		got, err := recvNew.Decode(wire, now)
		if err != nil || (i != len(newFrames)-1 && got != nil) ||
			(i == len(newFrames)-1 && !bytes.Equal(got, data)) {
			t.Fatal("new revision did not reassemble independently")
		}
	}
}

func TestIncompleteDatagramExpiresAndInputIsBounded(t *testing.T) {
	key := testSecret(14)
	sender := openPair(t, key, testRoute, MinMTU)
	receiver := openPair(t, key, otherSide(testRoute), MinMTU)
	now := time.Now()
	old := encode(t, sender, bytes.Repeat([]byte{2}, 700))
	if got, err := receiver.Decode(old[0], now); err != nil || got != nil {
		t.Fatal("incomplete datagram escaped")
	}
	if got, err := receiver.Decode(old[1], now.Add(time.Second)); err != nil || got != nil {
		t.Fatal("old incomplete reassembly survived")
	}
	reject(t, receiver, old[0], now.Add(time.Second))
	reject(t, receiver, nil, now)
	reject(t, receiver, make([]byte, MinMTU+1), now)
	for _, data := range [][]byte{nil, make([]byte, MaxNative+1)} {
		if _, err := sender.Encode(data); !errors.Is(err, ErrDatagramSize) {
			t.Fatal("invalid outbound datagram accepted")
		}
	}
}

func TestAuthenticatedFrameCannotOverrideInstalledRoute(t *testing.T) {
	key := testSecret(25)
	sender := openPair(t, key, testRoute, 1200)
	receiver := openPair(t, key, otherSide(testRoute), 1200)
	now := time.Now()
	r := testRoute
	for _, wrong := range []struct {
		source, target uint32
		scope, epoch   uint64
		kind           uint8
	}{
		{r.Peer, r.Local, r.Scope, r.Epoch, 1},
		{r.Local, r.Peer + 1, r.Scope, r.Epoch, 1},
		{r.Local, r.Peer, r.Scope + 1, r.Epoch, 1},
		{r.Local, r.Peer, r.Scope, r.Epoch + 1, 1},
		{r.Local, r.Peer, r.Scope, r.Epoch, 2},
	} {
		frames, err := sender.send.encodeKind(wrong.source, wrong.target, wrong.scope,
			wrong.epoch, []byte{4, 5, 6}, wrong.kind)
		if err != nil {
			t.Fatal(err)
		}
		reject(t, receiver, frames[0], now)
	}
	valid := []byte{1, 2, 3}
	msg, err := receiver.Decode(encode(t, sender, valid)[0], now)
	if err != nil || !bytes.Equal(msg, valid) {
		t.Fatal("rejected authenticated routes interfered with the installed route")
	}
}
