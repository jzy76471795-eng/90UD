package main

import (
	"net"
	"testing"
	"time"
)

func TestOConnected6(t *testing.T) {
	dst, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	c, err := net.DialUDP("udp6", nil, dst.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	offer := peer6Offer{Local: c.LocalAddr().(*net.UDPAddr).AddrPort(), Peer: dst.LocalAddr().(*net.UDPAddr).AddrPort()}
	if !exact6(c, &offer) {
		t.Fatal("exact")
	}
	offer.Peer = offer.Local
	if exact6(c, &offer) {
		t.Fatal("remote mismatch")
	}
	if (borrowed6{c}).Close() != nil {
		t.Fatal("interrupt")
	}
	if _, err := c.Read(make([]byte, 8)); err == nil {
		t.Fatal("reader did not stop")
	}
	if c.SetDeadline(time.Now().Add(time.Second)) != nil {
		t.Fatal("reset")
	}
	dst.SetDeadline(time.Now().Add(time.Second))
	if _, err := c.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if n, err := dst.Read(make([]byte, 8)); err != nil || n != 1 {
		t.Fatal("descriptor closed")
	}
}
