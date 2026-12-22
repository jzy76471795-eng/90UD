package main

import (
	"context"
	"net"
	"time"
)

const (
	udpGuardedRenewPath   = "/v1/edge/udp/renew"
	udpGuardedRenewHeader = "X-Relay-UDP-Guarded-Renew"
	udpGuardedRenewPolicy = "bound-v1"
)

type edgeStateFence struct {
	startedAt        time.Time
	priorDeadline    time.Time
	nativeGeneration uint64
}

func (f edgeStateFence) permitsLocked(e *edgeClient, v remoteView, now time.Time) bool {
	return e.nativeGeneration == f.nativeGeneration &&
		!f.startedAt.Before(e.lastStateSample) &&
		now.Before(f.startedAt.Add(time.Duration(v.Lease)*time.Millisecond)) &&
		(f.priorDeadline.IsZero() || now.Before(f.priorDeadline))
}

type edgeStateReply struct {
	fence edgeStateFence
	view  remoteView
	cache edgeStateCache
	err   error
}

func (e *edgeClient) requestEdgeState(ctx context.Context, at time.Time) <-chan edgeStateReply {
	e.mu.RLock()
	fence := edgeStateFence{startedAt: at, nativeGeneration: e.nativeGeneration}
	if e.remote.Active && at.Before(e.deadline) {
		fence.priorDeadline = e.deadline
	}
	e.mu.RUnlock()

	// Poll owns the cache. The HTTP worker receives a copy and may only
	// return a candidate response. Poll applies the response and its cache.
	reply := edgeStateReply{fence: fence, cache: e.stateCache}
	result := make(chan edgeStateReply, 1)
	diagnostic := e.activeACKDiagnostic()
	stateEvent := -1
	if diagnostic != nil {
		stateEvent = diagnostic.stateRPCStarted(at)
	}
	go func() {
		requestCtx := ctx
		if !fence.priorDeadline.IsZero() {
			var cancel context.CancelFunc
			requestCtx, cancel = context.WithDeadline(ctx, fence.priorDeadline)
			defer cancel()
		}
		reply.err = e.controlRequest(requestCtx, "GET", edgeStatePath, nil, &reply.view, &reply.cache)
		if stateEvent >= 0 {
			diagnostic.stateRPCFinished(stateEvent, time.Now(), reply.err == nil)
		}
		result <- reply
	}()
	return result
}

type udpRenewalFence struct {
	version          uint64
	path             pathView
	deadline         time.Time
	nativeGeneration uint64
	generation       string
	conn             *net.UDPConn
}

func (f udpRenewalFence) routePermitsLocked(e *edgeClient, now time.Time) bool {
	return e.remote.guardedUDPRenew && e.remote.Active && e.remote.Version == f.version &&
		e.remote.Transport == f.path && !e.pathFailed && e.failed.Load() == 0 &&
		e.published == f.version && e.native.Installed == f.version &&
		e.nativeGeneration == f.nativeGeneration && now.Before(e.deadline) && now.Before(f.deadline) &&
		now.Sub(e.nativeAt) < time.Second && e.native.Actor == e.remote.Binding.Actor
}

func (f udpRenewalFence) endpointPermitsLocked(u *edgeUDP, now time.Time) bool {
	return u.conn == f.conn && u.generation == f.generation && !u.paused &&
		u.selected && u.extendedAcknowledged && now.Sub(u.selectedAt) < udpSelectionGrace &&
		now.Sub(u.verified[64]) < udpSelectionGrace
}

func (e *edgeClient) installedUDPRenewal(view remoteView) (udpRenewalFence, bool) {
	if !view.guardedUDPRenew || !view.extendedUDP || view.Transport.Mode != "udp" ||
		view.Transport.Scope == 0 || view.Transport.Epoch == 0 || view.Transport.Revision == 0 ||
		view.Transport.Failed || e.udp == nil || !e.confirmedNativePeers(view) {
		return udpRenewalFence{}, false
	}
	now := time.Now()
	e.mu.RLock()
	e.udp.mu.Lock()
	fence := udpRenewalFence{
		version: view.Version, path: view.Transport, deadline: e.deadline, nativeGeneration: e.nativeGeneration,
		generation: e.udp.generation, conn: e.udp.conn,
	}
	valid := fence.version != 0 && fence.conn != nil && fence.generation != "" && e.udp.endpoint == view.UDP &&
		fence.routePermitsLocked(e, now) && fence.endpointPermitsLocked(e.udp, now)
	e.udp.mu.Unlock()
	e.mu.RUnlock()
	return fence, valid
}

// Keep steady UDP selection on a single independent HTTPS request lane. The
// state worker continues applying route views, including revocation, on its
// own deadline. This lane does not create or attach routes.
func (e *edgeClient) runInstalledUDPRenewal(ctx context.Context) {
	ticker := time.NewTicker(edgePollTick / 2)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.renewInstalledUDPIfDue(ctx)
		}
	}
}

func (e *edgeClient) renewInstalledUDPIfDue(ctx context.Context) {
	e.mu.RLock()
	view := e.remote
	e.mu.RUnlock()
	fence, valid := e.installedUDPRenewal(view)
	if !valid {
		return
	}
	u := e.udp
	u.mu.Lock()
	now := time.Now()
	largeLimit := activeProbeAge - edgeSchedulingMargin
	if u.budgetLarge {
		largeLimit = udpBudgetLargeAge - edgeSchedulingMargin
	}
	if u.extendedBudget {
		largeLimit = udpExtendedLargeAge - edgeSchedulingMargin
	}
	due := now.Sub(u.selectedAt) >= time.Second-edgeSchedulingMargin &&
		fence.endpointPermitsLocked(u, now) && u.proofsFresh(now,
		1250*time.Millisecond, activeProbeAge-edgeSchedulingMargin, largeLimit)
	u.mu.Unlock()
	if !due {
		return
	}
	diagnostic := e.activeACKDiagnostic()
	index := -1
	if diagnostic != nil {
		index = diagnostic.selectionStarted(now, time.Now(), true)
	}
	resultAt, appliedAt, ok := e.renewInstalledUDP(ctx, &fence)
	if index >= 0 {
		diagnostic.selectionFinished(index, resultAt, appliedAt, ok)
	}
}

type udpGuardedRenewal struct {
	Generation   string `json:"generation"`
	Scope        uint64 `json:"scope"`
	Epoch        uint64 `json:"epoch"`
	Revision     uint64 `json:"revision,omitempty"`
	Peer         uint32 `json:"peer,omitempty"`
	PairRevision uint64 `json:"pair_revision,omitempty"`
	View         uint64 `json:"view"`
}

func (e *edgeClient) renewInstalledUDP(ctx context.Context, f *udpRenewalFence) (resultAt, appliedAt time.Time, ok bool) {
	u := e.udp
	e.mu.RLock()
	u.mu.Lock()
	now := time.Now()
	valid := f.routePermitsLocked(e, now) && f.endpointPermitsLocked(u, now)
	u.mu.Unlock()
	e.mu.RUnlock()
	if !valid {
		return now, time.Time{}, false
	}
	requestCtx, cancel := context.WithDeadline(ctx, f.deadline)
	defer cancel()
	request := udpGuardedRenewal{
		Generation: f.generation, Scope: f.path.Scope, Epoch: f.path.Epoch, Revision: f.path.Revision, View: f.version,
	}
	var response struct {
		Selected bool `json:"selected"`
	}
	err := e.rpc(requestCtx, "POST", udpGuardedRenewPath, request, &response)
	resultAt = time.Now()
	if err != nil || !response.Selected {
		return resultAt, time.Time{}, false
	}
	e.mu.RLock()
	u.mu.Lock()
	now = time.Now()
	if f.routePermitsLocked(e, now) && f.endpointPermitsLocked(u, now) {
		u.selectedAt = now
		appliedAt = now
	}
	u.mu.Unlock()
	e.mu.RUnlock()
	return resultAt, appliedAt, true
}
