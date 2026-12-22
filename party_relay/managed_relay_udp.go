package main

import (
	"net"
	"time"

	"partyrelay/directparty"
)

const managedRelayWireHeader = "X-Relay-Pair-Wire"
const managedRelayWireProfile = "rlv2-pair-v1"

func (v *service) mayOpenManagedUDP(s, peer *relaySession, now time.Time) bool {
	if v.peerOnly {
		return false
	}
	if !v.managedUDPSessionsAlive(s, peer, now) {
		return false
	}
	a, _ := s.udp.destinationStatus(now, false, true)
	b, _ := peer.udp.destinationStatus(now, false, true)
	return a != nil && b != nil
}

func (v *service) managedUDPSessionsAlive(s, peer *relaySession, now time.Time) bool {
	return v.udp != nil && s.udp != nil && peer.udp != nil && s.directWire && peer.directWire &&
		s.edgeControlAlive(now) && peer.edgeControlAlive(now) && (!s.connected.Load() || !peer.connected.Load())
}

// managedUDPRoute validates the authenticated pair separately from the old
// edge-wide leg. The same scope/revision is checked before native reassembly
// and again before forwarding a completed datagram.
func (v *service) managedUDPRoute(s *relaySession, h Header, src *net.UDPAddr, now time.Time) (*relaySession, *net.UDPAddr) {
	var ignored udpRejectReason
	return v.managedUDPRouteReason(s, h, src, now, &ignored)
}

func (v *service) managedUDPRouteReason(s *relaySession, h Header, src *net.UDPAddr, now time.Time, reason *udpRejectReason) (*relaySession, *net.UDPAddr) {
	if v.peerOnly {
		*reason = udpRejectPeerOnly
		return nil, nil
	}
	if v.udp == nil || v.directParty == nil || h.PairRevision == 0 || h.Kind != 1 ||
		h.Source != s.grant.Member || h.Session != s.grant.Session {
		*reason = udpRejectUnauthorized
		return nil, nil
	}
	reg := v.registry
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	a := reg.authority
	a.mu.RLock()
	defer a.mu.RUnlock()
	target := reg.byID[h.Target]
	if reg.byID[h.Source] != s || target == nil {
		*reason = udpRejectManagedSession
		return nil, nil
	}
	if !a.permitsLocked(h, now) {
		*reason = a.deniedUDPRouteLocked(h, now)
		return nil, nil
	}
	if !directNativePresented(s, reg.view, now) || !directNativePresented(target, reg.view, now) ||
		!v.managedUDPSessionsAlive(s, target, now) {
		*reason = udpRejectManagedSession
		return nil, nil
	}
	state, release, permitted := v.lockManagedRelayWire(s, h, true, now)
	if !permitted || state == nil {
		*reason = udpRejectManagedRoute
		return nil, nil
	}
	defer release()
	pair := directparty.Pair{Low: min(h.Source, h.Target), High: max(h.Source, h.Target)}
	from := s.udp.managedDestination(now, state.selectionFor(pair, h.Source), h.PairRevision)
	to := target.udp.managedDestination(now, state.selectionFor(pair, h.Target), h.PairRevision)
	if !sameUDP(src, from) || to == nil {
		*reason = udpRejectManagedSelection
		return nil, nil
	}
	return target, to
}

func (v *service) inputManagedUDP(s *relaySession, frame []byte, src *net.UDPAddr, reason *udpRejectReason) bool {
	now := time.Now()
	h, payload, err := s.up.decodeDatagram(frame, now, false, true, false, s.udpPack, func(h Header) bool {
		*reason = udpRejectAuthenticatedFrame
		if v.blockNative(true) {
			*reason = udpRejectPeerOnly
			return false
		}
		target, _ := v.managedUDPRouteReason(s, h, src, now, reason)
		return target != nil
	})
	if err != nil {
		return false
	}
	if !s.touchManagedUDP(len(frame), now) {
		*reason = udpRejectSourceRate
		return false
	}
	v.registry.authority.traffic.frame(h, true, false, len(frame), false)
	if payload == nil {
		return true
	}
	target, dst := v.managedUDPRoute(s, h, src, time.Now())
	if target == nil {
		*reason = udpRejectRouteChanged
		return false
	}
	if h.PackedUDP {
		original, err := unpackWSSPacket(payload)
		if err != nil {
			return false
		}
		if !s.touchManagedUDP(len(original)-len(payload), now) {
			*reason = udpRejectSourceRate
			return false
		}
		payload = original
	}
	*reason = udpRejectOutput
	frames, err := target.down.encodePairUDP(h, payload, target.udpPack)
	if err != nil {
		return false
	}
	now = time.Now()
	if v.udp.output.SetWriteDeadline(now.Add(100*time.Millisecond)) != nil {
		return false
	}
	for _, encoded := range frames {
		current, currentDst := v.managedUDPRoute(s, h, src, time.Now())
		if current != target || !sameUDP(dst, currentDst) {
			*reason = udpRejectRouteChanged
			return false
		}
		if time.Since(now) >= 100*time.Millisecond {
			*reason = udpRejectOutputExpired
			return false
		}
		written, err := v.udp.output.WriteToUDP(encoded, dst)
		if err != nil || written != len(encoded) {
			return false
		}
		v.udp.sent.Add(1)
		v.registry.authority.traffic.frame(h, true, true, len(encoded), false)
	}
	v.udp.nativeReceived.Add(1)
	v.udp.nativeSent.Add(1)
	v.forwarded.Add(1)
	return true
}

// After the WSS media socket closes only opted-in workers with live signed
// control retain their existing UDP capability. The legacy native format
// still requires its original WSS-owned session and cannot use this path.
func (s *relaySession) detachedUDPAllowed(now time.Time) bool {
	return s.directWire && !s.closed.Load() && s.httpsLease.active(now)
}

func (s *relaySession) touchManagedUDP(size int, now time.Time) bool {
	s.udp.mu.Lock()
	defer s.udp.mu.Unlock()
	if !s.udp.rate.allow(size, now) {
		return false
	}
	s.udp.lastReceive = now
	return true
}

func (v *service) inputDetachedUDPProbe(s *relaySession, frame []byte, src *net.UDPAddr, now time.Time, reason *udpRejectReason) bool {
	h, payload, err := s.up.decodeTransport(frame, now, false, func(h Header) bool {
		*reason = udpRejectAuthenticatedFrame
		if !s.detachedUDPAllowed(now) {
			*reason = udpRejectSession
			return false
		}
		return isSessionProbe(h, s.grant.Member)
	})
	if err != nil {
		return false
	}
	if !s.touchManagedUDP(len(frame), now) {
		*reason = udpRejectSourceRate
		return false
	}
	v.registry.authority.traffic.frame(h, true, false, len(frame), false)
	if payload == nil {
		return true
	}
	switch len(payload) {
	case 64, 512, 8192:
	default:
		*reason = udpRejectProbeSize
		return false
	}
	s.udp.mu.Lock()
	if !sameUDP(s.udp.endpoint, src) || s.udp.generation == "" {
		s.udp.mu.Unlock()
		*reason = udpRejectEndpoint
		return false
	}
	s.udp.probes[len(payload)] = now
	s.udp.mu.Unlock()
	*reason = udpRejectOutput
	frames, err := s.down.encodeTransport(h.Source, h.Target, h.Scope, h.Epoch, payload, h.Kind, false)
	if err != nil {
		return false
	}
	if v.udp.output.SetWriteDeadline(now.Add(100*time.Millisecond)) != nil {
		return false
	}
	for _, frame := range frames {
		if !s.detachedUDPAllowed(time.Now()) {
			*reason = udpRejectSession
			return false
		}
		if time.Since(now) >= 100*time.Millisecond {
			*reason = udpRejectOutputExpired
			return false
		}
		written, err := v.udp.output.WriteToUDP(frame, src)
		if err != nil || written != len(frame) {
			return false
		}
		v.udp.sent.Add(1)
		v.registry.authority.traffic.frame(h, true, true, len(frame), false)
	}
	return true
}
