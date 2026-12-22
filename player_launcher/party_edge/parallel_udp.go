package main

import (
	"context"
	"net"

	"partyice"
)

const parallelUDPHeader = "X-Relay-Parallel-UDP"
const parallelUDPProfile = "prepare-v1"
const localPreparation = "loopback"

// Exactly one preparatory operation per authenticated preflight. This
// carries no game data and never connects to an IPv4 peer before nomination.
type preparedIPv4 struct {
	socket           *net.UDPConn
	proof, challenge string
	endpoint         *partyice.Endpoint
	signal           partyice.Signal
}

func (p *preparedIPv4) close() {
	if p.socket != nil {
		p.socket.Close()
	}
	if p.endpoint != nil {
		p.endpoint.Close()
	}
	*p = preparedIPv4{}
}

func (p *preparedIPv4) takeSocket(r pilotReply) (*net.UDPConn, string) {
	if p.socket == nil || p.proof == "" || r.WAN == nil || r.WAN.Challenge != p.challenge {
		return nil, ""
	}
	socket := p.socket
	p.socket = nil
	return socket, p.proof
}

func (p *preparedIPv4) gather(ctx context.Context, c partyice.Config) (*partyice.Endpoint, partyice.Signal, error) {
	if p.endpoint != nil && c.Mode == partyice.Loopback {
		endpoint := p.endpoint
		p.endpoint = nil
		return endpoint, p.signal, nil
	}
	endpoint, err := partyice.New(c)
	if err != nil {
		return nil, partyice.Signal{}, err
	}
	signal, err := endpoint.Gather(ctx)
	if err != nil {
		endpoint.Close()
		return nil, partyice.Signal{}, err
	}
	return endpoint, signal, nil
}

type pendingIPv4 struct {
	ready    chan preparedIPv4
	done     chan struct{}
	cancel   context.CancelFunc
	attempt  string
	revision uint64
}

func (e *edgeClient) beginIPv4(ctx context.Context, f pilotFence, start pilotReply, attempt [16]byte) *pendingIPv4 {
	if !e.parallelUDP || !e.cfg.peerOnly || !e.autoPeer || e.directLAN || !start.Check6.ok(e.cfg.local6) ||
		start.Mode != "probing" || start.Chosen6 || start.LAN != nil || start.WAN != nil || start.Revision == 0 || ctx.Err() != nil {
		return nil
	}
	var challenge [16]byte
	local := start.Prepare4 == localPreparation
	if !local && (!e.directWAN || !pilotMaterial(start.Prepare4, challenge[:])) {
		return nil
	}
	return prepareIPv4Async(ctx, start, func(ctx context.Context) preparedIPv4 {
		if local {
			config, err := e.pilotICEConfig(f, start, attempt)
			if err != nil || config.Mode != partyice.Loopback {
				return preparedIPv4{}
			}
			var p preparedIPv4
			p.endpoint, p.signal, _ = p.gather(ctx, config)
			return p
		}
		// mapSocket validates current binding and uses only the authenticated
		// service discovery address. No peer-supplied IPv4 destination.
		start.WAN = &partyice.PublicOffer{Challenge: start.Prepare4}
		socket, proof, err := e.mapSocket(ctx, f, start)
		if err != nil {
			return preparedIPv4{}
		}
		return preparedIPv4{socket: socket, proof: proof, challenge: start.Prepare4}
	})
}

func prepareIPv4Async(parent context.Context, start pilotReply, run func(context.Context) preparedIPv4) *pendingIPv4 {
	ctx, cancel := context.WithCancel(parent)
	f := &pendingIPv4{ready: make(chan preparedIPv4), done: make(chan struct{}), cancel: cancel, attempt: start.Attempt, revision: start.Revision}
	go func() {
		defer close(f.done)
		p := run(ctx)
		// Unbuffered handoff: either the selected path owns the resource
		// or the losing worker closes it, even when cancellation races I/O.
		select {
		case f.ready <- p:
		case <-ctx.Done():
			p.close()
		}
	}()
	return f
}

func (f *pendingIPv4) take(ctx context.Context, decision pilotReply) preparedIPv4 {
	if decision.Mode != "probing" || decision.Chosen6 || decision.Check6 != nil || decision.LAN != nil ||
		decision.Attempt != f.attempt || decision.Revision != f.revision {
		return preparedIPv4{}
	}
	select {
	case p := <-f.ready:
		if ctx.Err() != nil || p.endpoint != nil && decision.WAN != nil || p.socket != nil && (decision.WAN == nil || decision.WAN.Challenge != p.challenge) {
			p.close()
			return preparedIPv4{}
		}
		return p
	case <-ctx.Done():
	case <-f.done:
	}
	return preparedIPv4{}
}
