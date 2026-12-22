package main

import (
	"net"
	"testing"
	"time"
)

func TestNRetainDescriptorOnly(t *testing.T) {
	for _, change := range []string{"member", "actor", "key", "context", "scope", "expired", "failed", "epoch", "rebind", "new_ip", "success", "retire", "stale_view", "socket", "port"} {
		t.Run(change, func(t *testing.T) {
			ip := net.IPv4(127, 0, 0, 1)
			c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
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
			switch change {
			case "member":
				n.Route.Member++
			case "actor":
				n.Route.Actor++
			case "key":
				n.Route.Key++
			case "context":
				e.native.Context++
			case "scope":
				n.Route.Scope++
			case "expired":
				e.deadline = time.Now()
			case "failed":
				e.pathFailed = true
			case "epoch":
				n.Route.Epoch--
			case "rebind":
				e.native.Actor++
			case "new_ip":
				ip = net.IPv4(127, 0, 0, 2)
			case "stale_view":
				f.view = 9
			case "socket":
				e.native.Socket++
			case "port":
				e.native.Port++
			}
			e.releaseMapping(f, c, true)
			if change == "retire" {
				e.retire([]*edgeRoute{n})
			}
			got := e.takeMapping(start, ip)
			if change == "success" {
				if got != c || e.takeMapping(start, ip) != nil || n.partyWire.revision != 0 || n.batchPhase != 0 {
					t.Fatal("descriptor handoff invalid")
				}
			} else if got != nil || c.SetDeadline(time.Now()) == nil {
				t.Fatal("unexpected retained socket")
			}
		})
	}
}
