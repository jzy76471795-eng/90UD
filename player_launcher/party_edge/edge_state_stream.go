package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	edgeStateStreamPath    = "/v1/edge/state-stream"
	edgeStateStreamHeader  = "X-Relay-State-Stream"
	edgeStateStreamProfile = "changes-v1"
	partyStreamHeader      = "X-Relay-State-Party"
	partyStreamProfile     = "changes-party-v1"
	standaloneStreamHeader = "X-Relay-Standalone-State"
	edgeStateStreamTimeout = 650 * time.Millisecond
	edgeStatePullHeadroom  = 180 * time.Millisecond
	edgeStateClockMargin   = 50 * time.Millisecond
)

type stateStreamUpdate struct {
	View     json.RawMessage `json:"view"`
	Policies http.Header     `json:"policies"`
}

type stateStreamFrame struct {
	Issued int64              `json:"t"`
	Update *stateStreamUpdate `json:"update,omitempty"`
}

type edgePushedState struct {
	issued int64
	view   remoteView
}

type edgeNativeReportResult struct {
	native  nativeReport
	version uint64
	proofs  [3]bool
	at      time.Time
	applied bool
}

type edgeUDPStateWork struct {
	view    remoteView
	renewal *udpRenewalFence
	steady  bool
	warm    bool
	suspend bool
}

func (e *edgeClient) runStateStreamUDP(ctx context.Context, work <-chan edgeUDPStateWork) {
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-work:
			e.mu.RLock()
			current := e.remote.Version == request.view.Version && e.remote.Transport == request.view.Transport &&
				e.remote.UDP == request.view.UDP && e.remote.Active == request.view.Active && time.Now().Before(e.deadline)
			e.mu.RUnlock()
			if !current || ctx.Err() != nil {
				continue
			}
			if request.suspend {
				e.suspendUDP(ctx)
				continue
			}
			e.stepViewUDP(ctx, request.view, request.steady, request.warm, request.renewal)
		}
	}
}

func (e *edgeClient) scheduleStateStreamUDP(ctx context.Context, worker chan edgeUDPStateWork, request edgeUDPStateWork) {
	if worker == nil {
		if request.suspend {
			e.suspendUDP(ctx)
		} else {
			e.stepViewUDP(ctx, request.view, request.steady, request.warm, request.renewal)
		}
		return
	}
	// Only poll produces these jobs. If the HTTP lane is still working,
	// replace the queued view with the newest one without stalling state.
	select {
	case <-worker:
	default:
	}
	worker <- request
}

func (e *edgeClient) sendStateStreamReport(ctx context.Context, report nativeReport, result edgeNativeReportResult) <-chan edgeNativeReportResult {
	completed := make(chan edgeNativeReportResult, 1)
	go func() {
		result.applied = e.rpc(ctx, http.MethodPost, "/v1/edge/report", report, nil) == nil
		completed <- result
	}()
	return completed
}

func (e *edgeClient) pushedStateFence(issued int64, now time.Time) (edgeStateFence, bool) {
	// Use the authenticated server clock calibrated at connect. Clamp future
	// values and give neither a buffered frame nor clock error a new lease.
	serverNow := now.Add(e.offset).UnixMilli()
	if issued <= 0 || issued > serverNow+100 || issued < serverNow-edgeStateStreamTimeout.Milliseconds() {
		return edgeStateFence{}, false
	}
	age := time.Duration(max(serverNow-issued, 0)) * time.Millisecond
	started := now.Add(-age - edgeStateClockMargin)
	e.mu.RLock()
	defer e.mu.RUnlock()
	if started.Before(e.nativeChangedAt) {
		return edgeStateFence{}, false
	}
	fence := edgeStateFence{startedAt: started, nativeGeneration: e.nativeGeneration}
	if e.remote.Active && now.Before(e.deadline) {
		fence.priorDeadline = e.deadline
	}
	return fence, true
}

func (e *edgeClient) streamRosterFits(now time.Time) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.standaloneStream {
		// Only a fresh authenticated party view starts a subscription.
		// During solo play retain the lower idle polling rate.
		return e.remote.Active && now.Before(e.deadline) && len(e.remote.Peers) > 0 &&
			len(e.remote.Peers) <= e.streamPeerLimit()
	}
	// The ordinary poller replaces e.remote while push is unavailable.
	// A stale, larger view cannot permanently silence resubscription.
	return !e.remote.Active || !now.Before(e.deadline) || len(e.remote.Peers) <= e.streamPeerLimit()
}

func (e *edgeClient) streamPeerLimit() int {
	if e.partyStateStream {
		return 3
	}
	return 1
}

func (e *edgeClient) runEdgeStateStream(ctx context.Context, published chan<- edgePushedState) {
	for ctx.Err() == nil {
		retry := 3 * time.Second
		if e.streamRosterFits(time.Now()) {
			busy, rotated := e.readEdgeStateStream(ctx, published)
			if busy {
				// A full relay still serves signed polling. Avoid extra
				// subscriptions from every waiting party every three seconds.
				retry = 15 * time.Second
			} else if rotated {
				retry = 50*time.Millisecond + time.Duration(e.cfg.Grant.Member%11)*15*time.Millisecond
			}
			select {
			case <-ctx.Done():
				return
			case published <- edgePushedState{}:
			}
		} else if e.standaloneStream {
			// Local-only roster check. Failed HTTP attempts still back off.
			retry = 250 * time.Millisecond
		}
		if pushSpreadEnabled && e.cfg.peerOnly && retry >= time.Second {
			retry += time.Duration(e.cfg.Grant.Member%17) * 20 * time.Millisecond
		}
		delay := time.NewTimer(retry)
		select {
		case <-ctx.Done():
			delay.Stop()
			return
		case <-delay.C:
		}
	}
}

func (e *edgeClient) readEdgeStateStream(parent context.Context, published chan<- edgePushedState) (busy, rotated bool) {
	started := time.Now()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	watchdog := time.AfterFunc(edgeStateStreamTimeout, cancel)
	defer watchdog.Stop()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(e.cfg.Relay, "/")+edgeStateStreamPath, nil)
	if err != nil {
		return
	}
	signRequestAt(request, nil, derive(e.secret, "product/edge-http"), "edge-v1", time.Now().Add(e.offset))
	request.Header.Set("X-Relay-Member", fmt.Sprint(e.cfg.Grant.Member))
	request.Header.Set("X-Relay-Session", fmt.Sprint(e.cfg.Grant.Session))
	e.setStateCapabilities(request.Header)
	profile := edgeStateStreamProfile
	if e.partyStateStream {
		profile = partyStreamProfile
	}
	request.Header.Set(edgeStateStreamHeader, profile)
	if pushSpreadEnabled && e.cfg.peerOnly {
		request.Header.Set(rotationHeader, "v1")
	}

	client := *e.http
	client.Timeout = 0 // The watchdog bounds each frame, including setup.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(request)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable && e.standaloneStream {
		return true, false
	}
	if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 || resp.TLS == nil ||
		resp.TLS.NegotiatedProtocol != "h2" || resp.Header.Get(edgeStateStreamHeader) != profile ||
		resp.Header.Get("Content-Type") != "application/x-ndjson" || resp.Header.Get("Cache-Control") != "no-store" {
		return
	}

	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(make([]byte, 4096), 32*1024)
	var view remoteView
	var last int64
	for lines.Scan() {
		var frame stateStreamFrame
		if strictJSON(lines.Bytes(), &frame) != nil || frame.Issued <= last || (last == 0 && frame.Update == nil) {
			return
		}
		if frame.Update != nil {
			view = remoteView{}
			if strictJSON(frame.Update.View, &view) != nil || len(view.Peers) > e.streamPeerLimit() {
				return
			}
			e.applyStateCapabilities(&view, frame.Update.Policies)
			// A fresh stream only authorizes its own snapshots.
			view.cacheRoutes = true
		}
		last = frame.Issued
		if !watchdog.Stop() {
			return
		}
		watchdog.Reset(edgeStateStreamTimeout)
		select {
		case <-ctx.Done():
			return
		case published <- edgePushedState{issued: last, view: view}:
		}
	}
	return false, pushSpreadEnabled && e.cfg.peerOnly && ctx.Err() == nil && plannedRotation(resp, time.Since(started), last, lines.Err())
}

const rotationHeader = "X-Relay-Stream-Rotation"

func plannedRotation(resp *http.Response, elapsed time.Duration, last int64, scanErr error) bool {
	return scanErr == nil && last > 0 && elapsed >= 115*time.Second && len(resp.Trailer.Values(rotationHeader)) == 1 && resp.Trailer.Get(rotationHeader) == "v1"
}
