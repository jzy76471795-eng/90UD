package main

import (
	partywss "90us.local/direct-party-wss"
	"crypto/tls"
	"flag"
	"time"
)

var reuseWSS = flag.Bool("reuse-peer-wss", false, "retain an isolated mutually pinned player WSS stream across verified roster changes")

type retainStreamKey struct{}
type pendingOStream struct {
	conn         *partywss.Conn
	identity     tls.Certificate
	pin, peerPin partywss.Pin
	network      partywss.NetworkApproval
	listen       bool
	endpoint     string
	until        time.Time
	timer        *time.Timer
}

func (n *edgeRoute) discardStreamLocked() {
	if s := n.nextStream; s != nil {
		n.nextStream = nil
		s.timer.Stop()
		s.conn.Close()
	}
}
func (e *edgeClient) parkStream(f pilotFence, s *pendingOStream) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	old := f.node
	next := e.nodes[old.Route.Member]
	now := time.Now()
	if !*reuseWSS || !e.cfg.peerOnly || s.conn.Err() != nil || next == nil || next == old || next.nextStream != nil || !sameRosterPeer(old.Route, next.Route) ||
		e.remote.Version <= f.view || !e.remote.Active || e.pathFailed || e.remote.Transport.Failed ||
		e.remote.Transport.Scope != next.Route.Scope || e.remote.Transport.Epoch != next.Route.Epoch ||
		e.native.Context != f.context || next.Context != f.context || e.native.Socket != f.socket || e.native.Actor != old.Actor || next.Actor != old.Actor ||
		next.NativePort != old.NativePort || e.native.Port != old.NativePort || !now.Before(e.deadline) || e.failed.Load() != 0 {
		return false
	}
	next.nextStream = s
	s.until = now.Add(8 * time.Second)
	s.timer = time.AfterFunc(time.Until(s.until), func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if next.nextStream == s {
			next.discardStreamLocked()
		}
	})
	return true
}
func (e *edgeClient) takeStream(f pilotFence) *pendingOStream {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := f.node.nextStream
	if s == nil {
		return nil
	}
	if !*reuseWSS || !e.cfg.peerOnly || !f.currentLocked(e, time.Now()) || !time.Now().Before(s.until) || s.conn.Err() != nil {
		f.node.discardStreamLocked()
		return nil
	}
	s.timer.Stop()
	f.node.nextStream = nil
	return s
}
