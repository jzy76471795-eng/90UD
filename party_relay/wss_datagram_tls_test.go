package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	ordered "90us.local/ordered-reliable"
	"github.com/gorilla/websocket"
)

func openPacketFixture(t *testing.T, h *serviceHarness, grant sessionGrant, packets bool) *testEdge {
	t.Helper()
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+grant.Token)
	headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
	headers.Set(directSignalHeader, directSignalProfile)
	headers.Set(independentControlHeader, independentControlProfile)
	headers.Set(managedRelayWireHeader, managedRelayWireProfile)
	headers.Set(ordered.Header, ordered.Profile)
	if packets {
		headers.Set(packetDeflateHeader, packetDeflateProfile)
	}
	url := strings.Replace(h.http.URL, "https:", "wss:", 1) + "/v1/edge"
	conn, res, err := h.dial.DialContext(context.Background(), url, headers)
	if err != nil {
		t.Fatal("test edge upgrade failed")
	}
	t.Cleanup(func() { _ = conn.Close() })
	if res.Header.Get(ordered.Header) != ordered.Profile || packetDeflateNegotiated(true, res.Header) != packets {
		t.Fatal("bad profile negotiation")
	}
	if conn.UnderlyingConn().(*tls.Conn).ConnectionState().NegotiatedProtocol != "http/1.1" {
		t.Fatal("managed relay data must use a real HTTP/1.1 WSS connection")
	}
	secret, err := hex.DecodeString(grant.Secret)
	if err != nil {
		t.Fatal("test fixture grant invalid")
	}
	label := fmt.Sprintf("product/boot-%s/member-%d", grant.Boot, grant.Member)
	edge := &testEdge{
		g: grant, c: conn,
		up:   newCodec(secret, label+"/to-relay", grant.Session, 1, grant.MTU, &Budget{limit: 512 * 1024}),
		down: newCodec(secret, label+"/from-relay", grant.Session, 1, grant.MTU, &Budget{limit: 512 * 1024}),
	}
	await(t, func() bool { return h.s.registry.lookup(grant.Member).connected.Load() })
	return edge
}

func TestPacketDeflateOnManagedTLSSockets(t *testing.T) {
	for _, capable := range []bool{true, false} {
		t.Run(fmt.Sprintf("second_peer_%t", capable), func(t *testing.T) {
			h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{1: true, 2: true})
			h.s.orderedReliable = true
			var actors [2]directFixtureActor
			var endpoints [2]*testEdge
			var rows []Member
			for i := range actors {
				account := uint32(i + 1)
				grant := h.grant(account)
				actors[i] = directFixtureActor{grant, account + 100, account + 20}
				h.bind(grant, account, actors[i].actor, account+10, 1)
				endpoints[i] = openPacketFixture(t, h, grant, i == 0 || capable)
				rows = append(rows, Member{ID: grant.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, Active: true})
			}
			if code, _ := h.routes(rows, nil); code != http.StatusOK {
				t.Fatal("roster did not install")
			}
			h.s.registry.mu.RLock()
			version := h.s.registry.view
			h.s.registry.mu.RUnlock()
			for _, a := range actors {
				report := nativeReport{Actor: a.actor, Socket: 19, Port: 32000, Context: a.ctx, Installed: version}
				r := directSignedRequest(t, h.http.URL, "/v1/edge/report", a.grant, report)
				directExpectResponse(t, h.client, r, 1, http.StatusOK)
			}
			signal := func(from, to int, action string, revision uint64) directSignalReply {
				request := directSignalRequest{Peer: actors[to].grant.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch,
					View: version, Context: actors[from].ctx, Action: action, Revision: revision}
				r := directSignedRequest(t, h.http.URL, directSignalPath, actors[from].grant, request)
				return directExpectResponse(t, h2, r, 2, http.StatusOK)
			}
			first := signal(0, 1, "probe", 0)
			signal(1, 0, "probe", 0)
			current := signal(0, 1, "fallback", first.Revision)
			left := signal(0, 1, "probe", 0)
			right := signal(1, 0, "probe", 0)
			if current.Mode != "relay" || !left.OrderedReliable || !right.OrderedReliable || left.Revision != current.Revision || right.Revision != current.Revision {
				t.Fatal("expected managed WSS fallback")
			}
			for i := 0; i < 2; i++ {
				a, b := endpoints[i], endpoints[1-i]
				sender := &wssOrderedReliable{packetDeflate: i == 0 || capable}
				receiver := &wssOrderedReliable{packetDeflate: i == 1 || capable, pendingReceipts: make(chan uint64, 4)}
				head := Header{Source: a.g.Member, Target: b.g.Member, Scope: wssFixtureScope, Epoch: wssFixtureEpoch, PairRevision: current.Revision, Kind: 1}
				data := syntheticEventPacket(uint32(i+10), 8)
				frames, err := sender.encode(a.up, head, data)
				if err != nil || len(frames) != 1 {
					t.Fatal("test frame encoding failed")
				}
				if a.c.WriteMessage(websocket.BinaryMessage, frames[0]) != nil {
					t.Fatal("test write failed")
				}
				b.c.SetReadDeadline(time.Now().Add(time.Second))
				kind, frame, err := b.c.ReadMessage()
				if err != nil || kind != websocket.BinaryMessage {
					t.Fatal("test receive failed")
				}
				got, wire, err := b.down.decodeProfile(frame, time.Now(), false, true, true, func(candidate Header) bool {
					return candidate.Scope == head.Scope && candidate.Epoch == head.Epoch && candidate.PairRevision == head.PairRevision &&
						candidate.Source == head.Source && candidate.Target == head.Target
				})
				if err != nil || got.Ordered != receiver.packetDeflate {
					t.Fatal("negotiated profile mismatch")
				}
				raw, err := receiver.receive(got, wire)
				if err != nil || !bytes.Equal(raw, data) {
					t.Fatal("lost or changed a native event")
				}
				t.Logf("rlv2 bytes in=%d out=%d", len(frames[0]), len(frame))
			}
		})
	}
}
