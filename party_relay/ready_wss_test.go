package main

import (
	"bytes"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestReadyWSSNegotiation(t *testing.T) {
	h := http.Header{}
	if readyNegotiated(true, h) {
		t.Fatal("legacy")
	}
	h.Set(readyWSSHeader, readyWSSProfile)
	if !readyNegotiated(true, h) || readyNegotiated(false, h) {
		t.Fatal("managed")
	}
	h.Add(readyWSSHeader, readyWSSProfile)
	if readyNegotiated(true, h) {
		t.Fatal("duplicate")
	}
}
func TestReadyWSSExact(t *testing.T) {
	for _, n := range []int{1, 8, 31, 256} {
		for _, ordered := range []bool{false, true} {
			tx, rx, _ := codecs(1200)
			first, second := bytes.Repeat([]byte{7}, 8), bytes.Repeat([]byte{7}, n)
			a, _ := tx.encodeManagedTransport(1, 2, 9, 5, 4, first)
			b, _ := tx.encodeProfile(1, 2, 9, 5, 4, second, 1, false, ordered)
			wire := readyJoin(a[0], b[0], 1200)
			if len(wire) != len(a[0])+len(b[0])-81 {
				t.Fatal("size")
			}
			if !ordered {
				t.Logf("8+%d: %d -> %d RLV2 bytes", n, len(a[0])+len(b[0]), len(wire))
			}
			total, count := 0, 0
			err := readyRead(wire, true, 1200, func(frame []byte, size int) error {
				total += size
				if !bytes.Equal(frame, [][]byte{a[0], b[0]}[count]) {
					t.Fatal("frame changed")
				}
				h, p, err := rx.decodeProfile(frame, time.Now(), false, true, true, func(h Header) bool { return h.PairRevision == 4 && h.Epoch == 5 && h.Scope == 9 })
				if err != nil || h.Sequence != uint64(count+1) || !bytes.Equal(p, [][]byte{first, second}[count]) {
					t.Fatal("delivery")
				}
				count++
				return nil
			})
			if err != nil || count != 2 || total != len(wire) {
				t.Fatal("missing, reordered or incorrect accounting")
			}
			for _, f := range [][]byte{a[0], b[0]} {
				if _, _, err = rx.decodeProfile(f, time.Now(), false, true, true, func(Header) bool { return true }); err == nil {
					t.Fatal("replay")
				}
			}
			no := func([]byte, int) error { t.Fatal("unexpected delivery"); return nil }
			if readyRead(wire, false, 1200, no) == nil || readyRead(wire, true, len(wire)-1, no) == nil {
				t.Fatal("unnegotiated or oversized")
			}
			for _, i := range []int{4, 5, 6, 10, len(wire) - n - tagSize} {
				if readyRead(wire[:i], true, 1200, no) == nil {
					t.Fatal("truncated")
				}
			}
			count = 0
			if readyRead(wire, true, 1200, func([]byte, int) error { count++; return errWire }) == nil || count != 1 {
				t.Fatal("ignored delivery failure")
			}
		}
	}
}
func TestReadyWSSFIFO(t *testing.T) {
	now := time.Now()
	p := Packet{H: Header{Source: 1, Target: 2, PairRevision: 3, Epoch: 4, Scope: 5, Kind: 1}, At: now, Data: []byte{1}}
	for i, mutate := range []func(*Packet){
		func(x *Packet) { x.H.Source++ }, func(x *Packet) { x.H.Target++ }, func(x *Packet) { x.H.Kind++ },
		func(x *Packet) { x.H.PairRevision++ }, func(x *Packet) { x.H.Scope++ }, func(x *Packet) { x.H.Epoch++ },
		func(x *Packet) { x.UDP = true }, func(x *Packet) { x.Data = make([]byte, 257) }, func(x *Packet) {},
	} {
		q := newBudgetQueue(&Budget{limit: 1 << 20})
		x := p
		mutate(&x)
		if !q.put(x) || !q.put(p) {
			t.Fatal("seed")
		}
		if i == 8 {
			q.items[0].At = now.Add(-time.Second)
		}
		if _, ok := q.readyPop(p, 1200, nil, now); ok || len(q.items) != 2 {
			t.Fatal(i, "crossed boundary")
		}
	}
	q := newBudgetQueue(&Budget{limit: 1 << 20})
	if _, ok := q.readyPop(p, 1200, nil, now); ok {
		t.Fatal("empty")
	}
	q.put(p)
	q.mu.Lock()
	if _, ok := q.readyPop(p, 1200, nil, now); ok {
		t.Fatal("waited")
	}
	q.mu.Unlock()
	rate := Rate{tokens: 0, at: now}
	if _, ok := q.readyPop(p, 1200, &rate, now); ok || len(q.items) != 1 {
		t.Fatal("rate")
	}
	rate.tokens = 8
	if _, ok := q.readyPop(p, 1200, &rate, now); !ok || q.bytes != 0 || q.budget.bytes.Load() != 0 || rate.tokens != 7 {
		t.Fatal("budget")
	}
}
func TestReadyWSSWriteFailure(t *testing.T) {
	tx, _, _ := codecs(1200)
	encode := func(rev uint64) []byte {
		frames, _ := tx.encodeManagedTransport(1, 2, 9, 5, rev, []byte{1})
		return frames[0]
	}
	a, b, c := encode(4), encode(4), encode(5)
	for _, tc := range []struct {
		b                  []byte
		err                error
		fail, writes, sent int
	}{
		{b, nil, 0, 1, 2}, {b, nil, 1, 1, 0}, {c, nil, 0, 2, 2}, {c, nil, 1, 1, 0}, {c, nil, 2, 2, 1}, {nil, errWire, 0, 1, 1},
	} {
		count := 0
		sent, err := readyWrite(a, [][]byte{tc.b}, tc.err, 1200, func(frame []byte) error {
			count++
			if tc.writes == 2 && !bytes.Equal(frame, [][]byte{a, tc.b}[count-1]) {
				t.Fatal("fallback order")
			}
			if count == tc.fail {
				return errors.New("ambiguous write")
			}
			return nil
		})
		if count != tc.writes || sent != tc.sent || (err == nil) != (tc.sent == 2) {
			t.Fatal("retry or loss", count, sent, err)
		}
	}
}
