package main

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

type optionalAckConn struct {
	net.Conn
	deadline       time.Time
	writes         int
	failure, reset error
	short          bool
}

func (c *optionalAckConn) SetWriteDeadline(t time.Time) error {
	if t.IsZero() && c.reset != nil {
		return c.reset
	}
	c.deadline = t
	return nil
}
func (c *optionalAckConn) Write(p []byte) (int, error) {
	c.writes++
	if c.failure != nil {
		return 0, c.failure
	}
	if c.short {
		return len(p) - 1, nil
	}
	return len(p), nil
}

func TestUDPFeedbackTimeoutKeepsRoute(t *testing.T) {
	p := make([]byte, 87)
	c := &optionalAckConn{failure: os.ErrDeadlineExceeded}
	deadline := time.Now().Add(time.Second)
	// Existing game writer remains strict on the identical transport timeout.
	if !errors.Is(writePartyUDP(c, deadline, p), os.ErrDeadlineExceeded) {
		t.Fatal("native write error ignored")
	}
	if err := writeUDPFeedback(c, deadline, p); err != nil || !c.deadline.IsZero() || c.writes != 2 {
		t.Fatal("optional timeout killed route")
	}
	if err := writeUDPFeedback(c, time.Now().Add(-time.Second), p); err != nil || c.writes != 2 {
		t.Fatal("stale feedback sent")
	}
	c.reset = errors.New("reset failed")
	if err := writeUDPFeedback(c, deadline, p); err != c.reset {
		t.Fatal("failed deadline cleanup ignored")
	}
	c.reset = nil
	c.failure = net.ErrClosed
	if !errors.Is(writeUDPFeedback(c, deadline, p), net.ErrClosed) {
		t.Fatal("closed socket ignored")
	}
	c.failure = nil
	c.short = true
	if writeUDPFeedback(c, deadline, p) != io.ErrShortWrite {
		t.Fatal("short write ignored")
	}
}

func TestUDPFeedbackSequenceDistance(t *testing.T) {
	a, _ := newRefPair(t)
	data := bytes.Repeat([]byte{23}, 520)
	a.send(t, data, false)
	entry := &a.tx.entries[0]
	entry.confirmed = true
	for i := 1; i < udpRefDistance; i++ {
		a.send(t, []byte("small"), false)
	}
	if a.tx.find(data, false, time.Now()) == nil {
		t.Fatal("distance boundary did not permit final reference")
	}
	ack := entry.key.encode(udpHaveToken, 51)
	if err := a.tx.write(a.codec, 51, ack, true, a.feedback, func([][]byte) error { return os.ErrDeadlineExceeded }); err != os.ErrDeadlineExceeded {
		t.Fatal("internal error contract")
	}
	if a.tx.find(data, false, time.Now()) != nil {
		t.Fatal("allocated sequence not counted")
	}
	if got := a.send(t, data, false); len(got) != 1 || len(got[0]) != 616 {
		t.Fatal("out-of-window reference instead of native retry")
	}
}

func TestUDPFeedbackBusyOrRevoked(t *testing.T) {
	e, ctx, failures := nativeEdgeFixture(t)
	e.peerMedia, e.cfg.peerOnly, e.peerCompact, e.peerUDPReference = true, true, true, true
	if err := e.installRemote(ctx, peerView(1), failures); err != nil {
		t.Fatal(err)
	}
	native := e.native
	native.Installed = 1
	e.nativeExchange(native)
	out := make(chan Packet, 2)
	r := udpRefTestRoute()
	r.node = e.nodes[2]
	r.out = out
	r.until = time.Now().Add(time.Second)
	if !e.installPartyWire(r) {
		t.Fatal("install")
	}
	a, _ := newRefPair(t)
	c := &optionalAckConn{failure: os.ErrDeadlineExceeded}
	ack := udpAckRequest{udpRefID{1, 512, 123}, time.Now()}
	send := func(want int) {
		t.Helper()
		if err := e.sendUDPFeedback(c, r, a.codec, &a.tx, a.feedback, ack); err != nil || c.writes != want {
			t.Fatalf("writes=%d want=%d err=%v", c.writes, want, err)
		}
	}
	out <- Packet{Data: []byte("pending")}
	send(0)
	<-out
	ack.queued = time.Now().Add(-2 * udpFeedbackQueueAge)
	send(0)
	ack.queued = time.Now()
	r.node.handoff = &pendingUDP{}
	send(0)
	r.node.handoff = nil
	send(1)
	if !c.deadline.IsZero() {
		t.Fatal("deadline left armed")
	}
	next := r
	next.revision++
	if !e.installPartyWire(next) {
		t.Fatal("revision")
	}
	send(1)
}
