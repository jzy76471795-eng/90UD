package main

import (
	"bytes"
	"testing"
	"time"
)

func TestOConfirmedInterleave(t *testing.T) {
	for _, length := range []int{256, 1024, 3000} {
		a, b := newRefPair(t)
		data := bytes.Repeat([]byte{7}, length)
		for i := 0; i < 3; i++ {
			b.receive(t, a.send(t, data, false), data, false)
		}
		a.receive(t, b.ack(t), nil, false)
		for i := 0; i < 20; i++ {
			p := bytes.Repeat([]byte{byte(i + 20)}, 320)
			b.receive(t, a.send(t, p, false), p, false)
		}
		before := a.wire
		for i := 0; i < 8; i++ {
			b.receive(t, a.send(t, data, false), data, false)
			if !a.tx.lastReference {
				t.Fatal("confirmed literal lost")
			}
		}
		if a.wire-before != 8*87 {
			t.Fatal("unexpected size")
		}
		full, rx := newRefPair(t)
		for i := 0; i < 8; i++ {
			rx.receive(t, full.send(t, data, false), data, false)
		}
		t.Logf("length=%d eight full=%d eight confirmed=%d bytes", length, full.wire, a.wire-before)
		b.receive(t, a.send(t, data, false), data, false)
		if a.tx.lastReference {
			t.Fatal("uses exceeded")
		}
	}
}

func TestOSkippedPinRelease(t *testing.T) {
	r := udpReferenceRX{}
	fb := newUDPFeedback(udpRefTestRoute())
	now := time.Now()
	data := bytes.Repeat([]byte{4}, 512)
	for i := uint64(1); i <= 3; i++ {
		r.observe(i, data, false, now, fb)
	}
	first := <-fb.send
	for i := uint64(4); i <= 6; i++ {
		r.observe(i, data, false, now.Add(300*time.Millisecond), fb)
	}
	if len(fb.send) > 0 {
		t.Fatal("sent pin reused early")
	}
	// The writer canceled this request without touching the socket.
	fb.skip(first.udpRefID)
	r.observe(7, data, false, now.Add(301*time.Millisecond), fb)
	if len(fb.send) != 1 {
		t.Fatal("busy request leaked a pin")
	}
	second := <-fb.send
	if second.id != 7 {
		t.Fatal("wrong entry")
	}
	got, _, _, err := r.unpack(8, 51, second.encode(udpRefToken, 51), true, fb)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("replacement not available")
	}
	fb.skip(first.udpRefID)
	r.drainSkipped(fb)
	if _, _, _, err = r.unpack(9, 51, second.encode(udpRefToken, 51), true, fb); err != nil {
		t.Fatal("old completion evicted new pin")
	}
}
