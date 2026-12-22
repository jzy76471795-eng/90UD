package partyice

import (
	"net"
	"sync"
	"time"
)

// One mux owns a lease, not the underlying UDP socket. Only PacketConn is
// exposed so every read and write passes the exact authorized peer filter.
type socketLease struct {
	peer   *mappedConn
	mu     sync.Mutex
	closed bool
	io     sync.WaitGroup
	once   sync.Once
	err    error
}

func (s *socketLease) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.io.Add(1)
	return true
}

func (s *socketLease) ReadFrom(b []byte) (int, net.Addr, error) {
	if !s.begin() {
		return 0, nil, net.ErrClosed
	}
	defer s.io.Done()
	return s.peer.ReadFrom(b)
}
func (s *socketLease) WriteTo(b []byte, a net.Addr) (int, error) {
	if !s.begin() {
		return 0, net.ErrClosed
	}
	defer s.io.Done()
	return s.peer.WriteTo(b, a)
}
func (s *socketLease) LocalAddr() net.Addr { return s.peer.LocalAddr() }
func (s *socketLease) set(f func(time.Time) error, d time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return net.ErrClosed
	}
	return f(d)
}
func (s *socketLease) SetDeadline(t time.Time) error      { return s.set(s.peer.SetDeadline, t) }
func (s *socketLease) SetReadDeadline(t time.Time) error  { return s.set(s.peer.SetReadDeadline, t) }
func (s *socketLease) SetWriteDeadline(t time.Time) error { return s.set(s.peer.SetWriteDeadline, t) }
func (s *socketLease) Close() error {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		s.err = s.peer.SetDeadline(time.Now())
		if s.err != nil {
			_ = s.peer.Close()
		}
		s.io.Wait()
		if s.err == nil {
			s.err = s.peer.SetDeadline(time.Time{})
		}
	})
	return s.err
}
