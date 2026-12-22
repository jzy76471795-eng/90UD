package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func checkTransportCounts(t *testing.T, src, dst *edgeClient, dir int, references, feedback uint64) {
	t.Helper()
	read := func(e *edgeClient, i int) peerEncodedCounts {
		a := e.localMedia
		a.mu.Lock()
		defer a.mu.Unlock()
		if len(a.lanes) != 1 {
			t.Fatalf("unexpected lanes %d", len(a.lanes))
		}
		return a.lanes[0].dirs[i].counts.Encoded
	}
	limit := time.Now().Add(100 * time.Millisecond)
	for {
		tx, rx := read(src, dir), read(dst, dir+1)
		back, confirm := read(dst, dir), read(src, dir+1)
		if tx.Bytes > 0 && tx.Bytes == rx.Bytes && tx.Frames == rx.Frames && tx.References == references &&
			rx.References == references && tx.Eligible >= references && tx.Eligible == rx.Eligible && tx.MemoHits > 0 && tx.Twins == 1 &&
			back.Bytes == confirm.Bytes && back.FeedbackBytes == feedback && confirm.FeedbackBytes == feedback {
			t.Logf("mode=%d bytes=%d frames=%d refs=%d eligible=%d memo=%d twins=%d feedback=%d", dir, tx.Bytes, tx.Frames, tx.References, tx.Eligible, tx.MemoHits, tx.Twins, back.FeedbackBytes)
			return
		}
		if time.Now().After(limit) {
			t.Fatalf("direction mismatch %#v %#v %#v %#v", tx, rx, back, confirm)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestTransportMemoBoundaries(t *testing.T) {
	for _, mode := range []partyWireMode{partyWireDirectUDP, partyWireDirectWSS} {
		n := time.Now()
		var memo peerPackingMemo
		r := partyWireRoute{mode: mode, peerCompact: true, peerMedia: true, revision: 2}
		p := Packet{Data: bytes.Repeat([]byte("deterministic event"), 74), At: n}
		check := func(want bool) {
			b, hit := memo.pack(r, p)
			if hit != want || !bytes.Equal(b, packPeerCompact(mode, p.Data)) {
				t.Fatalf("wrong cache hit %v want %v", hit, want)
			}
			raw, tail, err := unpackPeerCompact(mode, b)
			if err != nil || tail != nil || !bytes.Equal(raw, p.Data) {
				t.Fatal("payload changed")
			}
		}
		check(false)
		check(true)
		p.Data[112]++ // same backing slice, changed game event
		check(false)
		check(true)
		p.At = n.Add(400 * time.Millisecond)
		check(false)
		r.revision++
		check(false)
		check(true)
	}
}

func TestTransportBandsAndPrivacy(t *testing.T) {
	a := localPeerFixture(t)
	k := &peerMediaLink{}
	n := &edgeRoute{mediaLink: k}
	r := partyWireRoute{node: n, mode: partyWireDirectUDP}
	now := time.Now()
	n.batchUntil = now.Add(time.Second)
	for i, phase := range []uint64{0, 12, 1<<63 | 4} {
		n.batchPhase = phase
		if peerPermission(n, now) != uint8(i+1) {
			t.Fatal("phase")
		}
	}
	if peerPermission(n, n.batchUntil) != 0 {
		t.Fatal("stale hint")
	}
	for _, size := range []int{8, 256, 257, 257, 512, 512} {
		body := bytes.Repeat([]byte("q"), size)
		a.observeNative(k, r.mode, true, body, 0, 55*time.Microsecond)
	}
	a.transport(r, true, peerTraffic{bytes: 87, frames: 1, feedback: true})
	a.mu.Lock()
	counts := a.lanes[0].dirs[0].counts
	a.mu.Unlock()
	b := counts.Seconds[0]
	if b.Over256Count != 4 || b.Over256Repeats != 2 || b.Over256RepeatBytes != 769 || b.Large != 2 || b.Repeated != 1 || b.MaxQueueUS != 55 || b.Tiny != 1 || b.Permissions[0] != counts.Bytes || counts.Encoded.FeedbackBytes != 87 || counts.Encoded.Peak100MS != 87 {
		t.Fatal("inaccurate bands", b)
	}
	raw, _ := json.Marshal(counts)
	for _, word := range []string{"qqqq", "endpoint", "digest", "account", "secret", "peer_id", "token", "hash"} {
		if bytes.Contains(raw, []byte(word)) {
			t.Fatal("unexpected data")
		}
	}
}

func TestTransportFeedbackNoPhantomBytes(t *testing.T) {
	c := &optionalAckConn{failure: os.ErrDeadlineExceeded}
	n := time.Now().Add(time.Second)
	if ok, err := writeUDPFeedbackResult(c, n, make([]byte, 87)); ok || err != nil {
		t.Fatal("timeout reported as success")
	}
	c.failure = nil
	if ok, err := writeUDPFeedbackResult(c, n, make([]byte, 87)); !ok || err != nil {
		t.Fatal("successful feedback uncounted")
	}
}

func BenchmarkTransportRepeat(b *testing.B) {
	r := partyWireRoute{peerMedia: true, peerCompact: true, revision: 1, mode: partyWireDirectUDP}
	p := Packet{Data: syntheticEventPacket(1, 55), At: time.Now()}
	b.Run("full", func(b *testing.B) {
		for b.Loop() {
			packPeerCompact(r.mode, p.Data)
		}
	})
	b.Run("memo", func(b *testing.B) {
		var m peerPackingMemo
		for b.Loop() {
			m.pack(r, p)
		}
	})
}
