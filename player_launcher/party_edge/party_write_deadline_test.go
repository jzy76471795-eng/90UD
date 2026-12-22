package main

import (
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

type deadlineSink struct {
	net.Conn
	deadline        time.Time
	sets, writes    int
	fault, clearErr error
	short           bool
}

func (w *deadlineSink) SetWriteDeadline(d time.Time) error {
	w.sets++
	w.deadline = d
	if d.IsZero() {
		return w.clearErr
	}
	return nil
}
func (w *deadlineSink) Write(b []byte) (int, error) {
	w.writes++
	if w.deadline.IsZero() {
		return 0, errors.New("unbounded batch")
	}
	if w.short {
		return 0, nil
	}
	return len(b), w.fault
}
func TestPartyUDPDeadlineScope(t *testing.T) {
	writeErr, clearErr := errors.New("write"), errors.New("clear")
	for _, item := range []struct {
		fault, clearErr, want error
		short                 bool
		writes                int
	}{
		{nil, nil, nil, false, 2}, {writeErr, nil, writeErr, false, 1}, {nil, nil, io.ErrShortWrite, true, 1},
		{nil, clearErr, clearErr, false, 2}, {writeErr, clearErr, writeErr, false, 1},
	} {
		w := &deadlineSink{fault: item.fault, clearErr: item.clearErr, short: item.short}
		err := writePartyUDP(w, time.Now().Add(100*time.Millisecond), []byte{1}, []byte{2})
		if err != item.want || w.sets != 2 || w.writes != item.writes || !w.deadline.IsZero() {
			t.Fatal("deadline leak or write status changed", item, err)
		}
	}
}
