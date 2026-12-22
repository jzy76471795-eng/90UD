package partywss

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"time"
)

// Detach transfers shutdown responsibility after Accept. The listener
// cannot accept another stream for this certificate.
func (l *Listener) Detach(c *Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.used || l.closed || l.active != c || c == nil {
		return false
	}
	l.active = nil
	return true
}

// Rebind runs on a quiescent ordered stream only. Fresh rendezvous key
// and both pinned certificates are required. The first authenticated
// delimiter discards old data and the second fences stale controls.
func (c *Conn) Rebind(ctx context.Context, cfg Config) error {
	if !cfg.valid() {
		return ErrConfig
	}
	conn, ok := c.ws.UnderlyingConn().(*tls.Conn)
	if !ok {
		return ErrAuth
	}
	state := conn.ConnectionState()
	own, err := x509.ParseCertificate(cfg.Identity.Certificate[0])
	if err != nil || len(state.PeerCertificates) == 0 {
		return ErrAuth
	}
	remote := state.PeerCertificates[0]
	now := time.Now()
	if !now.Before(own.NotAfter) || !now.Before(remote.NotAfter) || now.Before(remote.NotBefore) || now.Before(own.NotBefore) || Pin(sha256.Sum256(remote.Raw)) != cfg.PeerPin {
		return ErrPin
	}
	self := sha256.Sum256(own.Raw)
	marker := func(a, b uint32, x, y [32]byte, stage byte) string {
		return "R" + hex.EncodeToString(tag(cfg, a, b, x, y, stage)[:16])
	}
	for _, stage := range []byte{21, 22} {
		send := marker(cfg.Route.Local, cfg.Route.Peer, self, cfg.PeerPin, stage)
		want := marker(cfg.Route.Peer, cfg.Route.Local, cfg.PeerPin, self, stage)
		if ctx.Err() != nil || c.SendHandoff(send) != nil {
			return ErrTransport
		}
		for n := 0; ; n++ {
			if n > inboxLimit {
				return ErrAuth
			}
			_, got, err := c.ReceiveOrdered(ctx)
			if err != nil {
				return err
			}
			if hmac.Equal([]byte(got), []byte(want)) {
				break
			}
			if stage != 21 {
				return ErrAuth
			}
		}
		if stage == 21 {
			for len(c.controls) > 0 {
				<-c.controls
			}
		}
	}
	return nil
}
