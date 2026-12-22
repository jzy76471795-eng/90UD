package main

import (
	partywss "90us.local/direct-party-wss"
	"context"
	"crypto/rand"
	"net"
	"testing"
	"time"
)

func TestOStreamRoster(t *testing.T) {
	prev := *reuseWSS
	defer func() { *reuseWSS = prev }()
	*reuseWSS = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		t.Fatal(err)
	}
	tlsA, pinA, err := partywss.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	tlsB, pinB, err := partywss.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	a := partywss.Config{
		Route:      partywss.Route{Local: 1, Peer: 2, Scope: 5, Epoch: 6, Revision: 2},
		PairSecret: secret, Identity: tlsA, PeerPin: pinB,
	}
	b := partywss.Config{
		Route:      partywss.Route{Local: 2, Peer: 1, Scope: 5, Epoch: 6, Revision: 2},
		PairSecret: secret, Identity: tlsB, PeerPin: pinA,
	}
	listener, err := partywss.Listen(a, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	remote, err := partywss.Dial(ctx, b, listener.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	local, err := listener.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()

	original := localRoute{Actor: 3, Key: 4, Member: 2, Scope: 5, Epoch: 6, Local: 7}
	old := &edgeRoute{Route: original, Actor: 1, Context: 4, NativePort: 1000}
	r := original
	r.Epoch++
	r.Local++
	n := &edgeRoute{Route: r, Actor: 1, Context: 4, NativePort: 1000}
	e := &edgeClient{directWAN: true, nodes: map[uint32]*edgeRoute{2: n}, published: 9, deadline: time.Now().Add(time.Second)}
	e.cfg.peerOnly = true
	e.remote.Version, e.remote.Active, e.remote.Transport.Scope, e.remote.Transport.Epoch = 9, true, 5, 7
	e.native.Actor, e.native.Context, e.native.Socket, e.native.Port, e.native.Installed = 1, 4, 10, 1000, 9
	f := pilotFence{view: 8, node: old, context: 4, socket: 10, routes: 1}
	start := pilotFence{view: 9, node: n, context: 4, socket: 10, routes: 1}

	if !listener.Detach(local) {
		t.Fatal("detach")
	}
	listener.Close()
	if !e.parkStream(f, &pendingOStream{conn: local, identity: tlsA, pin: pinA, peerPin: pinB}) {
		t.Fatal("park")
	}
	p := e.takeStream(start)
	if p == nil || p.conn != local || e.takeStream(start) != nil {
		t.Fatal("ownership")
	}
	a.Route.Epoch++
	b.Route.Epoch++
	a.PairSecret[0]++
	b.PairSecret[0]++
	done := make(chan error, 1)
	go func() { done <- remote.Rebind(ctx, b) }()
	if p.conn.Rebind(ctx, a) != nil || <-done != nil {
		t.Fatal("renewal")
	}
	if remote.Send([]byte{2}) != nil {
		t.Fatal("send")
	}
	if got, err := p.conn.Receive(ctx); err != nil || len(got) != 1 || got[0] != 2 {
		t.Fatal("receive")
	}
	c, err := net.DialUDP("udp6", nil, &net.UDPAddr{IP: net.IPv6loopback, Port: 51235})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	e.releaseMapping(f, c, true)
	if e.takeMapping(start, net.IPv4(127, 0, 0, 1)) != nil || e.takeMapping(start, net.IPv6loopback) != c {
		t.Fatal("dual family handoff")
	}
}
