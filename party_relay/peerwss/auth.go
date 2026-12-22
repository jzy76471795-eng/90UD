package partywss

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"time"

	"github.com/gorilla/websocket"
)

const (
	nonceSize = 32
	tagSize   = sha256.Size
)

type Route struct {
	Local, Peer            uint32
	Scope, Epoch, Revision uint64
}

func tag(cfg Config, dialer, listener uint32, first, second [nonceSize]byte, stage byte) []byte {
	var context [33]byte
	binary.BigEndian.PutUint32(context[0:4], dialer)
	binary.BigEndian.PutUint32(context[4:8], listener)
	binary.BigEndian.PutUint64(context[8:16], cfg.Route.Scope)
	binary.BigEndian.PutUint64(context[16:24], cfg.Route.Epoch)
	binary.BigEndian.PutUint64(context[24:32], cfg.Route.Revision)
	context[32] = stage
	mac := hmac.New(sha256.New, cfg.PairSecret[:])
	mac.Write([]byte("90US/direct-party-wss/handshake/v1"))
	mac.Write(context[:])
	mac.Write(first[:])
	mac.Write(second[:])
	return mac.Sum(nil)
}

func readAuth(ws *websocket.Conn, step byte, size int) ([]byte, error) {
	kind, wire, err := ws.ReadMessage()
	if err != nil || kind != websocket.BinaryMessage || len(wire) != size+1 || wire[0] != step {
		return nil, ErrAuth
	}
	return wire[1:], nil
}

func writeAuth(ws *websocket.Conn, step byte, chunks ...[]byte) error {
	wire := []byte{step}
	for _, chunk := range chunks {
		wire = append(wire, chunk...)
	}
	if err := ws.WriteMessage(websocket.BinaryMessage, wire); err != nil {
		return ErrAuth
	}
	return nil
}

func authenticate(ws *websocket.Conn, cfg Config, server bool) error {
	deadline := time.Now().Add(handshakeLimit)
	ws.SetReadLimit(1 + nonceSize + tagSize)
	if ws.SetReadDeadline(deadline) != nil || ws.SetWriteDeadline(deadline) != nil {
		return ErrAuth
	}
	if server {
		if err := acceptAuth(ws, cfg); err != nil {
			return err
		}
	} else if err := dialAuth(ws, cfg); err != nil {
		return err
	}
	ws.SetReadLimit(MaxNative)
	if ws.SetReadDeadline(time.Time{}) != nil || ws.SetWriteDeadline(time.Time{}) != nil {
		return ErrAuth
	}
	return nil
}

func acceptAuth(ws *websocket.Conn, cfg Config) error {
	dialer, listener := cfg.Route.Peer, cfg.Route.Local
	hello, err := readAuth(ws, 1, nonceSize)
	if err != nil {
		return err
	}
	var first, second [nonceSize]byte
	copy(first[:], hello)
	if _, err := rand.Read(second[:]); err != nil {
		return ErrAuth
	}
	if err := writeAuth(ws, 2, second[:], tag(cfg, dialer, listener, first, second, 2)); err != nil {
		return err
	}
	proof, err := readAuth(ws, 3, tagSize)
	if err != nil || !hmac.Equal(proof, tag(cfg, dialer, listener, first, second, 3)) {
		return ErrAuth
	}
	return writeAuth(ws, 4, tag(cfg, dialer, listener, first, second, 4))
}

func dialAuth(ws *websocket.Conn, cfg Config) error {
	dialer, listener := cfg.Route.Local, cfg.Route.Peer
	var first, second [nonceSize]byte
	if _, err := rand.Read(first[:]); err != nil {
		return ErrAuth
	}
	if err := writeAuth(ws, 1, first[:]); err != nil {
		return err
	}
	proof, err := readAuth(ws, 2, nonceSize+tagSize)
	if err != nil {
		return err
	}
	copy(second[:], proof[:nonceSize])
	if !hmac.Equal(proof[nonceSize:], tag(cfg, dialer, listener, first, second, 2)) {
		return ErrAuth
	}
	if err := writeAuth(ws, 3, tag(cfg, dialer, listener, first, second, 3)); err != nil {
		return err
	}
	ready, err := readAuth(ws, 4, tagSize)
	if err != nil || !hmac.Equal(ready, tag(cfg, dialer, listener, first, second, 4)) {
		return ErrAuth
	}
	return nil
}
