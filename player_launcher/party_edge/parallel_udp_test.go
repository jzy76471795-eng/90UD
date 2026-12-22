package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"partyice"
)

func TestParallelMappingSocket(t *testing.T) {
	// Loopback-only controller. The two IPv6 metadata fields exercise the
	// consent guard, but this fixture never starts an IPv6 peer connection.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err == nil {
			defer ws.Close()
			_, _, _ = ws.ReadMessage()
		}
	}))
	defer srv.Close()
	d := websocket.Dialer{HandshakeTimeout: time.Second}
	ws, _, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal("test control connection")
	}
	defer ws.Close()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("local discovery socket")
	}
	defer udp.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	n := &edgeRoute{Route: localRoute{Member: 2}}
	f := pilotFence{node: n, routes: 1}
	e := &edgeClient{cfg: edgeStartup{Grant: sessionGrant{Member: 1, Session: 42}, peerOnly: true}, conn: ws, secret: make([]byte, 32), parallelUDP: true, directWAN: true, autoPeer: true, nodes: map[uint32]*edgeRoute{2: n}, deadline: time.Now().Add(time.Second)}
	e.remote.Active = true
	e.remote.UDP = udp.LocalAddr().String()
	o := &peer6Offer{Local: netip.MustParseAddrPort("[2606:4700::1]:55001"), Peer: netip.MustParseAddrPort("[2606:4700::2]:55002")}
	e.cfg.local6 = o.Local.Addr()
	start := pilotReply{Mode: "probing", Attempt: strings.Repeat("ab", 16), Revision: 3, Prepare4: strings.Repeat("12", 16), Check6: o}
	e.parallelUDP = false
	if e.beginIPv4(ctx, f, start, [16]byte{1}) != nil {
		t.Fatal("unnegotiated warmup")
	}
	e.parallelUDP = true
	pending := e.beginIPv4(ctx, f, start, [16]byte{1})
	if pending == nil {
		t.Fatal("missing parallel mapping")
	}
	defer pending.cancel()
	_ = udp.SetDeadline(time.Now().Add(time.Second))
	var frame [udpChallengeSize + 1]byte
	size, remote, err := udp.ReadFromUDP(frame[:])
	s := &relaySession{grant: e.cfg.Grant, secret: e.secret}
	if err != nil || !validChallenge(s, frame[:size], 3) {
		t.Fatal("missing simultaneous mapping proof")
	}
	receipt := strings.Repeat("23", 16)
	if _, err = udp.WriteToUDP(challengeFrame(s, 4, start.Prepare4, receipt), remote); err != nil {
		t.Fatal("proof reply")
	}
	decision := pilotReply{Mode: "probing", Attempt: start.Attempt, Revision: 3, WAN: &partyice.PublicOffer{Challenge: start.Prepare4}}
	warm := pending.take(ctx, decision)
	defer warm.close()
	socket, proof := warm.takeSocket(decision)
	if socket == nil {
		t.Fatal("missing prepared socket")
	}
	defer socket.Close()
	if proof != receipt || !sameUDP(socket.LocalAddr().(*net.UDPAddr), remote) || warm.socket != nil {
		t.Fatal("changed mapping or ownership")
	}
}

func TestParallelCancelAndRejectChangedDecision(t *testing.T) {
	for _, condition := range []string{"selected6", "different challenge", "new revision", "new attempt", "LAN", "cancelled"} {
		t.Run(condition, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal("test socket")
			}
			defer socket.Close()
			initial := pilotReply{Mode: "probing", Attempt: "first", Revision: 2}
			job := prepareIPv4Async(ctx, initial, func(context.Context) preparedIPv4 {
				return preparedIPv4{socket: socket, proof: "done", challenge: "original"}
			})
			defer job.cancel()
			status := initial
			status.WAN = &partyice.PublicOffer{Challenge: "original"}
			switch condition {
			case "selected6":
				status.Chosen6 = true
			case "different challenge":
				status.WAN.Challenge = "changed"
			case "new revision":
				status.Revision++
			case "new attempt":
				status.Attempt = "second"
			case "LAN":
				status.LAN = &partyice.LANPair{}
			case "cancelled":
				cancel()
			}
			if p := job.take(ctx, status); p.socket != nil {
				t.Fatal("stale handoff")
			}
			job.cancel()
			select {
			case <-job.done:
			case <-time.After(time.Second):
				t.Fatal("leaked worker")
			}
			if socket.SetDeadline(time.Now()) == nil {
				t.Fatal("leaked losing socket")
			}
		})
	}
}
