package main

import (
	"bytes"
	"context"
	"github.com/gorilla/websocket"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReadyWSSRealEdge(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{true: "enabled", false: "no_handshake"}[enabled], func(t *testing.T) {
			accepted := make(chan *websocket.Conn, 1)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				up := websocket.Upgrader{}
				conn, err := up.Upgrade(w, r, nil)
				if err == nil {
					accepted <- conn
				}
			}))
			defer server.Close()
			d := websocket.Dialer{TLSClientConfig: server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
			conn, _, err := d.Dial("wss"+strings.TrimPrefix(server.URL, "https"), nil)
			if err != nil {
				t.Fatal("TLS fixture")
			}
			defer conn.Close()
			remote := <-accepted
			defer remote.Close()
			edge, ctx, failures := nativeEdgeFixture(t)
			game, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal("UDP fixture")
			}
			defer game.Close()
			edge.native.Port = uint16(game.LocalAddr().(*net.UDPAddr).Port)
			edge.cfg.Grant.MTU = 512
			edge.up, edge.down, _ = codecs(512)
			edge.control = newQueue()
			edge.conn = conn
			edge.readyWSS = enabled
			edge.managedRelayWire = true
			if err = edge.installRemote(ctx, peerView(1), failures); err != nil {
				t.Fatal(err)
			}
			native := edge.native
			native.Installed = 1
			edge.nativeExchange(native)
			n := edge.nodes[2]
			route := partyWireRoute{node: n, revision: 4, mode: partyWireRelayWSS, until: time.Now().Add(time.Second)}
			if !edge.installPartyWire(route) {
				t.Fatal("route")
			}
			want := [][]byte{bytes.Repeat([]byte{1}, 8), bytes.Repeat([]byte{2}, 31)}
			header := Header{Kind: 1, Source: 1, Target: 2, Scope: 9, Epoch: 1}
			edge.mu.RLock()
			for _, body := range want {
				edge.offerPartyWireLocked(n, header, body)
			}
			edge.mu.RUnlock()
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			finished := make(chan error, 2)
			go func() { finished <- edge.writer(ctx) }()
			go func() { finished <- edge.reader(ctx) }()
			rx, tx, _ := codecs(512)
			reads, bytesIn, count := 0, 0, 0
			for count < 2 {
				remote.SetReadDeadline(time.Now().Add(time.Second))
				kind, wire, err := remote.ReadMessage()
				if err != nil || kind != websocket.BinaryMessage {
					t.Fatal("read")
				}
				bytesIn += len(wire)
				reads++
				if err = readyRead(wire, enabled, 512, func(frame []byte, size int) error {
					_, body, err := rx.decodeTransportProfile(frame, time.Now(), false, true, func(h Header) bool { return h.Source == 1 && h.Target == 2 && h.PairRevision == 4 })
					if err != nil || count >= 2 || !bytes.Equal(body, want[count]) {
						t.Fatal("upstream")
					}
					count++
					return nil
				}); err != nil {
					t.Fatal("parse")
				}
			}
			if enabled && (reads != 1 || bytesIn != 166) || !enabled && (reads != 2 || bytesIn != 247) {
				t.Fatal("wrong size", reads, bytesIn)
			}
			encode := func(i int) []byte { x, _ := tx.encodeManagedTransport(2, 1, 9, 1, 4, want[i]); return x[0] }
			frames := [][]byte{encode(0), encode(1)}
			if enabled {
				frames = [][]byte{readyJoin(frames[0], frames[1], 512)}
			}
			for _, frame := range frames {
				if remote.WriteMessage(websocket.BinaryMessage, frame) != nil {
					t.Fatal("reply")
				}
			}
			for _, data := range want {
				buf := make([]byte, 128)
				game.SetReadDeadline(time.Now().Add(time.Second))
				n, _, err := game.ReadFromUDP(buf)
				if err != nil || !bytes.Equal(data, buf[:n]) {
					t.Fatal("native delivery")
				}
			}
			cancel()
			conn.Close()
			for i := 0; i < 2; i++ {
				select {
				case <-finished:
				case <-time.After(time.Second):
					t.Fatal("stuck")
				}
			}
			if edge.sent.Load() != 2 || edge.received.Load() != 2 || edge.nativeDropped.Load() != 0 {
				t.Fatal("counters")
			}
			t.Logf("messages=%d wire_bytes=%d native_out=2 native_in=2", reads, bytesIn)
		})
	}
}
