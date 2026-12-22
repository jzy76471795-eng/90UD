package main

import (
	"bytes"
	"errors"
	"math/rand"
	"net"
	"sync/atomic"
	"testing"
	"time"

	partypayload "90us.local/direct-party-payload"
)

type refMeasured struct {
	net.Conn
	wire atomic.Int64
}

func (c *refMeasured) Write(p []byte) (int, error) {
	c.wire.Add(int64(len(p)))
	return c.Conn.Write(p)
}

func udpRefTestRoute() partyWireRoute {
	return partyWireRoute{mode: partyWireDirectUDP, peerMedia: true, peerCompact: true, peerUDPReference: true, revision: 51}
}

func TestPeerUDPReferenceNegotiation(t *testing.T) {
	var e edgeClient
	e.cfg.peerOnly, e.peerMedia, e.peerCompact = true, true, true
	reply := pilotReply{PeerMedia: peerMediaProfile, PeerCompact: true, PeerUDPReference: true, Mode: "direct"}
	if e.validPeerMedia(reply) {
		t.Fatal("unsolicited capability")
	}
	e.peerUDPReference = true
	if !e.validPeerMedia(reply) {
		t.Fatal("valid offer")
	}
	for _, mode := range []string{"direct_wss", "relay_udp", "probing", "installing"} {
		reply.Mode = mode
		if e.validPeerMedia(reply) {
			t.Fatal("invalid phase")
		}
	}
	reply.Mode = "direct"
	reply.PeerCompact = false
	if e.validPeerMedia(reply) {
		t.Fatal("missing compact")
	}
	reply.PeerUDPReference = false
	if !e.validPeerMedia(reply) {
		t.Fatal("legacy")
	}
	r := udpRefTestRoute()
	r.peerUDPReference = false
	if newUDPFeedback(r).send != nil {
		t.Fatal("legacy controls")
	}
}

type refFixture struct {
	codec    *partypayload.Pair
	tx       udpReferenceTX
	rx       udpReferenceRX
	feedback udpRefFeedback
	wire     int
}

func newRefPair(t *testing.T) (*refFixture, *refFixture) {
	side := func(local, remote uint32) *refFixture {
		codec, err := partypayload.New([32]byte{31}, partypayload.Route{Local: local, Peer: remote, Scope: 8, Epoch: 4, Revision: 51}, 1200)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(codec.Close)
		return &refFixture{codec: codec, feedback: newUDPFeedback(udpRefTestRoute())}
	}
	return side(1, 2), side(2, 1)
}
func (s *refFixture) send(t *testing.T, p []byte, media bool) [][]byte {
	t.Helper()
	var frames [][]byte
	if err := s.tx.write(s.codec, 51, p, media, s.feedback, func(all [][]byte) error {
		frames = all
		for _, f := range all {
			s.wire += len(f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return frames
}
func (s *refFixture) receive(t *testing.T, frames [][]byte, want []byte, framed bool) {
	t.Helper()
	for j := len(frames) - 1; j >= 0; j-- {
		b, m, id, err := s.codec.DecodeCompactID(frames[j], time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if j != 0 {
			if b != nil || id != 0 {
				t.Fatal("partial frame")
			}
			continue
		}
		got, tag, literal, err := s.rx.unpack(id, 51, b, m, s.feedback)
		if err != nil || tag != framed || !bytes.Equal(got, want) {
			t.Fatal("missing, wrong or reordered content")
		}
		if literal {
			s.rx.observe(id, got, tag, time.Now(), s.feedback)
		}
	}
}
func (s *refFixture) ack(t *testing.T) [][]byte {
	t.Helper()
	select {
	case key := <-s.feedback.send:
		return s.send(t, key.encode(udpHaveToken, 51), true)
	default:
		t.Fatal("missing feedback")
		return nil
	}
}

func TestPeerUDPReferenceLossAndReorder(t *testing.T) {
	a, b := newRefPair(t)
	data := make([]byte, 3000)
	rand.New(rand.NewSource(928)).Read(data)
	data[0] = udpRefToken      // raw kind cannot be confused with control
	_ = a.send(t, data, false) // first dropped
	for i := 0; i < 3; i++ {
		frames := a.send(t, data, false)
		if len(frames) != 3 {
			t.Fatal("premature reference")
		}
		b.receive(t, frames, data, false)
		if i < 2 && len(b.feedback.send) > 0 {
			t.Fatal("unnecessary ack")
		}
	}
	ack := b.ack(t)
	full := a.send(t, data, false)
	if len(full) != 3 {
		t.Fatal("assumed acknowledgement")
	}
	a.receive(t, ack, nil, false)
	first := a.send(t, data, false)
	if len(first) != 1 || len(first[0]) != 87 {
		t.Fatal("first reference")
	}
	// First reference dropped. Later ones do not depend on it.
	late := a.send(t, data, false)
	now := a.send(t, data, false)
	b.receive(t, now, data, false)
	b.receive(t, full, data, false)
	b.receive(t, late, data, false)
	changed := bytes.Clone(data)
	changed[33]++
	fresh := a.send(t, changed, false)
	if len(fresh) != 3 {
		t.Fatal("dynamic event incorrectly referenced")
	}
	b.receive(t, fresh, changed, false)
	for i := range a.tx.entries {
		a.tx.entries[i].at = time.Now().Add(-time.Second)
	}
	if len(a.send(t, data, false)) != 3 {
		t.Fatal("expired reference")
	}
	if _, _, _, err := b.codec.DecodeCompactID(late[0], time.Now()); err == nil {
		t.Fatal("network duplicate accepted twice")
	}
}

func TestPeerUDPReferenceCosts(t *testing.T) {
	for _, tc := range []struct {
		name         string
		n, want      int
		unique, drop bool
	}{
		{"unique", 12, 12 * 1120, true, false}, {"two", 2, 2 * 1120, false, false}, {"three", 3, 3*1120 + 87, false, false},
		{"ack-lost", 6, 6*1120 + 87, false, true}, {"six", 6, 3*1120 + 4*87, false, false}, {"twelve", 12, 4*1120 + 9*87, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := newRefPair(t)
			payload := bytes.Repeat([]byte{3}, 1024)
			for i := 0; i < tc.n; i++ {
				if tc.unique {
					payload[1] = byte(i)
				}
				b.receive(t, a.send(t, payload, false), payload, false)
				if len(b.feedback.send) > 0 {
					ack := b.ack(t)
					if !tc.drop {
						a.receive(t, ack, nil, false)
					}
				}
			}
			if a.wire+b.wire != tc.want {
				t.Fatalf("cost %d want %d", a.wire+b.wire, tc.want)
			}
			t.Logf("baseline=%d data=%d feedback=%d total=%d", tc.n*1120, a.wire, b.wire, a.wire+b.wire)
		})
	}
}
func TestPeerUDPReferenceLateAckAndPins(t *testing.T) {
	a, b := newRefPair(t)
	data := bytes.Repeat([]byte{14}, 520)
	for i := 0; i < 3; i++ {
		b.receive(t, a.send(t, data, false), data, false)
	}
	ack := b.ack(t)
	for i := range a.tx.entries {
		a.tx.entries[i].at = time.Now().Add(-time.Second)
	}
	a.receive(t, ack, nil, false)
	if len(a.send(t, data, false)[0]) != 616 {
		t.Fatal("late ACK revived permission")
	}
	var r udpReferenceRX
	fb := newUDPFeedback(udpRefTestRoute())
	t0 := time.Now()
	id := uint64(0)
	var first udpRefID
	for i := 0; i <= udpRefSlots; i++ {
		d := bytes.Repeat([]byte{byte(i)}, 1024)
		for j := 0; j < 3; j++ {
			id++
			r.observe(id, d, false, t0.Add(time.Duration(i)*time.Second), fb)
		}
		if i == udpRefSlots {
			if len(fb.send) != 0 {
				t.Fatal("unexpired pin evicted")
			}
		} else {
			select {
			case k := <-fb.send:
				if i == 0 {
					first = k.udpRefID
				}
			default:
				t.Fatal("pin unexpectedly refused")
			}
		}
	}
	good := first.encode(udpRefToken, 51)
	got, _, _, err := r.unpack(first.id+1, 51, good, true, fb)
	if err != nil || !bytes.Equal(got, make([]byte, 1024)) {
		t.Fatal("valid in-flight reference lost")
	}
	for _, bad := range [][]byte{good[:len(good)-1], first.encode(udpRefToken, 52), first.encode(udpRefToken, 0)} {
		if _, _, _, err := r.unpack(first.id+2, 51, bad, true, fb); err == nil {
			t.Fatal("bad frame")
		}
	}
	if _, _, _, err := r.unpack(first.id+udpRefDistance+1, 51, good, true, fb); err == nil {
		t.Fatal("stale reference")
	}
	var changedRoute udpReferenceRX
	if _, _, _, err := changedRoute.unpack(first.id+2, 51, good, true, fb); err == nil {
		t.Fatal("cross-carrier cache")
	}
	if err := a.tx.write(a.codec, 51, data, false, a.feedback, func([][]byte) error { return errors.New("send failed") }); err == nil {
		t.Fatal("write failure ignored")
	}
}

func TestPeerUDPReferenceCompressedAndBudget(t *testing.T) {
	a, b := newRefPair(t)
	raw := syntheticEventPacket(1, 55)
	rand.New(rand.NewSource(192)).Read(raw[500:900])
	body := packPeerCompact(partyWireDirectUDP, raw)
	if len(body) < udpRefMin {
		t.Fatal("fixture")
	}
	for i := 0; i < 4; i++ {
		f := a.send(t, body, true)
		if i == 3 && len(f[0]) != 87 {
			t.Fatal("no compact reference")
		}
		b.receive(t, f, body, true)
		if i == 2 {
			a.receive(t, b.ack(t), nil, false)
		}
	}
	d := make([]byte, 300)
	for i := 0; i < 30; i++ {
		d[0] = byte(i / 3)
		b.rx.observe(uint64(i+10), d, false, time.Now(), b.feedback)
	}
	if len(b.feedback.send) != 0 {
		t.Fatal("ack burst")
	}
}
