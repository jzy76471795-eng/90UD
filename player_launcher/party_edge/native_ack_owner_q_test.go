package main

import (
	"encoding/binary"
	"testing"
	"time"
)

func TestQNativeOwnerBatch(t *testing.T) {
	now := time.Now()
	at := func(n int) time.Time { return now.Add(time.Duration(n) * time.Millisecond) }
	d := &edgeACKDiagnostic{start: now, until: at(300), slots: [2]ackDiagnosticSlots{{2, 5}, {4, 6}}}
	for _, seq := range []uint32{100, 101, 102, 103} {
		d.observe(at(1), true, diagReliable(2, seq))
	}
	w := d.observe(at(3), false, diagACK(5, 102, 2, []byte{0x40}))
	for _, seq := range []uint32{100, 101, 102, 103} {
		d.observe(at(7), true, diagReliable(2, seq))
	}
	b := &nativeReceiptBatch{slot: 2, read: at(4), total: 3, items: []nativeDeletion{{100, at(5)}, {101, at(7)}, {103, at(9)}}}
	if !w.commitNative(b, at(10)) || w.commitNative(b, at(11)) {
		t.Fatal("batch acceptance or replay")
	}
	r := d.finish()
	c := r.Consumer
	v := r.DFOToEdge
	if c.Dequeued != 1 || c.Removed != 3 || c.Multiple != 1 || v.RetryAfterConsumption != 1 || v.RetryConsumerTie != 1 || v.RetryBeforeConsumption != 1 || v.RetryBeforeObservedACK != 1 || v.RetryAfterObservedACK != 3 {
		t.Fatalf("incorrect independent timing %+v %+v", c, v)
	}
}

func TestQRejectUncertainNativeEvidence(t *testing.T) {
	for _, bad := range []string{"slot", "ackslot", "not-covered", "read-before-write", "commit-before-read", "duplicate-seq", "never-sent", "late-ack", "late-altered", "two-consumers", "expired", "window-end", "capacity", "revoked", "fragment"} {
		t.Run(bad, func(t *testing.T) {
			now := time.Now()
			at := func(n int) time.Time { return now.Add(time.Duration(n) * time.Millisecond) }
			d := &edgeACKDiagnostic{start: now, until: at(200), slots: [2]ackDiagnosticSlots{{2, 5}, {4, 6}}}
			d.observe(at(1), true, diagReliable(2, 100))
			raw := diagACK(5, 101, 0, nil)
			if bad == "ackslot" {
				raw[1] = 4
			}
			ticket := d.observe(at(2), false, raw)
			batch := &nativeReceiptBatch{read: at(3), slot: 2, total: 1, items: []nativeDeletion{{100, at(4)}}}
			finish := at(5)
			switch bad {
			case "slot":
				batch.slot = 7
			case "not-covered":
				batch.items[0].seq = 101
			case "read-before-write":
				batch.read = at(1)
			case "commit-before-read":
				batch.items[0].when = at(2)
			case "duplicate-seq":
				batch.total = 2
				batch.items = append(batch.items, nativeDeletion{100, at(5)})
			case "never-sent":
				batch.items[0].seq = 99
			case "expired":
				finish = at(201)
			case "window-end":
				d.finish()
			case "capacity":
				d.totalRetired = ackDiagnosticMaxRecords
			case "revoked":
				d.noteViewInvalidation(at(3))
			case "fragment":
				batch.total = 2
			}
			accepted := ticket.commitNative(batch, finish)
			switch bad {
			case "late-ack":
				d.observe(at(6), false, raw)
			case "late-altered":
				wrong := diagReliable(2, 100)
				wrong[15]++
				d.observe(at(6), true, wrong)
			case "two-consumers":
				second := d.observe(at(6), false, diagACK(5, 102, 0, nil))
				second.retired(100, at(7), at(8), at(9))
			default:
				if accepted {
					t.Fatal("uncertain observation accepted")
				}
			}
			c := d.finish().Consumer
			if c.Dequeued != 0 || c.Removed != 0 {
				t.Fatalf("false attribution %+v", c)
			}
		})
	}
}

func TestQNativeOwnerFragments(t *testing.T) {
	now := time.Now().Truncate(time.Microsecond)
	frame := func(offset, count, total int) nativeEventFrame {
		q := nativeEventFrame{Op: 8, First: uint64(offset), Second: uint64(total), Size: uint32(12 * count)}
		for i := 0; i < count; i++ {
			binary.LittleEndian.PutUint32(q.Data[12*i:], uint32(offset+i))
			binary.LittleEndian.PutUint64(q.Data[12*i+4:], uint64(now.UnixNano()/100+116444736000000000))
		}
		return q
	}
	b := nativeReceiptBatch{slot: 2, read: now, total: 4}
	if b.appendFrame(frame(1, 3, 4), now) || b.appendFrame(frame(0, 3, 5), now) || !b.appendFrame(frame(0, 3, 4), now) || b.appendFrame(frame(0, 3, 4), now) || b.appendFrame(frame(3, 2, 4), now) {
		t.Fatal("fragment order or count")
	}
	q := frame(3, 1, 4)
	q.Data[39] = 1
	if b.appendFrame(q, now) || !b.appendFrame(frame(3, 1, 4), now) || len(b.items) != 4 || b.items[3].seq != 3 {
		t.Fatal("tail or padding")
	}
}
