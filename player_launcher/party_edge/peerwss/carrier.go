// Package partywss is a default-loopback candidate for a direct A/B party
// carrier. Each binary WebSocket message carries one opaque game datagram.
package partywss

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	MaxNative      = 8192
	handshakeLimit = 3 * time.Second
	writeLimit     = time.Second
	probeInterval  = time.Second
	pongLimit      = 3 * time.Second
	inboxLimit     = 64
	endpointPath   = "/direct-party-v1"
	subprotocol    = "90us-direct-party-wss-v1"
)

var (
	ErrConfig              = errors.New("invalid direct WSS configuration")
	ErrNotLoopback         = errors.New("direct WSS requires loopback or explicit address approval")
	ErrEndpointNotApproved = errors.New("direct WSS endpoint not approved")
	ErrPin                 = errors.New("direct WSS peer certificate pin mismatch")
	ErrAuth                = errors.New("direct WSS pair authentication failed")
	ErrClosed              = errors.New("direct WSS carrier closed")
	ErrTransport           = errors.New("direct WSS transport failed")
	ErrDatagramSize        = errors.New("direct WSS native datagram size is invalid")
	ErrBackpressure        = errors.New("direct WSS receive queue is full")
)

type Config struct {
	Route      Route
	PairSecret [32]byte
	Identity   tls.Certificate
	PeerPin    Pin
	Network    NetworkApproval
}

func (c Config) valid() bool {
	r := c.Route
	return r.Local != 0 && r.Peer != 0 && r.Local != r.Peer &&
		r.Scope != 0 && r.Epoch != 0 && r.Revision != 0 &&
		c.PairSecret != [32]byte{} && c.PeerPin != (Pin{}) &&
		len(c.Identity.Certificate) != 0 && c.Identity.PrivateKey != nil
}

type Listener struct {
	server     *http.Server
	url        string
	acceptedIP netip.Addr
	accepted   chan *Conn
	done       chan struct{}

	mu       sync.Mutex
	closed   bool
	reserved bool
	used     bool
	pending  *websocket.Conn
	active   *Conn
}

func Listen(cfg Config, address string) (*Listener, error) {
	if !cfg.valid() {
		return nil, ErrConfig
	}
	bind, acceptedIP, err := listenerAddresses(address, cfg.Network)
	if err != nil {
		return nil, err
	}
	socket, err := net.Listen(tcpFamily(bind.Addr()), bind.String())
	if err != nil {
		return nil, ErrTransport
	}
	if cfg.Network.ExactLocal.IsValid() {
		socket = tupleListener{socket, cfg.Network.ExactLocal, cfg.Network.ExactPeer}
	}
	l := &Listener{url: "wss://" + socket.Addr().String() + endpointPath,
		accepted: make(chan *Conn, 1), done: make(chan struct{}), acceptedIP: acceptedIP}
	l.server = &http.Server{
		ReadHeaderTimeout: handshakeLimit, IdleTimeout: handshakeLimit, MaxHeaderBytes: 4096,
		ErrorLog: log.New(io.Discard, "", 0),
		Handler:  http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { l.upgrade(w, r, cfg) }),
	}
	go func() {
		_ = l.server.Serve(tls.NewListener(remoteListener{socket, acceptedIP}, pinnedTLS(cfg, true)))
		l.Close()
	}()
	return l, nil
}

func (l *Listener) URL() string { return l.url }

func (l *Listener) Accept(ctx context.Context) (*Conn, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.done:
		return nil, ErrClosed
	case c := <-l.accepted:
		select {
		case <-l.done:
			return nil, ErrClosed
		default:
			return c, nil
		}
	}
}

func (l *Listener) Close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	pending, active := l.pending, l.active
	l.pending, l.active = nil, nil
	close(l.done)
	l.mu.Unlock()
	_ = l.server.Close()
	if pending != nil {
		_ = pending.Close()
	}
	if active != nil {
		active.Close()
	}
}

func (l *Listener) upgrade(w http.ResponseWriter, r *http.Request, cfg Config) {
	endpoint, parseErr := netip.ParseAddrPort(r.RemoteAddr)
	if r.Method != http.MethodGet || r.URL.Path != endpointPath || r.URL.RawPath != "" ||
		r.URL.RawQuery != "" || r.URL.ForceQuery || r.TLS == nil || parseErr != nil ||
		!acceptedRemote(net.TCPAddrFromAddrPort(endpoint), l.acceptedIP) {
		http.NotFound(w, r)
		return
	}
	protocols := websocket.Subprotocols(r)
	if len(protocols) != 1 || protocols[0] != subprotocol || r.Header.Get("Origin") != "" {
		http.Error(w, "invalid upgrade", http.StatusBadRequest)
		return
	}

	l.mu.Lock()
	if l.closed || l.used || l.reserved {
		l.mu.Unlock()
		http.Error(w, "unavailable", http.StatusConflict)
		return
	}
	l.reserved = true
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.pending = nil
		l.reserved = false
		l.mu.Unlock()
	}()

	upgrader := websocket.Upgrader{HandshakeTimeout: handshakeLimit, Subprotocols: []string{subprotocol}}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		_ = ws.Close()
		return
	}
	l.pending = ws
	l.mu.Unlock()

	if authenticate(ws, cfg, true) != nil {
		_ = ws.Close()
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		_ = ws.Close()
		return
	}
	l.used = true
	l.pending = nil
	l.active = newConn(ws)
	l.accepted <- l.active
}

func Dial(ctx context.Context, cfg Config, rawURL string) (*Conn, error) {
	if !cfg.valid() {
		return nil, ErrConfig
	}
	target, err := url.Parse(rawURL)
	if err != nil || target.Scheme != "wss" ||
		target.Path != endpointPath || target.RawPath != "" || target.RawQuery != "" ||
		target.ForceQuery || target.Fragment != "" || target.User != nil {
		return nil, ErrNotLoopback
	}
	endpoint, err := dialAddress(target.Host, cfg.Network)
	if err != nil {
		return nil, err
	}
	dialer := websocket.Dialer{HandshakeTimeout: handshakeLimit, Subprotocols: []string{subprotocol},
		TLSClientConfig: pinnedTLS(cfg, false), NetDialContext: dialPeerFrom(endpoint, cfg.Network.ExactLocal)}
	ws, response, err := dialer.DialContext(ctx, rawURL, nil)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		if errors.Is(err, ErrPin) {
			return nil, ErrPin
		}
		if errors.Is(err, ErrEndpointNotApproved) {
			return nil, ErrEndpointNotApproved
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrTransport
	}
	if ws.Subprotocol() != subprotocol {
		_ = ws.Close()
		return nil, ErrAuth
	}
	stop := context.AfterFunc(ctx, func() { _ = ws.Close() })
	err = authenticate(ws, cfg, false)
	stopped := stop()
	if err != nil || !stopped || ctx.Err() != nil {
		_ = ws.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrAuth
	}
	return newConn(ws), nil
}

type Conn struct {
	ws       *websocket.Conn
	inbox    chan inbound
	controls chan []byte
	done     chan struct{}

	writeMu sync.Mutex
	endOnce sync.Once
	endErr  error
	probeMu sync.Mutex
	pending string
	pings   pingWindow
}

func newConn(ws *websocket.Conn) *Conn {
	c := &Conn{ws: ws, inbox: make(chan inbound, inboxLimit), controls: make(chan []byte, 8), done: make(chan struct{})}
	_ = ws.SetReadDeadline(time.Now().Add(pongLimit))
	ws.SetPongHandler(c.observePong)
	go c.read()
	go c.probe()
	return c
}

func (c *Conn) observePong(value string) error {
	c.probeMu.Lock()
	defer c.probeMu.Unlock()
	if c.pending == "" || value != c.pending {
		return nil
	}
	c.pending = ""
	c.pings.ack(time.Now())
	return c.ws.SetReadDeadline(time.Now().Add(pongLimit))
}

func (c *Conn) probe() {
	tick := time.NewTicker(probeInterval)
	defer tick.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-tick.C:
		}

		c.probeMu.Lock()
		if c.pending != "" {
			c.probeMu.Unlock()
			continue
		}
		var challenge [16]byte
		if _, err := rand.Read(challenge[:]); err != nil {
			c.probeMu.Unlock()
			c.end(ErrTransport)
			return
		}
		c.pending = string(challenge[:])
		c.pings.start = time.Now()
		c.probeMu.Unlock()

		if err := c.ws.WriteControl(websocket.PingMessage, challenge[:], time.Now().Add(writeLimit)); err != nil {
			c.end(ErrTransport)
			return
		}
	}
}

func (c *Conn) read() {
	for {
		kind, wire, err := c.ws.ReadMessage()
		if err != nil {
			c.end(ErrTransport)
			return
		}
		var item inbound
		switch {
		case kind == websocket.BinaryMessage && len(wire) > 0 && len(wire) <= MaxNative:
			item.data = wire
		case kind == websocket.TextMessage && len(wire) > 1 && len(wire) <= MaxNative && wire[0] == 'M':
			item.marker = string(wire)
		case kind == websocket.TextMessage && len(wire) == 33 && (wire[0] == 'R' || wire[0] == 'F') && validReceipt(wire[1:]):
			item.marker = string(wire)
		case kind == websocket.TextMessage && validReceipt(wire):
			select {
			case <-c.done:
				return
			case c.controls <- wire:
				continue
			default:
				c.end(ErrBackpressure)
				return
			}
		default:
			c.end(ErrDatagramSize)
			return
		}
		select {
		case <-c.done:
			return
		case c.inbox <- item:
		default:
			c.end(ErrBackpressure)
			return
		}
	}
}

func (c *Conn) Send(native []byte) error {
	if len(native) == 0 || len(native) > MaxNative {
		return ErrDatagramSize
	}
	return c.send(websocket.BinaryMessage, native)
}

// SendMedia keeps extension data in the same ordered inbox as the binary
// datagrams and the R/F handoff markers, separate from consent receipts.
func (c *Conn) SendMedia(text []byte) error {
	if len(text) < 2 || len(text) > MaxNative || text[0] != 'M' {
		return ErrDatagramSize
	}
	return c.send(websocket.TextMessage, text)
}

func validReceipt(receipt []byte) bool {
	if len(receipt) != 32 {
		return false
	}
	var nonZero bool
	for _, c := range receipt {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' {
			nonZero = nonZero || c != '0'
			continue
		}
		return false
	}
	return nonZero
}

func (c *Conn) SendControl(receipt string) error {
	raw := []byte(receipt)
	if !validReceipt(raw) {
		return ErrAuth
	}
	return c.send(websocket.TextMessage, raw)
}

func (c *Conn) send(messageType int, native []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.done:
		return c.Err()
	default:
	}
	if c.ws.SetWriteDeadline(time.Now().Add(writeLimit)) != nil ||
		c.ws.WriteMessage(messageType, native) != nil {
		c.end(ErrTransport)
		return c.Err()
	}
	return nil
}

func (c *Conn) Receive(ctx context.Context) ([]byte, error) {
	data, marker, err := c.ReceiveOrdered(ctx)
	if marker != "" {
		return nil, ErrAuth
	}
	return data, err
}

type inbound struct {
	data   []byte
	marker string
}

// Markers use ordered WSS text frames and can never be delivered as native game data.
func (c *Conn) SendHandoff(marker string) error {
	if len(marker) != 33 || (marker[0] != 'R' && marker[0] != 'F') || !validReceipt([]byte(marker[1:])) {
		return ErrAuth
	}
	return c.send(websocket.TextMessage, []byte(marker))
}
func (c *Conn) ReceiveOrdered(ctx context.Context) ([]byte, string, error) {
	select {
	case <-ctx.Done():
		return nil, "", ctx.Err()
	case <-c.done:
		return nil, "", c.Err()
	case item := <-c.inbox:
		select {
		case <-c.done:
			return nil, "", c.Err()
		default:
			return item.data, item.marker, nil
		}
	}
}

func (c *Conn) ReceiveControl(ctx context.Context) (string, error) {
	wire, err := c.receive(ctx, c.controls)
	return string(wire), err
}

func (c *Conn) receive(ctx context.Context, source <-chan []byte) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, c.Err()
	case wire := <-source:
		select {
		case <-c.done:
			return nil, c.Err()
		default:
			return wire, nil
		}
	}
}

func (c *Conn) Done() <-chan struct{} { return c.done }

// Err becomes non-nil after Done closes.
func (c *Conn) Err() error {
	select {
	case <-c.done:
		return c.endErr
	default:
		return nil
	}
}

func (c *Conn) Close() { c.end(ErrClosed) }

func (c *Conn) end(reason error) {
	c.endOnce.Do(func() {
		c.endErr = reason
		close(c.done)
		_ = c.ws.Close()
	})
}
