package main

import (
	ordered "90us.local/ordered-reliable"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gorilla/websocket"
	"io"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type service struct {
	peerRecovery                         bool
	peerOnly                             bool
	peerOnlyBlocks                       peerOnlyBlocks
	directCutEnabled                     bool
	directCutCount                       atomic.Uint64
	directRecoveryShadow                 atomic.Bool
	directRetryStarted, directRetryReady atomic.Uint64
	controlTraffic                       controlBodyTraffic
	peerMetrics                          peerHealth
	registry                             *registry
	control                              []byte
	guard                                *requestGuard
	rejected, forwarded, congested       atomic.Uint64
	closing                              atomic.Bool
	admission                            admission
	inflight                             chan struct{}
	stateStreams                         chan struct{}
	udp                                  *relayUDP
	nativeDropped, nativePartial         atomic.Uint64
	nativeDropReason                     [nativeDropReasonCount]atomic.Uint64
	nativeQueueReason                    [queueReasonCount]atomic.Uint64
	nativeIngressReason                  [nativeIngressReasonCount]atomic.Uint64
	nativeRevokedBeforeWrite             atomic.Uint64
	payloadAudit                         *payloadAudit
	scopedAudit                          scopedNativeAudit
	edgeHTTPSHTTP2                       bool
	directParty                          *directController
	independentControl                   bool
	orderedReliable                      bool
	managedStandbyLarge                  bool
	partyStateStream                     bool
	standaloneStream                     bool
	probeDropped                         atomic.Uint64
	edgeStateBytes, edgeStateWire        atomic.Uint64
	edgeStateStreamFrames                atomic.Uint64
	nativeForwarded                      atomic.Uint64
}

const edgeStateCacheHeader = "X-Relay-State-Tag"
const edgeStateCachePolicy = "route-v1"

func newService(key []byte, max int) *service {
	return &service{registry: newRegistry(key, max), control: key, guard: newRequestGuard(4096), inflight: make(chan struct{}, 64), stateStreams: make(chan struct{}, 32)}
}
func response(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

var edgeStateGzip = sync.Pool{New: func() any {
	writer, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return writer
}}

func (v *service) writeEdgeState(w http.ResponseWriter, r *http.Request, raw []byte) {
	v.edgeStateBytes.Add(uint64(len(raw)))
	if len(raw) >= 256 {
		w.Header().Set("Vary", "Accept-Encoding")
		// Go's edge client sends this exact value and transparently decodes it.
		if r.Header.Get("Accept-Encoding") == "gzip" {
			var compressed bytes.Buffer
			writer := edgeStateGzip.Get().(*gzip.Writer)
			writer.Reset(&compressed)
			_, writeErr := writer.Write(raw)
			closeErr := writer.Close()
			writer.Reset(io.Discard)
			edgeStateGzip.Put(writer)
			if writeErr == nil && closeErr == nil && compressed.Len() < len(raw) {
				w.Header().Set("Content-Encoding", "gzip")
				raw = compressed.Bytes()
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	written, _ := w.Write(raw)
	v.edgeStateWire.Add(uint64(written))
}
func uniqueJSON(d *json.Decoder, depth int) error {
	if depth > 16 {
		return errors.New("JSON nesting limit")
	}
	t, e := d.Token()
	if e != nil {
		return e
	}
	open, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	if open == '{' {
		seen := map[string]bool{}
		for d.More() {
			key, e := d.Token()
			if e != nil {
				return e
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return errors.New("duplicate JSON key")
			}
			seen[name] = true
			if len(seen) > 4096 {
				return errors.New("JSON object limit")
			}
			if e = uniqueJSON(d, depth+1); e != nil {
				return e
			}
		}
	} else if open == '[' {
		count := 0
		for d.More() {
			count++
			if count > 4096 {
				return errors.New("JSON array limit")
			}
			if e = uniqueJSON(d, depth+1); e != nil {
				return e
			}
		}
	} else {
		return errors.New("invalid JSON delimiter")
	}
	_, e = d.Token()
	return e
}
func strictJSON(raw []byte, v any) error {
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || trim[0] != '{' {
		return errors.New("JSON object required")
	}
	scan := json.NewDecoder(bytes.NewReader(raw))
	if e := uniqueJSON(scan, 0); e != nil {
		return e
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return e
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return errors.New("trailing request value")
	}
	return nil
}
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	return io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
}
func isAuthenticatedEdgeControl(path string) bool {
	switch path {
	case "/v1/edge/state", "/v1/edge/report", "/v1/edge/transport-failed",
		"/v1/edge/udp/prepare", "/v1/edge/udp/confirm", "/v1/edge/udp/select", udpGuardedRenewPath, directSignalPath, directRecoveryPath, edgeStateStreamPath:
		return true
	}
	return false
}

func (v *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if v.closing.Load() {
		response(w, 503, map[string]any{"error": "service stopping"})
		return
	}
	if r.TLS == nil {
		response(w, 400, map[string]any{"error": "TLS required"})
		return
	}
	if !v.admission.accept(r.RemoteAddr, time.Now()) {
		w.Header().Set("Connection", "close")
		response(w, 429, map[string]any{"error": "request admission limit"})
		return
	}
	edgeControl := isAuthenticatedEdgeControl(r.URL.Path) ||
		(v.independentControl && r.URL.Path == independentControlKeepPath)
	if r.ProtoMajor != 1 && (r.ProtoMajor != 2 || !v.edgeHTTPSHTTP2 || !edgeControl) {
		response(w, http.StatusMisdirectedRequest, map[string]any{"error": "HTTP/1.1 required for this route"})
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v1/clock" && r.URL.RawQuery == "" {
		response(w, 200, map[string]any{"server_ms": time.Now().UnixMilli()})
		return
	}
	if r.URL.Path == "/v1/edge" && r.Method == http.MethodGet {
		v.websocket(w, r)
		return
	}
	holding := false
	defer func() {
		if holding {
			<-v.inflight
		}
	}()
	select {
	case v.inflight <- struct{}{}:
		holding = true
	default:
		response(w, 503, map[string]any{"error": "request capacity"})
		return
	}
	switch r.URL.Path {
	case directSignalPath, directRecoveryPath:
		r.Body = http.MaxBytesReader(w, r.Body, directSignalLimit)
	case udpGuardedRenewPath:
		r.Body = http.MaxBytesReader(w, r.Body, 512)
	case edgeStateStreamPath:
		r.Body = http.MaxBytesReader(w, r.Body, 0)
	}
	body, e := readBody(w, r)
	w = v.controlTraffic.track(w, r.URL.Path, len(body))
	if e != nil {
		response(w, 413, map[string]any{"error": "bounded request required"})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/v1/control/") {
		if e = v.guard.verify(r, body, v.control, "control-v1", time.Now()); e != nil {
			v.rejected.Add(1)
			response(w, 401, map[string]any{"error": "control authentication required"})
			return
		}
		v.controlRequest(w, r, body)
		return
	}
	if edgeControl {
		id, e1 := strconv.ParseUint(r.Header.Get("X-Relay-Member"), 10, 32)
		sid, e2 := strconv.ParseUint(r.Header.Get("X-Relay-Session"), 10, 64)
		s := v.registry.lookup(uint32(id))
		if e1 != nil || e2 != nil || s == nil || !s.edgeControlAlive(time.Now()) || s.grant.Session != sid || s.guard.verify(r, body, derive(s.secret, "product/edge-http"), "edge-v1", time.Now()) != nil {
			response(w, 401, map[string]any{"error": "edge authentication required"})
			return
		}
		if r.ProtoMajor == 2 && !s.edgeHTTPSHTTP2 {
			response(w, http.StatusMisdirectedRequest, map[string]any{"error": "edge HTTPS profile required"})
			return
		}
		if r.URL.Path == edgeStateStreamPath {
			<-v.inflight
			holding = false
			v.serveStateStream(w, r, s, body)
			return
		}
		if r.URL.Path == independentControlKeepPath {
			v.keepEdgeControl(w, r, s, body)
			return
		}
		if r.URL.Path == directRecoveryPath {
			v.directRecoveryHTTP(w, r, s, body)
			return
		}
		if r.URL.Path == directSignalPath {
			v.directSignal(w, r, s, body)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/edge/udp/") {
			v.udpControl(w, r, s, body)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/edge/state" {
			raw, idle, _ := v.edgeStateResponse(w.Header(), r.Header, s)
			cacheRoutes := r.Header.Get(edgeStateCacheHeader) == edgeStateCachePolicy
			cacheIdle := idle && r.Header.Get("If-None-Match") != ""
			if cacheRoutes || cacheIdle {
				sum := sha256.Sum256(raw)
				if cacheRoutes {
					// A change in probe mode must invalidate the cached view even when the routes match.
					w.Header().Set(edgeStateCacheHeader, edgeStateCachePolicy)
					policies, _ := json.Marshal(w.Header())
					sum = sha256.Sum256(append(policies, raw...))
				}
				tag := fmt.Sprintf("%q", base64.RawURLEncoding.EncodeToString(sum[:12]))
				w.Header().Set("ETag", tag)
				if r.Header.Get("If-None-Match") == tag {
					w.Header().Set("Cache-Control", "no-store")
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
			v.writeEdgeState(w, r, raw)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/edge/transport-failed" {
			var path pathView
			if strictJSON(body, &path) != nil || path.Scope == 0 || path.Epoch == 0 || path.Revision == 0 {
				response(w, 400, map[string]any{"error": "invalid transport failure"})
				return
			}
			response(w, 200, map[string]any{"accepted": s.failTransport(path)})
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/edge/report" {
			var report nativeReport
			if strictJSON(body, &report) != nil || len(report.Peers) > 10 {
				response(w, 400, map[string]any{"error": "invalid native report"})
				return
			}
			seen := map[uint32]bool{}
			seenSlots := map[uint32]bool{}
			for _, p := range report.Peers {
				if p.Slot >= 10 || p.Key == 0 || seen[p.Key] || seenSlots[p.Slot] || p.State > 3 || (p.Confirmed && p.State != 0) {
					response(w, 400, map[string]any{"error": "invalid native peer view"})
					return
				}
				seen[p.Key] = true
				seenSlots[p.Slot] = true
			}
			if len(report.Verified) > 3 {
				response(w, 400, map[string]any{"error": "invalid capability view"})
				return
			}
			for size, age := range report.Verified {
				limit := activeProbeAge
				if size == udpLargeProbeSize {
					limit = udpExtendedLargeAge
				}
				if (size != 64 && size != 512 && size != udpLargeProbeSize) || age < 0 || age > limit.Milliseconds() {
					response(w, 400, map[string]any{"error": "expired capability evidence"})
					return
				}
			}
			v.registry.mu.Lock()
			if report.Installed > v.registry.view || report.Actor >= 65535 {
				v.registry.mu.Unlock()
				response(w, 400, map[string]any{"error": "invalid installed native view"})
				return
			}
			if report.Verified[udpLargeProbeSize] > activeProbeAge.Milliseconds() {
				a := v.registry.authority
				a.mu.RLock()
				mine := a.members[s.grant.Member]
				now := time.Now()
				valid := a.establishedUDPBudget && mine.Active && now.Before(a.expires) &&
					now.Sub(a.heartbeat) < 3*time.Second
				if valid {
					path := s.transport(mine.Scope, mine.Epoch, now)
					valid = (s.udp != nil && s.udp.budgetedPath(now, path) &&
						(report.Verified[udpLargeProbeSize] <= udpBudgetLargeAge.Milliseconds() || s.extendedUDPCapable.Load())) ||
						(report.Verified[udpLargeProbeSize] <= udpBudgetLargeAge.Milliseconds() &&
							v.registry.budgetWSSLocked(s, mine, path, report, now))
				}
				a.mu.RUnlock()
				if !valid {
					delete(report.Verified, udpLargeProbeSize)
				}
			}
			s.report.At = time.Now().UnixMilli()
			s.report.Native = report
			v.reportKeepLocked(w, r, s)
			v.registry.mu.Unlock()
			response(w, 200, map[string]any{"ok": true})
			return
		}
	}
	response(w, 404, map[string]any{"error": "route not found"})
}
func (v *service) controlRequest(w http.ResponseWriter, r *http.Request, body []byte) {
	reg := v.registry
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/control/session":
		var request sessionRequest
		if strictJSON(body, &request) != nil {
			response(w, 400, map[string]any{"error": "invalid session request"})
			return
		}
		grant, e := reg.issue(request, time.Now())
		if e != nil {
			response(w, 409, map[string]any{"error": e.Error()})
			return
		}
		response(w, 201, grant)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/control/revoke":
		var request struct {
			Member uint32 `json:"member_id"`
		}
		if strictJSON(body, &request) != nil || request.Member == 0 {
			response(w, 400, map[string]any{"error": "invalid revocation"})
			return
		}
		reg.mutation.Lock()
		reg.revoke(request.Member)
		reg.mutation.Unlock()
		response(w, 200, map[string]any{"revoked": request.Member, "purge_before_ack": true})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/control/bind":
		var request struct {
			Member  uint32  `json:"member_id"`
			Binding binding `json:"binding"`
		}
		if strictJSON(body, &request) != nil {
			response(w, 400, map[string]any{"error": "invalid binding"})
			return
		}
		if e := reg.bind(request.Member, request.Binding); e != nil {
			response(w, 409, map[string]any{"error": e.Error()})
			return
		}
		response(w, 200, map[string]any{"bound": request.Member})
	case r.Method == http.MethodPut && (r.URL.Path == "/v1/control/routes" || r.URL.Path == idleProbeRoute || r.URL.Path == udpBudgetRoute):
		var snapshot Snapshot
		var warm []uint32
		var parseErr error
		if r.URL.Path == idleProbeRoute || r.URL.Path == udpBudgetRoute {
			var request struct {
				Snapshot Snapshot         `json:"snapshot"`
				Warm     []uint32         `json:"warm_probe_members"`
				Town     []uint32         `json:"peer_town_members,omitempty"`
				Combat   []peerRoomMember `json:"peer_wss_members,omitempty"`
				SourceOK bool             `json:"peer_udp_source,omitempty"`
				Rooms    []peerRoomMember `json:"peer_room_members,omitempty"`
				Batch    []uint32         `json:"peer_batch_members,omitempty"`
			}
			parseErr = strictJSON(body, &request)
			snapshot, warm = request.Snapshot, request.Warm
			snapshot.idleProbePolicy = true
			snapshot.establishedUDPBudget = r.URL.Path == udpBudgetRoute
			if v.peerOnly && v.peerRecovery && len(request.Town) > 0 && len(request.Town) <= 512 {
				snapshot.town = make(map[uint32]bool, len(request.Town))
				for _, id := range request.Town {
					snapshot.town[id] = true
				}
			}
			if v.peerOnly && v.peerRecovery && (request.Rooms != nil || request.Batch != nil || request.Combat != nil) {
				if !snapshot.setMediaGate(request.Rooms, request.Batch) || !snapshot.combatBatch(request.Combat) {
					v.peerMetrics.add("media_gate_invalid_snapshots")
				} else {
					snapshot.mediaGate.sourceOK = request.SourceOK
				}
			}
			if warm == nil {
				parseErr = errors.New("missing warm probe members")
			}
		} else {
			parseErr = strictJSON(body, &snapshot)
		}
		if parseErr != nil || len(warm) > 512 || len(snapshot.Members) > reg.max || len(snapshot.Pending) > reg.max || len(snapshot.Members)+len(snapshot.Pending) > 512 {
			response(w, 400, map[string]any{"error": "invalid bounded snapshot"})
			return
		}
		reg.mutation.Lock()
		defer reg.mutation.Unlock()
		snapshot.warmProbeMembers = make(map[uint32]bool, len(warm))
		for _, id := range warm {
			s := reg.lookup(id)
			// A just-closed member cannot be warmed. Its departure must not
			// also prevent the regular authority heartbeat for other parties.
			if s != nil && !s.closed.Load() && s.owner.Actor != 0 && s.owner.Key != 0 {
				snapshot.warmProbeMembers[id] = true
			}
		}
		counts := map[uint64]int{}
		for _, m := range append(append([]Member{}, snapshot.Members...), snapshot.Pending...) {
			s := reg.lookup(m.ID)
			if s == nil || s.closed.Load() || s.owner.Actor == 0 || s.owner.Key == 0 {
				response(w, 409, map[string]any{"error": "route member has no current native binding"})
				return
			}
		}
		for _, m := range snapshot.Members {
			counts[m.Scope]++
			if counts[m.Scope] > 4 {
				response(w, 409, map[string]any{"error": "scope exceeds four actual native members"})
				return
			}
		}
		pendingCounts := map[uint64]int{}
		for _, m := range snapshot.Pending {
			pendingCounts[m.Scope]++
			if pendingCounts[m.Scope] > 4 {
				response(w, 409, map[string]any{"error": "pending scope exceeds four members"})
				return
			}
		}
		for _, group := range [][]Member{snapshot.Members, snapshot.Pending} {
			channels := map[uint64]uint32{}
			keys := map[[2]uint64]bool{}
			actors := map[[2]uint64]bool{}
			for _, m := range group {
				s := reg.lookup(m.ID)
				prior := channels[m.Scope]
				if prior != 0 && prior != s.owner.Channel {
					response(w, 409, map[string]any{"error": "scope spans native channels"})
					return
				}
				channels[m.Scope] = s.owner.Channel
				key := [2]uint64{m.Scope, uint64(s.owner.Key)}
				actor := [2]uint64{m.Scope, uint64(s.owner.Actor)}
				if keys[key] || actors[actor] {
					response(w, 409, map[string]any{"error": "duplicate native identity in scope"})
					return
				}
				keys[key] = true
				actors[actor] = true
			}
		}
		before := reg.authority.ack()
		if e := reg.authority.apply(snapshot, time.Now()); e != nil {
			response(w, 409, map[string]any{"error": e.Error()})
			return
		}
		v.cancelChangedPeerTrials()
		after := reg.authority.ack()
		if !reflect.DeepEqual(before["members"], after["members"]) || !reflect.DeepEqual(before["pending"], after["pending"]) {
			reg.mu.Lock()
			reg.view++
			reg.mu.Unlock()
		}
		response(w, 200, v.statusFor([]uint32{}))
	case r.URL.Path == scopedNativeAuditRoute:
		v.scopedNativeAuditRequest(w, r, body)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/control/status":
		var request struct {
			Members      []uint32 `json:"member_ids"`
			TrafficAfter *uint64  `json:"traffic_v1,omitempty"`
		}
		if strictJSON(body, &request) != nil || request.Members == nil || len(request.Members) > 16 {
			response(w, 400, map[string]any{"error": "bounded status page required"})
			return
		}
		if request.TrafficAfter != nil {
			if len(request.Members) != 0 {
				response(w, 400, map[string]any{"error": "traffic cursor requires empty member list"})
				return
			}
			response(w, 200, v.trafficPage(*request.TrafficAfter))
			return
		}
		seen := map[uint32]bool{}
		for _, id := range request.Members {
			if id == 0 || seen[id] {
				response(w, 400, map[string]any{"error": "invalid status member"})
				return
			}
			seen[id] = true
		}
		response(w, 200, v.statusFor(request.Members))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/control/status":
		response(w, 200, v.status())
	default:
		response(w, 404, map[string]any{"error": "control route not found"})
	}
}
func (v *service) status() map[string]any {
	return v.statusFor(nil)
}
func (v *service) statusFor(ids []uint32) map[string]any {
	reg := v.registry
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	sessions := []map[string]any{}
	var packetLinks, packedIn, packedOut, savedOut uint64
	var refLinks, refIn, refOut, refSaved uint64
	for id, s := range reg.byID {
		if w := s.wssRepetition; ids == nil && w != nil && w.packetDeflate && s.connected.Load() && !s.closed.Load() {
			packetLinks++
			packedIn += w.packedReceived.Load()
			packedOut += w.packedSent.Load()
			savedOut += w.packetBytesSaved.Load()
			if w.referenceDeflate {
				refLinks++
				refIn += w.packedRefReceived.Load()
				refOut += w.packedRefSent.Load()
				refSaved += w.packedRefSaved.Load()
			}
		}
		if ids != nil {
			found := false
			for _, allowed := range ids {
				if allowed == id {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		sizes := map[int]int64{}
		for size, at := range s.report.Probe {
			sizes[size] = at
		}
		now := time.Now()
		var udpSelected, udpVerifying bool
		if s.udp != nil {
			udpSelected, udpVerifying = s.udp.routeStatus(now)
		}
		reg.authority.mu.RLock()
		mine := reg.authority.members[id]
		path := s.transport(mine.Scope, mine.Epoch, now)
		idleProbe := s.idleProbeCapable.Load() && reg.authority.idleProbesLocked(id, now)
		udpStandby := !(s.peerOnly && s.peerRecovery) && s.udpStandbyCapable.Load() && !udpSelected && mine.Active && path.Mode == "wss" && !path.Failed &&
			now.Before(reg.authority.expires) && now.Sub(reg.authority.heartbeat) < 3*time.Second
		udpBudget := reg.authority.establishedUDPBudget && s.udp != nil && s.udp.budgetedPath(now, path)
		budgetWSS := reg.budgetWSSLocked(s, mine, path, s.report.Native, now)
		reg.authority.mu.RUnlock()
		sessions = append(sessions, map[string]any{"member_id": id, "control_alive": s.edgeControlAlive(now), "peer_only": s.peerOnly, "binding": s.owner, "connected": s.connected.Load(), "closed": s.closed.Load(), "native_report_at_ms": s.report.At, "native": s.report.Native, "probe_received_sizes_ms": sizes, "congested": s.q.failed(), "udp_selected": udpSelected, "udp_verifying": udpVerifying && !idleProbe, "udp_standby": udpStandby, "udp_probe_budget": udpBudget, "udp_extended_budget": udpBudget && s.extendedUDPCapable.Load(), "transport": path, "idle_probe": idleProbe, "wss_probe_budget": budgetWSS})
	}
	ack := reg.authority.ack()
	if ids != nil {
		delete(ack, "members")
		delete(ack, "pending")
	}
	result := map[string]any{"boot": reg.boot, "route_view": reg.view, "sessions": sessions, "authority": ack, "rejected": v.rejected.Load(), "forwarded": v.forwarded.Load(), "congested": v.congested.Load(), "reassembly_bytes": reg.assemblyBudget.bytes.Load(), "queued_bytes": reg.queueBudget.bytes.Load()}
	result["idle_probe_v1"] = true
	result["direct_party_peer_only"] = v.peerOnly
	result["peer_town_upgrade_v1"] = v.peerOnly && v.peerRecovery
	result["peer_media_gate_v1"] = v.peerOnly && v.peerRecovery
	result["peer_wss_batch_v1"] = v.peerOnly && v.peerRecovery
	result["peer_udp_source_v1"] = v.peerOnly && v.peerRecovery
	result["peer_only_blocked"] = v.peerOnlyStatus()
	if ids == nil {
		result["party_media_traffic_v1"] = true
		result["peer_health_v1"] = v.peerHealthLocked(time.Now())
		result["peer_auto_v1"] = v.directParty != nil && v.directParty.autoPeer
		result["peer_public_udp_enabled"] = v.directParty != nil && v.directParty.publicUDP && v.udp != nil
		result["peer_exact_lan_wss_enabled"] = v.directParty != nil && v.directParty.allowLANWSS
		result["peer_retry_readiness"] = map[string]any{"enabled": v.directRecoveryShadow.Load(), "started": v.directRetryStarted.Load(), "both_ready": v.directRetryReady.Load(), "media_switch": v.directCutEnabled, "switched": v.directCutCount.Load()}
		// Active connection counters only. A reconnect starts a new interval.
		result["wss_packet_deflate_v1"] = map[string]uint64{"active_links": packetLinks, "packed_in": packedIn, "encoded_out": packedOut, "encoded_saved_out": savedOut}
		result["wss_reference_deflate_v1"] = map[string]uint64{"active_links": refLinks, "packed_in": refIn, "encoded_out": refOut, "incremental_saved_out": refSaved}
		result["edge_standalone_party_stream_v1"] = v.edgeHTTPSHTTP2 && v.standaloneStream
	}
	result["direct_same_host_pilot"] = !v.peerOnly && v.directParty != nil && v.directParty.pilotAccounts != nil
	result["established_udp_budget_v1"] = true
	result["udp_guarded_renew_v1"] = v.udp != nil
	result["managed_wss_ordered_reliable_v7"] = v.orderedReliable
	result["managed_standby_large_probe_v1"] = v.managedStandbyLarge && v.udp != nil
	result["edge_state_body_bytes"] = v.edgeStateBytes.Load()
	result["edge_state_wire_body_bytes"] = v.edgeStateWire.Load()
	result["edge_state_stream_v1"] = v.edgeHTTPSHTTP2 && v.independentControl &&
		v.directParty != nil && (v.peerOnly || v.directParty.pilotAccounts != nil)
	result["edge_state_streams"] = len(v.stateStreams)
	result["edge_state_stream_frames"] = v.edgeStateStreamFrames.Load()
	result["native_dropped"] = v.nativeDropped.Load()
	result["native_partial"] = v.nativePartial.Load()
	dropDetail := map[string]uint64{}
	for reason, label := range nativeDropLabels {
		dropDetail[label] = v.nativeDropReason[reason].Load()
	}
	result["native_drop_detail"] = dropDetail
	result["native_queue_detail"] = v.nativeQueueSummary()
	result["native_ingress_detail"] = v.nativeIngressSummary()
	result["native_revoked_before_write"] = v.nativeRevokedBeforeWrite.Load()
	result["native_queue_purged"] = reg.purgedNative.Load()
	if v.payloadAudit != nil {
		result["udp_payload_audit"] = v.payloadAudit.summary()
	}
	result["probe_dropped"] = v.probeDropped.Load()
	if v.udp != nil {
		result["udp_received"] = v.udp.received.Load()
		result["udp_sent"] = v.udp.sent.Load()
		if ids == nil {
			result["udp_rejected"], result["udp_rejected_detail"] = v.udp.rejectionSummary()
		} else {
			result["udp_rejected"] = v.udp.rejected.Load()
		}
		result["udp_limited"] = v.udp.limited.Load()
		result["udp_native_received"] = v.udp.nativeReceived.Load()
		result["udp_native_sent"] = v.udp.nativeSent.Load()
		result["udp_prepare_issued"] = v.udp.prepareIssued.Load()
		result["udp_challenge_seen"] = v.udp.challengeSeen.Load()
		result["udp_challenge_replied"] = v.udp.challengeReplied.Load()
		result["udp_endpoint_confirmed"] = v.udp.confirmed.Load()
	}
	return result
}
func (v *service) edgeStateResponse(headers, request http.Header, s *relaySession) ([]byte, bool, int) {
	capable := request.Get(idleProbeHeader) == "idle-v1"
	s.idleProbeCapable.Store(capable)
	standby := v.udp != nil && request.Get(udpStandbyHeader) == udpStandbyPolicy
	s.udpStandbyCapable.Store(standby)
	s.wssProbeCapable.Store(request.Get(wssProbeHeader) == wssProbePolicy)
	extended := v.udp != nil && request.Get(udpExtendedHeader) == udpExtendedPolicy
	s.extendedUDPCapable.Store(extended)
	if extended {
		headers.Set(udpExtendedHeader, udpExtendedPolicy)
	}
	if v.udp != nil && request.Get(udpGuardedRenewHeader) == udpGuardedRenewPolicy {
		headers.Set(udpGuardedRenewHeader, udpGuardedRenewPolicy)
	}
	state, pauseUDP, budgetState, budgetWSS, legacyOnly := v.edgeState(s)
	if budgetWSS {
		headers.Set(wssProbeHeader, wssProbePolicy)
	}
	if standby && pauseUDP {
		headers.Set(udpStandbyHeader, udpStandbyPolicy)
		if legacyOnly && request.Get(legacyOnlyHeader) == legacyOnlyPolicy {
			headers.Set(legacyOnlyHeader, legacyOnlyPolicy)
		}
	}
	if budgetState != "" && request.Get(udpBudgetHeader) == udpBudgetPolicy {
		headers.Set(udpBudgetHeader, budgetState)
	}
	if capable && v.registry.authority.idleProbes(s.grant.Member, time.Now()) {
		headers.Set(idleProbeHeader, "idle-v1")
	} else if extended && request.Get(warmProbeHeader) == warmProbePolicy &&
		state["active"] == false && v.registry.authority.warmProbeAllowed(s.grant.Member, time.Now()) {
		headers.Set(warmProbeHeader, warmProbePolicy)
	}
	if v.udp != nil && request.Get(steadyUDPProbeHeader) == steadyUDPProbePolicy {
		headers.Set(steadyUDPProbeHeader, steadyUDPProbePolicy)
	}
	raw, _ := json.Marshal(state)
	idle := headers.Get(idleProbeHeader) == "idle-v1" && state["active"] == false && state["transport"].(pathView).Scope == 0
	return raw, idle, len(state["peers"].([]map[string]any))
}

const legacyOnlyHeader = "X-Relay-Fixed-WSS"
const legacyOnlyPolicy = "legacy-peers-v1"

func (v *service) edgeState(s *relaySession) (map[string]any, bool, string, bool, bool) {
	reg := v.registry
	now := time.Now()
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	peers := []map[string]any{}
	reg.authority.mu.RLock()
	defer reg.authority.mu.RUnlock()
	mine, found := reg.authority.members[s.grant.Member]
	// Only a roster with no possible managed pair can idle its standby
	// socket. Never infer this from the shared WSS leg alone.
	legacyOnly := s.directWire
	valid := found && mine.Active && now.Before(reg.authority.expires) && now.Sub(reg.authority.heartbeat) < 3*time.Second
	path := pathView{}
	if valid {
		path = s.transport(mine.Scope, mine.Epoch, now)
		valid = !path.Failed
	}
	if valid {
		for id, m := range reg.authority.members {
			if id == mine.ID || !m.Active || m.Scope != mine.Scope || m.Epoch != mine.Epoch {
				continue
			}
			p := reg.byID[id]
			if p == nil || p.closed.Load() || !p.connected.Load() || p.directWire || p.directSource.IsValid() || reg.authority.pending[id].ID != 0 {
				legacyOnly = false
			}
			if p != nil && !p.closed.Load() {
				peers = append(peers, map[string]any{"member_id": id, "character_id": p.owner.Actor, "native_key": p.owner.Key, "virtual_ip": virtualIP(id), "virtual_port": 31000, "scope": m.Scope, "epoch": m.Epoch})
			}
		}
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i]["member_id"].(uint32) < peers[j]["member_id"].(uint32) })
	udpEndpoint := ""
	if v.udp != nil {
		udpEndpoint = v.udp.public
	}
	pauseUDP := valid && path.Mode == "wss" && reg.authority.pending[s.grant.Member].ID == 0
	budget := ""
	if valid && v.udp != nil && path.Mode == "udp" && reg.authority.establishedUDPBudget {
		budget = udpBudgetPolicy
		if reg.authority.pending[s.grant.Member].ID != 0 {
			budget = udpBudgetPreparing
		}
	}
	return map[string]any{"boot": reg.boot, "member_id": s.grant.Member, "binding": s.owner, "route_view": reg.view, "active": valid, "peers": peers, "lease_ms": 750, "udp_endpoint": udpEndpoint, "transport": path}, pauseUDP, budget, reg.budgetWSSLocked(s, mine, path, s.report.Native, now), legacyOnly && pauseUDP && len(peers) > 0
}
func virtualIP(id uint32) string {
	n := id - 1
	return "198." + strconv.Itoa(18+int(n/64516)) + "." + strconv.Itoa(1+int(n/254%254)) + "." + strconv.Itoa(1+int(n%254))
}
func (v *service) websocket(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" || r.URL.RawQuery != "" || r.Header.Get("Sec-WebSocket-Protocol") != "90us-rlv2-v1" {
		response(w, 400, map[string]any{"error": "native edge protocol required"})
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	s, e := v.registry.redeem(token, time.Now())
	if e != nil {
		response(w, 401, map[string]any{"error": "single-use authorization required"})
		return
	}
	upgrade := websocket.Upgrader{ReadBufferSize: 1400, WriteBufferSize: 1400, Subprotocols: []string{"90us-rlv2-v1"}, CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}
	headers := http.Header{}
	s.compactUDP = r.Header.Get(compactUDPHeader) == compactUDPPolicy
	if s.compactUDP {
		headers.Set(compactUDPHeader, compactUDPPolicy)
	}
	s.edgeHTTPSHTTP2 = v.edgeHTTPSHTTP2 && r.Header.Get(edgeHTTPSProfileHeader) == edgeHTTPSHTTP2Profile
	if s.edgeHTTPSHTTP2 {
		headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
	}
	var negotiatedDirectSource, negotiatedDirectIngress netip.Addr
	var negotiatedDirectWSS, negotiatedDirectLAN bool
	v.registry.mu.RLock()
	account := s.owner.Account
	v.registry.mu.RUnlock()
	opted := v.peerOnlyOffer(r, account)
	signalProfile := r.Header.Get(directSignalHeader)
	if (!v.peerOnly || opted) && v.directParty != nil && len(r.Header.Values(directSignalHeader)) == 1 &&
		(signalProfile == directSignalProfile || signalProfile == directLANProfile) {
		var source netip.Addr
		var ok bool
		if signalProfile == directLANProfile {
			if s.edgeHTTPSHTTP2 && r.TLS != nil && r.Header.Get(directLANHeader) == directLANProfile && len(r.Header.Values(directLANHeader)) == 1 {
				source, ok = v.directParty.exactLANSource(account, r.RemoteAddr)
				negotiatedDirectLAN = ok
			}
		} else if opted && len(r.Header.Values(directLANHeader)) == 0 && directTransportIP(r.RemoteAddr).IsValid() {
			// Never treat a self-claimed LAN/public IP as a verified candidate.
			source, ok = directWSSLoopback, true
		} else if !v.peerOnly && len(r.Header.Values(directLANHeader)) == 0 && (v.directParty.lanEndpoints == nil || v.directParty.pilotAccounts != nil) {
			source, ok = v.directParty.candidateSource(account, r.RemoteAddr)
		}
		if ok {
			if negotiatedDirectLAN {
				headers.Set(directLANHeader, directLANProfile)
			}
			negotiatedDirectSource = source
			negotiatedDirectIngress = directTransportIP(r.RemoteAddr)
			headers.Set(directSignalHeader, directSignalProfile)
			negotiatedDirectWSS = (opted || v.directParty.pilotAccounts != nil) && source == directWSSLoopback &&
				len(r.Header.Values(directWSSHeader)) == 1 && r.Header.Get(directWSSHeader) == directWSSProfile
			if negotiatedDirectLAN && v.directParty.allowLANWSS && len(r.Header.Values(directWSSHeader)) == 1 &&
				r.Header.Get(directWSSHeader) == directLANWSSProfile {
				negotiatedDirectWSS = true
				headers.Set(directWSSHeader, directLANWSSProfile)
			} else if negotiatedDirectWSS {
				headers.Set(directWSSHeader, directWSSProfile)
			}
		}
	}
	independent := v.independentControl && negotiatedDirectSource.IsValid() &&
		s.edgeHTTPSHTTP2 && r.Header.Get(independentControlHeader) == independentControlProfile
	if independent {
		headers.Set(independentControlHeader, independentControlProfile)
	}
	wire := independent && r.Header.Get(managedRelayWireHeader) == managedRelayWireProfile
	peerOnly := wire && opted
	peerMedia, wssScoped := negotiatePeerBundle(peerOnly, r.Header, headers)
	mediaBits := peerMedia && len(r.Header.Values(mediaBitsHeader)) == 1 && r.Header.Get(mediaBitsHeader) == mediaBitsVersion
	if mediaBits {
		headers.Set(mediaBitsHeader, mediaBitsVersion)
	}

	peerRecovery := peerOnly && v.peerRecovery && len(r.Header.Values(peerRecoveryHeader)) == 1 && r.Header.Get(peerRecoveryHeader) == "v1"
	if peerRecovery {
		headers.Set(peerRecoveryHeader, "v1")
	}
	peerTrial := peerRecovery && len(r.Header.Values(peerTrialHeader)) == 1 && r.Header.Get(peerTrialHeader) == peerTrialVersion
	if peerTrial {
		headers.Set(peerTrialHeader, peerTrialVersion)
	}
	peerRoom := peerRecovery && len(r.Header.Values(peerRoomHeader)) == 1 && r.Header.Get(peerRoomHeader) == peerRoomProfile
	roomPack := peerRoom && peerMedia && len(r.Header.Values(roomPackHeader)) == 1 && r.Header.Get(roomPackHeader) == roomPackVersion
	combatPack := roomPack && len(r.Header.Values(combatBatchHeader)) == 1 && r.Header.Get(combatBatchHeader) == combatBatchVersion
	if combatPack {
		headers.Set(combatBatchHeader, combatBatchVersion)
	}
	if roomPack {
		headers.Set(roomPackHeader, roomPackVersion)
	}
	if peerRoom {
		headers.Set(peerRoomHeader, peerRoomProfile)
	}
	peerCompact := peerMedia && len(r.Header.Values(peerCodecHeader)) == 1 && r.Header.Get(peerCodecHeader) == peerCodecProfile
	peerReference := peerCompact && len(r.Header.Values(peerReferenceHeader)) == 1 && r.Header.Get(peerReferenceHeader) == peerReferenceProfile
	if peerReference {
		headers.Set(peerReferenceHeader, peerReferenceProfile)
	}
	peerUDPReference := peerCompact && len(r.Header.Values(peerUDPReferenceHeader)) == 1 && r.Header.Get(peerUDPReferenceHeader) == peerUDPReferenceProfile
	if peerUDPReference {
		headers.Set(peerUDPReferenceHeader, peerUDPReferenceProfile)
	}
	ackBatch := roomPack && peerCompact && len(r.Header.Values(ackBatchHeader)) == 1 && r.Header.Get(ackBatchHeader) == ackBatchVersion
	if ackBatch {
		headers.Set(ackBatchHeader, ackBatchVersion)
	}
	fightPair := combatPack && ackBatch && len(r.Header.Values(fightPairHeader)) == 1 && r.Header.Get(fightPairHeader) == fightPairVersion
	if fightPair {
		headers.Set(fightPairHeader, fightPairVersion)
	}
	roomSource := acceptRoomSource(r.Header, roomPack && peerCompact)
	if roomSource {
		headers.Set(roomSourceHeader, roomSourceVersion)
	}
	if peerCompact {
		headers.Set(peerCodecHeader, peerCodecProfile)
	}
	if peerOnly {
		headers.Set(peerOnlyHeader, peerOnlyProfile)
	}
	var recovery string
	if wire && v.directRecoveryShadow.Load() && v.directParty.pilotAccounts != nil && negotiatedDirectSource == directWSSLoopback && len(r.Header.Values(directRecoveryHeader)) == 1 {
		advertised := r.Header.Get(directRecoveryHeader)
		if (v.directCutEnabled && (advertised == cutUDPProfile || (advertised == cutWSSProfile || advertised == cutAutoProfile) && negotiatedDirectWSS)) || advertised == directRecoveryProfile || advertised == directRecoveryWSSProfile && negotiatedDirectWSS {
			recovery = advertised
			headers.Set(directRecoveryHeader, recovery)
		}
	}
	wan := wire && v.udp != nil && v.directParty.publicUDP && !negotiatedDirectLAN &&
		(peerOnly || v.directParty.pilotAccounts != nil) && r.TLS != nil && len(r.Header.Values(publicHeader)) == 1 &&
		r.Header.Get(publicHeader) == publicProfile && publicIngress(negotiatedDirectIngress)
	if wan {
		headers.Set(publicHeader, publicProfile)
	}
	var autoLocal netip.Addr
	auto := false
	if wire && negotiatedDirectWSS && !negotiatedDirectLAN && r.TLS != nil && (wan || v.directParty.allowLANWSS || peerOnly && *discoverLAN && v.directParty.lanEndpoints == nil && observedPrivate(r.Header, negotiatedDirectIngress)) {
		v.registry.mu.RLock()
		autoLocal, auto = v.directParty.eligibleAutoAddress(r.Header, negotiatedDirectIngress, s.owner.Account, peerOnly)
		v.registry.mu.RUnlock()
		if auto {
			headers.Set(peerAutoHeader, peerAutoProfile)
		}
	}
	declared6 := readPlayer6(r.Header, peerOnly && auto && !negotiatedDirectLAN)
	lan6Retry := declared6.IsValid() && peerRecovery && v.directParty.allowLANWSS &&
		len(r.Header.Values(lan6RetryHeader)) == 1 && r.Header.Get(lan6RetryHeader) == lan6RetryProfile
	if lan6Retry {
		headers.Set(lan6RetryHeader, lan6RetryProfile)
	}
	parallelUDP := declared6.IsValid() && len(r.Header.Values(parallelUDPHeader)) == 1 && r.Header.Get(parallelUDPHeader) == parallelUDPProfile
	rankDual := parallelUDP && peerTrial && len(r.Header.Values(rankDualHeader)) == 1 && r.Header.Get(rankDualHeader) == rankDualVersion
	if rankDual {
		headers.Set(rankDualHeader, rankDualVersion)
	}
	rankLAN := rankDual && lan6Retry && len(r.Header.Values(lanRankHeader)) == 1 && r.Header.Get(lanRankHeader) == lanRankProfile
	if rankLAN {
		headers.Set(lanRankHeader, lanRankProfile)
	}
	if parallelUDP {
		headers.Set(parallelUDPHeader, parallelUDPProfile)
	}
	if declared6.IsValid() {
		headers.Set(peer6Header, "paired-v1")
	}
	hairpin := wan && auto && peerOnly && peerRecovery && !negotiatedDirectLAN && len(r.Header.Values(hairpinHeader)) == 1 && r.Header.Get(hairpinHeader) == hairpinProfile
	if hairpin {
		headers.Set(hairpinHeader, hairpinProfile)
	}
	if wire {
		headers.Set(managedRelayWireHeader, managedRelayWireProfile)
	}
	if wire && v.managedStandbyLarge && (peerOnly || v.directParty.pilotAccounts != nil) &&
		r.Header.Get(managedStandbyProbeHeader) == managedStandbyProbeProfile {
		headers.Set(managedStandbyProbeHeader, managedStandbyProbeProfile)
	}
	stream := wire && (peerOnly || v.directParty.pilotAccounts != nil) &&
		r.Header.Get(edgeStateStreamHeader) == edgeStateStreamProfile
	if stream {
		headers.Set(edgeStateStreamHeader, edgeStateStreamProfile)
	}
	partyStream := stream && v.partyStateStream && r.Header.Get(partyStreamHeader) == partyStreamProfile
	if partyStream {
		headers.Set(partyStreamHeader, partyStreamProfile)
	}
	// Independent capability only. Never infer a direct route, an HTTPS
	// control lease, or a managed wire format from a state subscription.
	standalone := !wire && v.standaloneStream && s.edgeHTTPSHTTP2 &&
		len(r.Header.Values(edgeHTTPSProfileHeader)) == 1 &&
		len(r.Header.Values(standaloneStreamHeader)) == 1 &&
		r.Header.Get(standaloneStreamHeader) == partyStreamProfile
	if standalone {
		headers.Set(standaloneStreamHeader, partyStreamProfile)
	}
	reliable := wire && v.orderedReliable && r.Header.Get(ordered.Header) == ordered.Profile
	readyWSS := !v.peerOnly && readyNegotiated(wire, r.Header)
	if readyWSS {
		headers.Set(readyWSSHeader, readyWSSProfile)
	}
	udpPack := !v.peerOnly && wire && v.udp != nil && len(r.Header.Values(udpPackHeader)) == 1 && r.Header.Get(udpPackHeader) == udpPackProfile
	if udpPack {
		headers.Set(udpPackHeader, udpPackProfile)
	}
	packets := packetDeflateNegotiated(reliable, r.Header)
	packedRefs := referenceDeflateNegotiated(packets, r.Header)
	if reliable {
		headers.Set(ordered.Header, ordered.Profile)
		if packets {
			headers.Set(packetDeflateHeader, packetDeflateProfile)
			if packedRefs {
				headers.Set(referenceDeflateHeader, referenceDeflateProfile)
			}
		}
	}
	conn, e := upgrade.Upgrade(w, r, headers)
	if e != nil {
		v.registry.mutation.Lock()
		v.registry.revoke(s.grant.Member)
		v.registry.mutation.Unlock()
		return
	}
	v.registry.mu.Lock()
	if v.closing.Load() {
		v.registry.mu.Unlock()
		conn.Close()
		return
	}
	s.disconnect = conn.Close
	s.directSource = negotiatedDirectSource
	s.directWSS = negotiatedDirectWSS
	s.directLAN = negotiatedDirectLAN
	s.directWAN = wan
	s.verifiedHairpin = hairpin
	s.udpPack = udpPack
	s.readyWSS = readyWSS
	s.autoLocal, s.autoPeer = autoLocal, auto
	s.localSlot = 0
	if peerOnly && auto && *discoverLAN && v.directParty.lanEndpoints == nil && observedPrivate(r.Header, negotiatedDirectIngress) {
		s.localSlot = newLANPort()
	}
	s.reofferWSS = peerOnly && negotiatedDirectWSS && len(r.Header.Values(reofferWSSHeader)) == 1 && r.Header.Get(reofferWSSHeader) == "v1"
	s.reoffer6 = declared6.IsValid() && len(r.Header.Values(reoffer6Header)) == 1 && r.Header.Get(reoffer6Header) == "v1"
	s.directIngress = negotiatedDirectIngress
	s.directWire = wire
	s.peerOnly = peerOnly
	s.peer6 = declared6
	s.lan6Retry = lan6Retry
	s.parallelUDP = parallelUDP
	s.rankDual = rankDual
	s.rankLAN = rankLAN
	s.combatPack = combatPack
	s.commitWait = peerOnly && len(r.Header.Values("X-Relay-Commit-Notify")) == 1 && r.Header.Get("X-Relay-Commit-Notify") == "v1"
	s.offers = summarizeOffers(r.Header)
	s.peerRecovery = peerRecovery
	s.peerMedia = peerMedia
	s.wssScoped = wssScoped
	s.mediaBits = mediaBits
	s.peerRoom = peerRoom
	s.roomPack = roomPack
	s.roomSource = roomSource
	s.ackBatch = ackBatch
	s.fightPair = fightPair
	s.peerTrial = peerTrial
	s.openingScore = peerTrial && peerOnly && *openingScore && len(r.Header.Values(openingHeader)) == 1 && r.Header.Get(openingHeader) == "v1"
	s.peerCompact = peerCompact
	s.peerUDPReference = peerUDPReference
	s.peerReference = peerReference
	s.directRecovery = recovery
	s.standaloneStream.Store(standalone)
	s.partyStateStream.Store(partyStream || standalone)
	s.stateStreamEnabled.Store(stream || standalone)
	if reliable {
		s.wssRepetition = newWSSOrderedReliable(conn, s.secret, true)
		s.wssRepetition.packetDeflate = packets
		s.wssRepetition.referenceDeflate = packedRefs
	}
	if independent {
		s.httpsLease.open(time.Now())
	}
	s.connected.Store(true)
	v.registry.mu.Unlock()
	conn.SetReadLimit(int64(s.grant.MTU))
	done := make(chan struct{})
	defer func() {
		s.wssRepetition.stop()
		if !s.httpsLease.active(time.Now()) {
			s.closed.Store(true)
		}
		s.connected.Store(false)
		close(done)
		conn.Close()
		s.q.fail()
		s.probes.fail()
		s.up.clear()
		s.down.clear()
	}()
	go v.writeSession(conn, s, done)
	rate := Rate{}
	for {
		conn.SetReadDeadline(time.Now().Add(15 * time.Second))
		kind, b, e := conn.ReadMessage()
		if e != nil {
			return
		}
		if kind != websocket.BinaryMessage {
			v.rejected.Add(1)
			return
		}
		if err := readyRead(b, s.readyWSS, s.grant.MTU, func(frame []byte, size int) error {
			// Charge the original wire lengths even though physical traffic is lower.
			if !rate.allow(len(frame), time.Now()) {
				return errWire
			}
			overLimit := false
			v.inputMeasuredFrame(s, frame, false, size, func(extra int) bool {
				overLimit = !rate.allow(extra, time.Now())
				return !overLimit
			})
			if overLimit {
				return errWire
			}
			return nil
		}); err != nil {
			v.rejected.Add(1)
			return
		}
	}
}

func (v *service) inputFrame(s *relaySession, b []byte, udp bool) bool {
	return v.inputFrameWithWireRate(s, b, udp, nil)
}

func (v *service) inputFrameWithWireRate(s *relaySession, b []byte, udp bool, chargeExpanded func(int) bool) bool {
	return v.inputMeasuredFrame(s, b, udp, len(b), chargeExpanded)
}
func (v *service) inputMeasuredFrame(s *relaySession, b []byte, udp bool, wireBytes int, chargeExpanded func(int) bool) bool {
	var ignored udpRejectReason
	return v.inputMeasuredFrameReason(s, b, udp, wireBytes, chargeExpanded, &ignored)
}

func (v *service) inputMeasuredFrameReason(s *relaySession, b []byte, udp bool, wireBytes int, chargeExpanded func(int) bool, reason *udpRejectReason) bool {
	rejection := ingressUnclassified
	h, p, err := s.up.decodeProfile(b, time.Now(), udp && s.compactUDP, !udp && s.directWire, !udp && s.wssRepetition != nil, func(h Header) bool {
		// This callback is reached only after the wire authentication check.
		*reason = udpRejectAuthenticatedFrame
		if s.closed.Load() || !s.connected.Load() || h.Source != s.grant.Member {
			*reason = udpRejectSession
			if h.Kind == 1 {
				rejection = ingressSessionUnavailable
			}
			return false
		}
		if isSessionProbe(h, s.grant.Member) {
			return true
		}
		if h.Kind == 1 && v.blockNative(udp) {
			*reason = udpRejectPeerOnly
			return false
		}
		a := v.registry.authority
		a.mu.RLock()
		defer a.mu.RUnlock()
		if h.Kind != 1 {
			return false
		}
		now := time.Now()
		if !a.permitsLocked(h, now) {
			if udp {
				*reason = a.deniedUDPRouteLocked(h, now)
			}
			rejection = ingressAuthorityRejected
			return false
		}
		if !v.permitsManagedRelayWire(s, h, udp, time.Now()) {
			*reason = udpRejectWrongCarrier
			rejection = ingressWrongCarrier
			return false
		}
		if h.PairRevision != 0 {
			return true
		}
		path := s.transport(h.Scope, h.Epoch, time.Now())
		if path.Failed {
			*reason = udpRejectFailedPath
			rejection = ingressAttemptFailed
			return false
		}
		if (path.Mode == "udp") != udp {
			*reason = udpRejectWrongCarrier
			rejection = ingressWrongCarrier
			return false
		}
		return true
	})
	if err != nil {
		if rejection != ingressUnclassified {
			v.nativeIngressReason[rejection].Add(1)
		}
		v.rejected.Add(1)
		return false
	}
	if udp {
		u := s.udp
		u.mu.Lock()
		allowed := u.rate.allow(len(b), time.Now())
		if allowed {
			u.lastReceive = time.Now()
		}
		u.mu.Unlock()
		if !allowed {
			*reason = udpRejectSourceRate
			if h.Kind == 1 {
				v.nativeIngressReason[ingressUDPSourceRate].Add(1)
			}
			return false
		}
	}
	v.registry.authority.traffic.frame(h, udp, false, wireBytes, h.Ordered)
	if p == nil {
		return true
	}
	if udp && h.Kind == 1 {
		v.udp.nativeReceived.Add(1)
	}
	target := s
	if !isSessionProbe(h, s.grant.Member) {
		target = v.registry.lookup(h.Target)
		if target == nil || target.closed.Load() || !target.connected.Load() {
			*reason = udpRejectRecipient
			if h.Kind == 1 {
				v.nativeIngressReason[ingressRecipientUnavailable].Add(1)
			}
			v.rejected.Add(1)
			return false
		}
	}
	reliableWSS := !udp && h.PairRevision != 0 && s.wssRepetition != nil && target.wssRepetition != nil
	if h.Ordered && !reliableWSS {
		v.rejected.Add(1)
		return false
	}
	if reliableWSS {
		p, err = s.wssRepetition.receive(h, p)
		if err != nil {
			v.rejected.Add(1)
			return false
		}
		if h.Ordered && chargeExpanded != nil {
			// A short reference cannot buy additional native ingress capacity.
			// The reader already charged the physical RLV2 fragment bytes.
			wire := int(h.Total) + int(h.Count)*(managedHeaderSize+tagSize)
			extra := managedWSSWireSize(s.grant.MTU, len(p)) - wire
			if extra > 0 && !chargeExpanded(extra) {
				v.rejected.Add(1)
				return false
			}
		}
	}
	q := target.q
	if h.Kind == 2 {
		q = target.probes
		if len(p) == 64 || len(p) == 512 || len(p) == 8192 {
			v.registry.mu.Lock()
			s.report.Probe[len(p)] = time.Now().UnixMilli()
			v.registry.mu.Unlock()
			if udp {
				s.udp.mu.Lock()
				s.udp.probes[len(p)] = time.Now()
				s.udp.mu.Unlock()
			}
		}
	}
	packet := Packet{H: h, Data: p, At: time.Now(), UDP: udp && h.Kind == 2, OrderedWSS: reliableWSS}
	if h.Kind == 2 {
		if !q.putProbe(packet) {
			*reason = udpRejectProbeQueue
			v.probeDropped.Add(1)
			return false
		}
	} else {
		a := v.registry.authority
		a.mu.RLock()
		current := a.permitsLocked(h, time.Now())
		var admission queueOffer
		if current {
			release, permitted := v.fenceManagedRelayWire(target, h, udp, time.Now())
			current = permitted
			if current {
				// Overflow on a managed pair cannot tear down a target's
				// queue for its other independent pairs.
				admission = q.offer(packet, h.PairRevision != 0)
			}
			if release != nil {
				release()
			}
		}
		a.mu.RUnlock()
		if !current {
			*reason = udpRejectRouteChanged
			v.nativeIngressReason[ingressAuthorityChanged].Add(1)
			v.rejected.Add(1)
			return false
		}
		if admission != queueAccepted {
			*reason = udpRejectQueue
			if h.PairRevision == 0 {
				target.closed.Store(true)
			}
			v.congested.Add(1)
			v.nativeQueueReason[admission].Add(1)
			return false
		}
		if udp {
			v.payloadAudit.observe(packet)
			v.scopedAudit.observe(packet)
		}
	}
	if h.Kind == 1 {
		v.nativeForwarded.Add(1)
	}
	v.forwarded.Add(1)
	return true
}
func (v *service) close() {
	v.closing.Store(true)
	if v.udp != nil {
		v.udp.conn.Close()
	}
	type entry struct {
		s          *relaySession
		disconnect func() error
	}
	v.registry.mu.RLock()
	list := []entry{}
	for _, s := range v.registry.byID {
		list = append(list, entry{s, s.disconnect})
	}
	v.registry.mu.RUnlock()
	for _, item := range list {
		s := item.s
		s.closed.Store(true)
		s.q.fail()
		s.probes.fail()
		if item.disconnect != nil {
			item.disconnect()
		}
		s.up.clear()
		s.down.clear()
	}
}
func (v *service) writeSession(conn *websocket.Conn, s *relaySession, done <-chan struct{}) {
	defer conn.Close()
	for {
		var p Packet
		var ok bool
		if p, ok = s.probes.pop(); !ok {
			p, ok = s.q.pop()
		}
		if !ok {
			select {
			case <-done:
				return
			case <-s.probes.wake:
				continue
			case <-s.q.wake:
				continue
			case <-time.After(time.Second):
				if s.closed.Load() {
					return
				}
				continue
			}
		}
		if s.closed.Load() {
			return
		}
		if time.Since(p.At) >= 100*time.Millisecond {
			if p.H.PairRevision != 0 || (p.H.Kind == 1 && !v.permitsManagedRelayWire(s, p.H, false, time.Now())) {
				v.nativeDropped.Add(1)
				v.nativeQueueReason[queueWriteExpired].Add(1)
				continue
			}
			if isSessionProbe(p.H, s.grant.Member) {
				v.probeDropped.Add(1)
				continue
			}
			v.congested.Add(1)
			v.nativeQueueReason[queueWriteExpired].Add(1)
			s.closed.Store(true)
			return
		}
		if p.H.Kind == 1 {
			v.registry.authority.mu.RLock()
			a := v.registry.authority
			if !a.permitsLocked(p.H, time.Now()) || p.H.Target != s.grant.Member {
				a.mu.RUnlock()
				v.nativeRevokedBeforeWrite.Add(1)
				v.rejected.Add(1)
				continue
			}
			release, permitted := v.fenceManagedRelayWire(s, p.H, false, time.Now())
			if !permitted {
				a.mu.RUnlock()
				v.nativeRevokedBeforeWrite.Add(1)
				v.rejected.Add(1)
				continue
			}
			e := v.writeFrames(conn, s, p)
			if release != nil {
				release()
			}
			a.mu.RUnlock()
			if e != nil {
				if errors.Is(e, errAttemptPath) {
					continue
				}
				s.closed.Store(true)
				return
			}
		} else if e := v.writeFrames(conn, s, p); e != nil {
			if errors.Is(e, errAttemptPath) {
				continue
			}
			s.closed.Store(true)
			return
		}
	}
}
func (v *service) writeFrames(conn *websocket.Conn, s *relaySession, p Packet) error {
	if v.peerOnly && !isSessionProbe(p.H, s.grant.Member) {
		v.peerOnlyBlocks.outbound.Add(1)
		return errAttemptPath
	}
	native := p.H.Kind == 1
	path := pathView{}
	managed := p.H.PairRevision != 0
	if managed && (!native || p.UDP || !s.directWire) {
		return errAttemptPath
	}
	var destination *net.UDPAddr
	var destinationFailure nativeDropReason
	if native && !managed {
		path = s.transport(p.H.Scope, p.H.Epoch, time.Now())
	}
	if v.udp != nil && (p.UDP || native && path.Mode == "udp") {
		destination, destinationFailure = s.udp.destinationStatus(time.Now(), p.UDP, false)
	}
	drop := func(reason nativeDropReason, partial bool) {
		if native {
			v.nativeDropped.Add(1)
			v.nativeDropReason[reason].Add(1)
			if partial {
				v.nativePartial.Add(1)
			}
		} else {
			v.probeDropped.Add(1)
		}
	}
	if native && (path.Failed || path.Mode == "udp" && destination == nil) {
		if path.Failed {
			destinationFailure = s.transportFailure(path)
		} else {
			s.failTransportWithReason(path, destinationFailure)
		}
		drop(destinationFailure, false)
		if destinationFailure == dropUDPSelectionExpired {
			if lease := v.scopedAudit.active(s.grant.Member, time.Now()); lease != nil &&
				lease.scope == p.H.Scope && lease.epoch == p.H.Epoch {
				lease.noteFirstSelectionFailure(s.grant.Member,
					s.diagnosticFailureTime(p.H.Scope, p.H.Epoch, destinationFailure))
			}
		}
		return errAttemptPath
	}
	if p.UDP && destination == nil {
		drop(destinationFailure, false)
		return errAttemptPath
	}
	var frames [][]byte
	var err error
	if managed && p.OrderedWSS && s.wssRepetition != nil {
		frames, err = s.wssRepetition.encode(s.down, p.H, p.Data)
	} else if managed {
		frames, err = s.down.encodeManagedTransport(p.H.Source, p.H.Target, p.H.Scope, p.H.Epoch, p.H.PairRevision, p.Data)
	} else {
		frames, err = s.down.encodeTransport(p.H.Source, p.H.Target, p.H.Scope, p.H.Epoch, p.Data, p.H.Kind, native && destination != nil && s.compactUDP)
	}
	if err != nil {
		drop(dropEncodeFailed, false)
		return err
	}
	deadline := time.Now().Add(100 * time.Millisecond)
	if destination != nil {
		v.udp.output.SetWriteDeadline(deadline)
	} else {
		conn.SetWriteDeadline(deadline)
	}
	if s.readyWSS && managed && destination == nil && len(frames) == 1 && !s.closed.Load() && v.registry.authority.permitsLocked(p.H, time.Now()) {
		if mate, ok := s.q.readyPop(p, s.grant.MTU, nil, time.Now()); ok {
			var tail [][]byte
			var encodeErr error
			if mate.OrderedWSS && s.wssRepetition != nil {
				tail, encodeErr = s.wssRepetition.encode(s.down, mate.H, mate.Data)
			} else {
				h := mate.H
				tail, encodeErr = s.down.encodeManagedTransport(h.Source, h.Target, h.Scope, h.Epoch, h.PairRevision, mate.Data)
			}
			sent, pairErr := readyWrite(frames[0], tail, encodeErr, s.grant.MTU, func(wire []byte) error {
				if time.Now().After(deadline) {
					return errors.New("WSS ready pair deadline")
				}
				if err := conn.WriteMessage(websocket.BinaryMessage, wire); err != nil {
					return err
				}
				if string(wire[:4]) == readyMagic {
					v.registry.authority.traffic.frame(p.H, false, true, len(frames[0]), frames[0][4] == orderedWSSHeaderVersion)
					v.registry.authority.traffic.frame(mate.H, false, true, len(wire)-len(frames[0]), tail[0][4] == orderedWSSHeaderVersion)
				} else {
					v.registry.authority.traffic.frame(p.H, false, true, len(wire), wire[4] == orderedWSSHeaderVersion)
				}
				return nil
			})
			if pairErr != nil {
				reason := dropWSSWrite
				if encodeErr != nil && sent == 1 {
					reason = dropEncodeFailed
				}
				for i := sent; i < 2; i++ {
					drop(reason, false)
				}
			}
			return pairErr
		}
	}
	for i, b := range frames {
		if time.Now().After(deadline) {
			drop(dropDeadline, i > 0)
			if destination != nil {
				if native {
					s.failTransportWithReason(path, dropDeadline)
				}
				return errAttemptPath
			}
			return errors.New("native datagram write deadline")
		}
		if destination != nil {
			var n int
			n, err = v.udp.output.WriteToUDP(b, destination)
			if err == nil && n != len(b) {
				err = io.ErrShortWrite
			}
			if err != nil {
				if native {
					s.failTransportWithReason(path, dropUDPWrite)
				}
				drop(dropUDPWrite, i > 0)
				return errAttemptPath
			}
			v.udp.sent.Add(1)
		} else {
			if err = conn.WriteMessage(websocket.BinaryMessage, b); err != nil {
				drop(dropWSSWrite, i > 0)
				return err
			}
		}
		v.registry.authority.traffic.frame(p.H, destination != nil, true, len(b), b[4] == orderedWSSHeaderVersion)
	}
	if native && destination != nil {
		v.udp.nativeSent.Add(1)
	}
	return nil
}
