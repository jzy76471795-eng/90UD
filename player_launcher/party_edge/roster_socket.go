package main

import (
	"net"
	"time"
)

// Hand over only an idle UDP descriptor. No actor credentials, remote
// endpoint, route proof, codec or queued packet survives the roster change.
type pendingMapping struct {
	conn  *net.UDPConn
	until time.Time
	timer *time.Timer
}

func (n *edgeRoute) discardMappingLocked() {
	if p := n.nextMapping; p != nil {
		n.nextMapping = nil
		p.timer.Stop()
		_ = p.conn.Close()
	}
}
func sameRosterPeer(a, b localRoute) bool {
	if a.Epoch == 0 || b.Epoch == 0 || a.Epoch == b.Epoch || a.Scope == 0 || a.Member == 0 || a.Actor == 0 || a.Key == 0 {
		return false
	}
	a.Local, b.Local = 0, 0
	a.Epoch = b.Epoch
	return a == b
}
func (e *edgeClient) releaseMapping(f pilotFence, socket *net.UDPConn, established bool) {
	if !established || !e.cfg.peerOnly || !(e.directWAN || e.autoPeer && global6(e.cfg.local6)) || socket.SetDeadline(time.Time{}) != nil {
		socket.Close()
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	old := f.node
	next := e.nodes[old.Route.Member]
	now := time.Now()
	if next == nil || next == old || next.nextMapping != nil || !sameRosterPeer(old.Route, next.Route) ||
		e.remote.Version <= f.view || !e.remote.Active || e.pathFailed || e.remote.Transport.Failed ||
		e.remote.Transport.Scope != next.Route.Scope || e.remote.Transport.Epoch != next.Route.Epoch ||
		e.native.Context != f.context || next.Context != f.context || e.native.Socket != f.socket ||
		e.native.Actor != old.Actor || next.Actor != old.Actor || next.NativePort != old.NativePort || e.native.Port != old.NativePort ||
		!now.Before(e.deadline) || e.failed.Load() != 0 {
		socket.Close()
		return
	}
	p := &pendingMapping{conn: socket, until: now.Add(1500 * time.Millisecond)}
	next.nextMapping = p
	p.timer = time.AfterFunc(time.Until(p.until), func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if next.nextMapping == p {
			next.discardMappingLocked()
		}
	})
}
func (e *edgeClient) takeMapping(f pilotFence, ip net.IP) *net.UDPConn {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	if !f.currentLocked(e, now) || !e.cfg.peerOnly || !(e.directWAN || e.autoPeer && global6(e.cfg.local6)) {
		return nil
	}
	p := f.node.nextMapping
	if p == nil {
		return nil
	}
	a, ok := p.conn.LocalAddr().(*net.UDPAddr)
	// IPv4 and IPv6 start concurrently. The other family must not
	// discard a live descriptor before its matching worker can claim it.
	if ok && now.Before(p.until) && (a.IP.To4() == nil) != (ip.To4() == nil) {
		return nil
	}
	if !ok || !a.IP.Equal(ip) || !now.Before(p.until) {
		f.node.discardMappingLocked()
		return nil
	}
	f.node.nextMapping = nil
	p.timer.Stop()
	return p.conn
}
