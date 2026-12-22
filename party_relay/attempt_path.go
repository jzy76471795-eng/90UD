package main

// A native attempt fixes each authenticated edge leg independently. Capability
// probes remain available on both transports, but cannot switch a live attempt.
import (
	"errors"
	"net"
	"sync"
	"time"
)

var errAttemptPath = errors.New("fixed attempt transport unavailable")

type pathView struct {
	Scope    uint64 `json:"scope"`
	Epoch    uint64 `json:"epoch"`
	Mode     string `json:"mode"`
	Revision uint64 `json:"revision"`
	Failed   bool   `json:"failed"`
}
type attemptPath struct {
	mu       sync.Mutex
	view     pathView
	endpoint string
	failure  nativeDropReason
	failedAt time.Time
}

func (s *relaySession) transport(scope, epoch uint64, now time.Time) pathView {
	p := &s.path
	p.mu.Lock()
	defer p.mu.Unlock()
	if scope == 0 || epoch == 0 {
		return pathView{}
	}
	newAttempt := p.view.Scope != scope || p.view.Epoch != epoch
	endpoint := ""
	reason := dropEndpointMissing
	// Peer-only sessions use this field for the WSS control/probe leg.
	// UDP discovery remains available without a server media selection.
	if s.udp != nil && !s.peerOnly {
		var addr *net.UDPAddr
		addr, reason = s.udp.destinationStatus(now, false, newAttempt)
		if addr != nil {
			endpoint = addr.String()
		}
	}
	if newAttempt {
		mode := "wss"
		if endpoint != "" {
			mode = "udp"
		}
		p.view = pathView{Scope: scope, Epoch: epoch, Mode: mode, Revision: p.view.Revision + 1}
		p.endpoint = endpoint
		p.failure = dropUnknown
		p.failedAt = time.Time{}
	} else if p.view.Mode == "udp" && endpoint != p.endpoint && !p.view.Failed {
		if endpoint != "" {
			reason = dropUDPEndpointChanged
		}
		p.failure = reason
		p.failedAt = now
		p.view.Failed = true
		p.view.Revision++
	}
	return p.view
}
func (s *relaySession) failTransport(v pathView) bool {
	if s.peerOnly {
		return false
	} // no server media route exists to retire
	return s.failTransportWithReason(v, dropReportedByEdge)
}

func (s *relaySession) failTransportWithReason(v pathView, reason nativeDropReason) bool {
	p := &s.path
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.view.Scope != v.Scope || p.view.Epoch != v.Epoch || p.view.Revision != v.Revision {
		return false
	}
	if !p.view.Failed {
		p.failure = reason
		p.failedAt = time.Now()
		p.view.Failed = true
		p.view.Revision++
	}
	return true
}

func (s *relaySession) transportFailure(view pathView) nativeDropReason {
	p := &s.path
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.view == view {
		return p.failure
	}
	return dropUnknown
}

func (s *relaySession) diagnosticFailureTime(scope, epoch uint64, reason nativeDropReason) time.Time {
	p := &s.path
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.view.Failed && p.view.Scope == scope && p.view.Epoch == epoch && p.failure == reason {
		return p.failedAt
	}
	return time.Time{}
}

// Caller holds e.mu. A local failure is sticky until a fresh scope/epoch, even
// if a delayed HTTP view for the old attempt arrives afterwards.
func (e *edgeClient) failTransportLocked() {
	e.pathFailed = true
}
