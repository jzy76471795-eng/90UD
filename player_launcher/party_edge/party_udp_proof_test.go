package main

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

type firstProofDrop struct {
	net.Conn
	dropped atomic.Bool
}

func (c *firstProofDrop) Write(data []byte) (int, error) {
	if len(data) == probeFrameSize && data[1] == probeReply && !c.dropped.Swap(true) {
		return len(data), nil
	}
	return c.Conn.Write(data)
}

func TestPeerUDPProofBothSidesEvenIfFirstReplyIsLost(t *testing.T) {
	left, right := connectedProofUDP(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	proofA := partyUDPChallenge{attempt: [16]byte{1}, key: [32]byte{2}, revision: 1, local: 1, peer: 2, ownReceipt: [16]byte{3}}
	proofB := proofA
	proofB.local, proofB.peer, proofB.ownReceipt = 2, 1, [16]byte{4}
	wrong := proofA.frame(probeReply, proofA.ownReceipt)
	if k, _ := proofA.check(wrong[:]); k != 0 {
		t.Fatal("own reflected response passed the opposite direction")
	}
	proofOld := proofB
	proofOld.revision--
	old := proofOld.frame(probeReply, proofA.ownReceipt)
	if k, _ := proofA.check(old[:]); k != 0 {
		t.Fatal("old generation verified a current route")
	}
	chA := make(chan [16]byte, 1)
	chB := make(chan [16]byte, 1)
	result := make(chan error, 2)
	leftDrops := &firstProofDrop{Conn: left}
	go func() { result <- proofA.prove(ctx, leftDrops, chA) }()
	go func() { result <- proofB.prove(ctx, right, chB) }()
	for i, pair := range []struct {
		ready <-chan [16]byte
		want  [16]byte
	}{{chA, proofB.ownReceipt}, {chB, proofA.ownReceipt}} {
		select {
		case got := <-pair.ready:
			if got != pair.want {
				t.Fatal("misbound peer proof", i)
			}
		case err := <-result:
			t.Fatalf("direct proof stopped early: %v", err)
		case <-ctx.Done():
			t.Fatal("direct proof did not finish")
		}
	}
	if !leftDrops.dropped.Load() {
		t.Fatal("packet loss was not exercised")
	}
	cancel()
	for range 2 {
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

type proofUDPConn struct {
	*net.UDPConn
	peer *net.UDPAddr
}

func (conn proofUDPConn) Write(data []byte) (int, error) {
	return conn.WriteToUDP(data, conn.peer)
}

func connectedProofUDP(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	address := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	left, err := net.ListenUDP("udp4", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = left.Close() })
	right, err := net.ListenUDP("udp4", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = right.Close() })
	return proofUDPConn{left, right.LocalAddr().(*net.UDPAddr)}, proofUDPConn{right, left.LocalAddr().(*net.UDPAddr)}
}
