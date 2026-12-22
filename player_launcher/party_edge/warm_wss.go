package main

import "time"

func (e *edgeClient) peerWSSProofOnly(v remoteView) bool {
	return e.cfg.peerOnly && e.peerRecovery && e.managedRelayWire && !e.pilotWSSDown.Load() && !v.Transport.Failed && (v.Transport.Mode == "" || v.Transport.Mode == "wss")
}

// A change in UDP readiness is not a reason to immediately repeat a full
// acknowledged WSS preflight. Never move the normal one-second deadline.
// An active route, missing size, stale state or pending join bypasses this guard.
func (e *edgeClient) freshWarmWSS(view remoteView, stateOK bool, last, lastLarge, now time.Time) bool {
	if !stateOK || !view.warmProbe || view.Active || view.idleProbe || view.Transport.Scope != 0 || view.Transport.Failed ||
		!view.extendedUDP || lastLarge.IsZero() || last.Before(lastLarge) || now.Before(last) || now.Sub(lastLarge) >= time.Second-edgeSchedulingMargin {
		return false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.pathFailed || !e.remote.warmProbe || e.remote.Version != view.Version || e.remote.Active || e.remote.Transport != view.Transport || !now.Before(e.deadline) {
		return false
	}
	for _, size := range []int{64, 512, udpLargeProbeSize} {
		ack := e.wssVerified[size]
		if ack.Before(lastLarge) || ack.After(now) {
			return false
		}
	}
	return true
}

// Keep the last acknowledged send time, rather than qualifying a delayed
// response to an earlier probe by its arrival time. Only the authenticated
// WSS echo handler updates this record under e.mu.
type warmEcho struct{ sent, received time.Time }

var warmSizes = [3]int{64, 512, udpLargeProbeSize}

func (e *edgeClient) noteWarmEcho(size int, sent, received time.Time) {
	for i, n := range warmSizes {
		if n == size && sent.After(e.warmEchoes[i].sent) && !received.Before(sent) {
			e.warmEchoes[i] = warmEcho{sent, received}
		}
	}
}

type warmWSSKey struct {
	boot            string
	member          uint32
	binding         binding
	version         uint64
	context, socket uint32
	port            uint16
}
type warmWSSSchedule struct {
	key   warmWSSKey
	last  [3]time.Time
	retry [3]bool
}

func (e *edgeClient) warmSample(v remoteView, stateOK bool, now time.Time) (warmWSSKey, [3]warmEcho, bool) {
	var empty warmWSSKey
	var none [3]warmEcho
	// The server issues warmProbe only to unscoped, non-pending players.
	if !stateOK || !e.peerWSSProofOnly(v) || !v.warmProbe || !v.extendedUDP || v.Active || v.idleProbe || v.Transport != (pathView{}) || len(v.Peers) != 0 || v.Boot == "" || v.Member == 0 {
		return empty, none, false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	r := e.remote
	if r.Boot != v.Boot || r.Member != v.Member || r.Binding != v.Binding || r.Version != v.Version || !r.warmProbe || !r.extendedUDP || r.idleProbe || r.Active || r.Transport != v.Transport || len(e.nodes) != 0 || e.pathFailed || !now.Before(e.deadline) || e.native.Actor == 0 || e.native.Actor != v.Binding.Actor || e.native.Context == 0 || e.native.Socket == 0 || e.native.Socket == ^uint32(0) || e.native.Port == 0 || now.Sub(e.nativeAt) >= time.Second {
		return empty, none, false
	}
	return warmWSSKey{v.Boot, v.Member, v.Binding, v.Version, e.native.Context, e.native.Socket, e.native.Port}, e.warmEchoes, true
}

// Poll owns this scheduler. A missed echo after a fast round receives one
// early retry. Normal deadlines return immediately when any size is slow.
// No receipt timestamps or validity limits are modified by scheduling.
func (s *warmWSSSchedule) plan(e *edgeClient, v remoteView, stateOK bool, now time.Time) (sizes []int, handled, leaving bool) {
	key, echoes, ok := e.warmSample(v, stateOK, now)
	if !ok {
		leaving = s.key.member != 0
		*s = warmWSSSchedule{}
		return nil, false, leaving
	}
	if key != s.key {
		*s = warmWSSSchedule{key: key}
	}
	var ack [3]bool
	fast := true
	for i, echo := range echoes {
		ack[i] = !s.last[i].IsZero() && !echo.sent.Before(s.last[i]) && !echo.received.After(now)
		if !ack[i] || echo.received.Sub(echo.sent) >= edgePollTick/2 || now.Sub(echo.received) >= activeProbeAge {
			fast = false
		}
	}
	for i, n := range warmSizes {
		period := time.Second
		if n == udpLargeProbeSize && fast {
			period += edgePollTick
		}
		age := now.Sub(s.last[i])
		retry := s.retry[i] && !ack[i] && age >= edgePollTick-edgeSchedulingMargin
		if s.last[i].IsZero() || age >= period-edgeSchedulingMargin || retry {
			sizes = append(sizes, n)
			s.last[i], s.retry[i] = now, fast
		}
	}
	return sizes, true, false
}
