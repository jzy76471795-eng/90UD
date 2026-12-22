package partywss

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func testConfigs(t *testing.T) (Config, Config) {
	t.Helper()
	alice, alicePin, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	bob, bobPin, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	var secret [32]byte
	for i := range secret {
		secret[i] = byte(0x40 + i)
	}
	a := Config{Route: Route{Local: 1, Peer: 2, Scope: 30, Epoch: 40, Revision: 50},
		PairSecret: secret, Identity: alice, PeerPin: bobPin}
	b := Config{Route: Route{Local: 2, Peer: 1, Scope: 30, Epoch: 40, Revision: 50},
		PairSecret: secret, Identity: bob, PeerPin: alicePin}
	return a, b
}

func testListen(t *testing.T, cfg Config) *Listener {
	t.Helper()
	l, err := Listen(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

func testPair(t *testing.T, cfg Config, listener *Listener) (*Conn, *Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	dialed, err := Dial(ctx, cfg, listener.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dialed.Close)
	accepted, err := listener.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(accepted.Close)
	return dialed, accepted
}

func TestMutualPinnedWSSPreservesBidirectionalDatagrams(t *testing.T) {
	a, b := testConfigs(t)
	alice, bob := testPair(t, a, testListen(t, b))
	long := make([]byte, MaxNative)
	for i := range long {
		long[i] = byte(i) ^ byte(i>>8)
	}
	ack := []byte{0, 3, 6, 9, 1, 2, 4, 8}
	for _, payload := range [][]byte{long, ack, ack} {
		if err := alice.Send(payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := bob.Send([]byte{4, 7, 6}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, expected := range [][]byte{long, ack, ack} {
		got, err := bob.Receive(ctx)
		if err != nil || !bytes.Equal(got, expected) {
			t.Fatalf("changed native boundary: got %d want %d err=%v", len(got), len(expected), err)
		}
	}
	if got, err := alice.Receive(ctx); err != nil || !bytes.Equal(got, []byte{4, 7, 6}) {
		t.Fatal("reverse datagram was not delivered")
	}
	for _, bad := range [][]byte{nil, make([]byte, MaxNative+1)} {
		if err := alice.Send(bad); !errors.Is(err, ErrDatagramSize) {
			t.Fatal("out-of-range outbound datagram accepted")
		}
	}
	alice.Close()
	select {
	case <-bob.Done():
		if bob.Err() == nil {
			t.Fatal("closed peer not reflected in local carrier health")
		}
	case <-ctx.Done():
		t.Fatal("remote loss did not invalidate the carrier without a Receive caller")
	}
}

func TestRejectsWrongPinsSecretAndOldAttempt(t *testing.T) {
	for _, v := range []struct {
		name string
		edit func(*Config, *Config)
		err  error
	}{
		{"incorrect server pin", func(a, _ *Config) { a.PeerPin[0]++ }, ErrPin},
		{"incorrect client pin", func(_, b *Config) { b.PeerPin[0]++ }, nil},
		{"incorrect pair secret", func(a, _ *Config) { a.PairSecret[0]++ }, ErrAuth},
		{"old pair revision", func(a, _ *Config) { a.Route.Revision-- }, ErrAuth},
		{"wrong party epoch", func(a, _ *Config) { a.Route.Epoch-- }, ErrAuth},
		{"wrong source member", func(a, _ *Config) { a.Route.Local += 10 }, ErrAuth},
	} {
		t.Run(v.name, func(t *testing.T) {
			a, b := testConfigs(t)
			v.edit(&a, &b)
			listener := testListen(t, b)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			conn, err := Dial(ctx, a, listener.URL())
			if conn != nil || err == nil || (v.err != nil && !errors.Is(err, v.err)) {
				t.Fatalf("incorrect pair unexpectedly opened: err=%v", err)
			}
			acceptCtx, stop := context.WithTimeout(context.Background(), 35*time.Millisecond)
			defer stop()
			if accepted, err := listener.Accept(acceptCtx); accepted != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("unauthorized socket reached Accept: err=%v", err)
			}
		})
	}
}

func TestOldHandshakeProofCannotBeReused(t *testing.T) {
	a, b := testConfigs(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	dialer := websocket.Dialer{TLSClientConfig: pinnedTLS(a, false),
		Subprotocols: []string{subprotocol}, HandshakeTimeout: handshakeLimit}
	raw := func(l *Listener) *websocket.Conn {
		t.Helper()
		with, _, err := dialer.DialContext(ctx, l.URL(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = with.Close() })
		deadline, _ := ctx.Deadline()
		_ = with.SetReadDeadline(deadline)
		_ = with.SetWriteDeadline(deadline)
		return with
	}
	firstListener := testListen(t, b)
	first := raw(firstListener)
	var aNonce, bNonce [nonceSize]byte
	aNonce[0] = 44
	if err := writeAuth(first, 1, aNonce[:]); err != nil {
		t.Fatal(err)
	}
	message, err := readAuth(first, 2, nonceSize+tagSize)
	if err != nil {
		t.Fatal(err)
	}
	copy(bNonce[:], message[:nonceSize])
	oldProof := tag(a, a.Route.Local, a.Route.Peer, aNonce, bNonce, 3)
	if err := writeAuth(first, 3, oldProof); err != nil {
		t.Fatal(err)
	}
	if _, err := readAuth(first, 4, tagSize); err != nil {
		t.Fatal(err)
	}

	secondListener := testListen(t, b)
	second := raw(secondListener)
	if err := writeAuth(second, 1, aNonce[:]); err != nil {
		t.Fatal(err)
	}
	challenge, err := readAuth(second, 2, nonceSize+tagSize)
	if err != nil || bytes.Equal(challenge[:nonceSize], bNonce[:]) {
		t.Fatal("expected independent handshake challenge")
	}
	if err := writeAuth(second, 3, oldProof); err != nil {
		t.Fatal(err)
	}
	if _, err := readAuth(second, 4, tagSize); !errors.Is(err, ErrAuth) {
		t.Fatal("old handshake proof was accepted")
	}
}

func TestLoopbackIsMandatoryAndRetiredListenerClosesCarrier(t *testing.T) {
	a, b := testConfigs(t)
	if l, err := Listen(b, "0.0.0.0:0"); l != nil || !errors.Is(err, ErrNotLoopback) {
		t.Fatal("wildcard listener was admitted")
	}
	if c, err := Dial(context.Background(), a, "wss://192.0.2.1:44801"+endpointPath); c != nil || !errors.Is(err, ErrNotLoopback) {
		t.Fatal("non-loopback dial was admitted")
	}
	l := testListen(t, b)
	client, server := testPair(t, a, l)
	l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	select {
	case <-client.Done():
	case <-ctx.Done():
		t.Fatal("retiring listener did not invalidate peer")
	}
	if err := server.Send([]byte{1}); !errors.Is(err, ErrClosed) {
		t.Fatal("retired local route could still send")
	}
	if c, err := l.Accept(ctx); c != nil || !errors.Is(err, ErrClosed) {
		t.Fatal("retired listener returned a carrier")
	}
}

func TestUnresponsivePeerInvalidatesWithoutApplicationTraffic(t *testing.T) {
	a, b := testConfigs(t)
	l := testListen(t, b)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	dialer := websocket.Dialer{TLSClientConfig: pinnedTLS(a, false),
		Subprotocols: []string{subprotocol}, HandshakeTimeout: handshakeLimit}
	silent, _, err := dialer.DialContext(ctx, l.URL(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	if err := authenticate(silent, a, false); err != nil {
		t.Fatal(err)
	}
	server, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Leave the TCP connection open and do not read, so the fixture cannot
	// answer a WebSocket Ping. No application packet is sent either way.
	select {
	case <-server.Done():
		if !errors.Is(server.Err(), ErrTransport) {
			t.Fatalf("unexpected invalidation reason: %v", server.Err())
		}
	case <-ctx.Done():
		t.Fatal("an unresponsive carrier remained active")
	}
}

func TestHealthyIdleCarrierStaysUsableThroughMultiplePings(t *testing.T) {
	a, b := testConfigs(t)
	alice, bob := testPair(t, a, testListen(t, b))
	wait := time.NewTimer(pongLimit + 250*time.Millisecond)
	defer wait.Stop()
	select {
	case <-alice.Done():
		t.Fatalf("idle initiator invalidated: %v", alice.Err())
	case <-bob.Done():
		t.Fatalf("idle listener invalidated: %v", bob.Err())
	case <-wait.C:
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	payload := []byte{0, 1, 7, 2}
	if err := alice.Send(payload); err != nil {
		t.Fatal(err)
	}
	got, err := bob.Receive(ctx)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatal("healthy keepalive did not preserve native delivery")
	}
}
