package main

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ordered "90us.local/ordered-reliable"
	"github.com/gorilla/websocket"
)

func TestAuthenticatedTLSHopRejectsMissingAnchorAndAcceptsRawNext(t *testing.T) {
	secret := bytes.Repeat([]byte{19}, 32)
	budget := func() *Budget { return &Budget{limit: 1024 * 1024} }
	raw := []byte{0, 2, 42, 0, 0, 0, 0, 0}
	serverErr := make(chan error, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		hop := newWSSOrderedReliable(conn, secret, true)
		defer hop.stop()
		sender := newCodec(secret, "ordered-secure-hop", 1, 1, 1200, budget())
		sender.tx = 20
		missing := binary.BigEndian.AppendUint64([]byte{1}, 9)
		missing = binary.BigEndian.AppendUint16(missing, 0)
		frames, err := sender.encodeProfile(1, 2, 3, 4, 5, missing, 1, false, true)
		if err == nil {
			err = conn.WriteMessage(websocket.BinaryMessage, frames[0])
		}
		if err != nil {
			serverErr <- err
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		// Read the readiness response only after the client's authenticated
		// reset can have traversed this same WSS connection.
		if _, _, err := conn.ReadMessage(); err != nil {
			serverErr <- err
			return
		}
		frames, err = sender.encodeManagedTransport(1, 2, 3, 4, 5, raw)
		if err == nil {
			err = conn.WriteMessage(websocket.BinaryMessage, frames[0])
		}
		serverErr <- err
	}))
	defer server.Close()
	transport := server.Client().Transport.(*http.Transport)
	tlsConfig := transport.TLSClientConfig.Clone()
	tlsConfig.MinVersion = tls.VersionTLS12
	dial := websocket.Dialer{TLSClientConfig: tlsConfig}
	conn, _, err := dial.Dial("wss"+strings.TrimPrefix(server.URL, "https"), nil)
	if err != nil {
		t.Fatal("test TLS WSS could not connect")
	}
	defer conn.Close()
	hop := newWSSOrderedReliable(conn, secret, false)
	defer hop.stop()
	receiver := newCodec(secret, "ordered-secure-hop", 1, 1, 1200, budget())
	read := func() (Header, []byte) {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		_, frame, err := conn.ReadMessage()
		if err != nil {
			t.Fatal("test TLS WSS did not deliver the authenticated frame")
		}
		h, body, err := receiver.decodeProfile(frame, time.Now(), false, true, true, func(h Header) bool {
			return h.Source == 1 && h.Target == 2 && h.Scope == 3 && h.Epoch == 4 && h.PairRevision == 5
		})
		if err != nil {
			t.Fatal("reference fixture did not use actual RLV2 authentication")
		}
		return h, body
	}
	h, body := read()
	if original, err := hop.receive(h, body); original != nil || !errors.Is(err, ordered.ErrReference) || !hop.receiveDisabled {
		t.Fatal("unavailable record was not rejected independently")
	}
	until := time.Now().Add(300 * time.Millisecond)
	for hop.receiptsSent.Load() == 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if hop.receiptsSent.Load() != 1 || conn.WriteMessage(websocket.BinaryMessage, []byte{1}) != nil {
		t.Fatal("authentic fallback receipt did not leave the WSS endpoint")
	}
	h, body = read()
	if original, err := hop.receive(h, body); h.Ordered || err != nil || !bytes.Equal(original, raw) {
		t.Fatal("legacy native ACK did not pass verbatim after independent reference rejection")
	}
	if err := <-serverErr; err != nil {
		t.Fatal("test WSS sender closed unexpectedly")
	}
}
