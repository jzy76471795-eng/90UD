package partyice

import (
	"errors"
	"net"
	"testing"
	"time"
)

func TestLeaseReleaseAndRebind(t *testing.T) {
	open := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	c, a, b := open(), open(), open()
	makeLease := func(p *net.UDPConn) *socketLease {
		return &socketLease{peer: &mappedConn{c, p.LocalAddr().(*net.UDPAddr).AddrPort()}}
	}
	old := makeLease(a)
	if _, err := old.WriteTo([]byte("a"), b.LocalAddr()); err == nil {
		t.Fatal("wrong peer")
	}
	done := make(chan error, 1)
	go func() { var buf [16]byte; _, _, err := old.ReadFrom(buf[:]); done <- err }()
	time.Sleep(time.Millisecond)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("read accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("old reader still active")
	}
	fresh := makeLease(b)
	defer fresh.Close()
	if err := old.SetDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Fatal("old lease still active")
	}
	if _, err := old.WriteTo([]byte("a"), a.LocalAddr()); !errors.Is(err, net.ErrClosed) {
		t.Fatal("old writer still active")
	}
	if err := fresh.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*net.UDPConn{a, b} {
		if _, err := p.WriteTo([]byte("probe"), c.LocalAddr()); err != nil {
			t.Fatal(err)
		}
	}
	buf := make([]byte, 10)
	n, from, err := fresh.ReadFrom(buf)
	if err != nil || from.String() != b.LocalAddr().String() || n != 5 {
		t.Fatal("wrong handover")
	}
}
