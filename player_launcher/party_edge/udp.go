package main

// UDP endpoints become usable only after an authenticated TLS request, a
// fixed-size authenticated UDP return challenge, and its receipt over TLS.
// WSS remains connected for control and capability checks. Native payloads fix
// their transport for one scope/epoch; a failed path requires a fresh attempt.
import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	udpChallengeSize       = 128
	udpLargeProbeSize      = 8192
	udpLegacyProofAge      = 1500 * time.Millisecond
	steadyUDPProbeHeader   = "X-Relay-Active-Probe"
	steadyUDPProbePolicy   = "steady-udp-v1"
	steadyLargeProbePeriod = 5*edgePollTick - edgeSchedulingMargin
	udpStandbyHeader       = "X-Relay-UDP-Standby"
	udpStandbyPolicy       = "fixed-wss-v1"
	udpBudgetRoute         = "/v1/control/routes/established-udp-v1"
	udpBudgetHeader        = "X-Relay-UDP-Probe-Budget"
	udpBudgetPolicy        = "established-v1"
	udpBudgetPreparing     = "preparing-v1"
	udpBudgetMediumPeriod  = 6*edgePollTick - edgeSchedulingMargin
	udpBudgetLargePeriod   = 4*time.Second - edgeSchedulingMargin
	udpBudgetLargeAge      = 6 * time.Second
	udpExtendedHeader      = "X-Relay-UDP-Extended"
	udpExtendedPolicy      = "established-v2"
	udpExtendedLargeAge    = 12 * time.Second
	udpExtendedLargePeriod = 8*time.Second - edgeSchedulingMargin
	udpSelectionGrace      = 2500 * time.Millisecond
	udpFirstProofWindow    = 1250 * time.Millisecond
)

type sessionUDP struct {
	mu                             sync.Mutex
	challenge, receipt, generation string
	pendingUntil                   time.Time
	candidate, endpoint            *net.UDPAddr
	replies                        int
	selected, relaxedSelection     bool
	extendedSelection              bool
	budgetScope, budgetEpoch       uint64
	selectedAt, lastReceive        time.Time
	probes                         map[int]time.Time
	rate                           Rate
	ingress                        requestBucket
}
type relayUDP struct {
	conn                            *net.UDPConn
	output                          datagramOutput
	public                          string
	received, sent, rejected        atomic.Uint64
	nativeReceived, nativeSent      atomic.Uint64
	prepareIssued, confirmed        atomic.Uint64
	challengeSeen, challengeReplied atomic.Uint64
	limited                         atomic.Uint64
	admission                       *udpIngress
}

type datagramOutput interface {
	SetWriteDeadline(time.Time) error
	WriteToUDP([]byte, *net.UDPAddr) (int, error)
}

func challengeFrame(s *relaySession, kind byte, challenge, receipt string) []byte {
	b := make([]byte, udpChallengeSize)
	copy(b, "RUC1")
	b[4] = kind
	binary.BigEndian.PutUint32(b[8:], s.grant.Member)
	binary.BigEndian.PutUint64(b[12:], s.grant.Session)
	value, _ := hex.DecodeString(challenge)
	copy(b[20:36], value)
	value, _ = hex.DecodeString(receipt)
	copy(b[44:60], value)
	mac := hmac.New(sha256.New, derive(s.secret, "product/udp-challenge/"+string([]byte{kind})))
	mac.Write(b[:112])
	copy(b[112:], mac.Sum(nil)[:16])
	return b
}
func validChallenge(s *relaySession, b []byte, kind byte) bool {
	if len(b) != udpChallengeSize || string(b[:4]) != "RUC1" || b[4] != kind || binary.BigEndian.Uint32(b[8:]) != s.grant.Member || binary.BigEndian.Uint64(b[12:]) != s.grant.Session {
		return false
	}
	for _, span := range [][]byte{b[5:8], b[36:44], b[60:112]} {
		for _, v := range span {
			if v != 0 {
				return false
			}
		}
	}
	mac := hmac.New(sha256.New, derive(s.secret, "product/udp-challenge/"+string([]byte{kind})))
	mac.Write(b[:112])
	return hmac.Equal(b[112:], mac.Sum(nil)[:16])
}
func sameUDP(a, b *net.UDPAddr) bool {
	return a != nil && b != nil && a.Port == b.Port && a.IP.Equal(b.IP)
}
func (v *service) attachUDP(conn *net.UDPConn, public string, configured ...udpIngressLimits) error {
	addr, err := net.ResolveUDPAddr("udp4", public)
	if err != nil || addr.Port < 1 || addr.Port > 65535 || addr.IP == nil || addr.IP.IsUnspecified() || addr.IP.IsMulticast() || addr.IP.Equal(net.IPv4bcast) {
		return errors.New("invalid public UDP endpoint")
	}
	if v.udp != nil {
		return errors.New("UDP already installed")
	}
	var limits udpIngressLimits
	if len(configured) > 1 {
		return errors.New("one UDP ingress configuration required")
	}
	if len(configured) == 1 {
		limits = configured[0]
	}
	admission, err := newUDPIngress(limits)
	if err != nil {
		return err
	}
	v.udp = &relayUDP{conn: conn, output: conn, public: public, admission: admission}
	go v.readUDP()
	return nil
}
func (v *service) udpControl(w http.ResponseWriter, r *http.Request, s *relaySession, body []byte) {
	if v.udp == nil {
		response(w, 409, map[string]any{"error": "UDP unavailable"})
		return
	}
	u := s.udp
	now := time.Now()
	switch r.URL.Path {
	case "/v1/edge/udp/prepare":
		var request struct{}
		if r.Method != "POST" || strictJSON(body, &request) != nil {
			response(w, 400, map[string]any{"error": "invalid UDP preparation"})
			return
		}
		u.mu.Lock()
		if now.Before(u.pendingUntil) && u.challenge != "" {
			u.mu.Unlock()
			response(w, 409, map[string]any{"error": "UDP preparation pending"})
			return
		}
		u.challenge = randomHex(16)
		u.receipt = randomHex(16)
		u.pendingUntil = now.Add(1500 * time.Millisecond)
		u.candidate = nil
		u.replies = 0
		challenge := u.challenge
		u.mu.Unlock()
		v.udp.prepareIssued.Add(1)
		response(w, 200, map[string]any{"challenge": challenge})
	case "/v1/edge/udp/confirm":
		var request struct {
			Challenge string `json:"challenge"`
			Receipt   string `json:"receipt"`
		}
		if r.Method != "POST" || strictJSON(body, &request) != nil {
			response(w, 400, map[string]any{"error": "invalid UDP confirmation"})
			return
		}
		u.mu.Lock()
		if !now.Before(u.pendingUntil) || u.candidate == nil || request.Challenge != u.challenge || len(request.Receipt) != 32 || !hmac.Equal([]byte(request.Receipt), []byte(u.receipt)) {
			u.mu.Unlock()
			response(w, 409, map[string]any{"error": "UDP return path unproven"})
			return
		}
		changed := !sameUDP(u.endpoint, u.candidate)
		if changed {
			u.selected = false
			u.relaxedSelection = false
			u.budgetScope, u.budgetEpoch = 0, 0
			u.probes = map[int]time.Time{}
		}
		addr := *u.candidate
		u.endpoint = &addr
		u.generation = u.challenge
		u.challenge = ""
		u.receipt = ""
		u.pendingUntil = time.Time{}
		u.candidate = nil
		u.lastReceive = now
		u.mu.Unlock()
		v.udp.confirmed.Add(1)
		response(w, 200, map[string]any{"changed": changed})
	case "/v1/edge/udp/select":
		var request struct {
			Generation string `json:"generation"`
			Enabled    bool   `json:"enabled"`
		}
		if r.Method != "POST" || strictJSON(body, &request) != nil {
			response(w, 400, map[string]any{"error": "invalid UDP selection"})
			return
		}
		steady := r.Header.Get(steadyUDPProbeHeader) == steadyUDPProbePolicy
		budget := r.Header.Get(udpBudgetHeader) == udpBudgetPolicy
		if !v.selectUDPWithBudget(s, now, request.Generation, request.Enabled, steady, budget) {
			response(w, 409, map[string]any{"error": "UDP capability expired"})
			return
		}
		response(w, 200, map[string]any{"selected": request.Enabled})
	default:
		response(w, 404, map[string]any{"error": "UDP control route not found"})
	}
}

func (v *service) selectUDP(s *relaySession, now time.Time, generation string, enabled, steady bool) bool {
	return v.selectUDPWithBudget(s, now, generation, enabled, steady, false)
}

func (v *service) selectUDPWithBudget(s *relaySession, now time.Time, generation string, enabled, steady, budget bool) bool {
	a := v.registry.authority
	a.mu.RLock()
	defer a.mu.RUnlock()
	p := &s.path
	p.mu.Lock()
	defer p.mu.Unlock()
	u := s.udp
	u.mu.Lock()
	defer u.mu.Unlock()
	if generation == "" || generation != u.generation || u.endpoint == nil {
		return false
	}
	mediumAge, largeAge := now.Sub(u.probes[512]), now.Sub(u.probes[udpLargeProbeSize])
	var budgetScope, budgetEpoch uint64
	if enabled {
		member := a.members[s.grant.Member]
		mediumLimit, largeLimit := udpLegacyProofAge, udpLegacyProofAge
		if steady && member.Active && member.Scope == p.view.Scope && member.Epoch == p.view.Epoch &&
			p.view.Mode == "udp" && !p.view.Failed && p.endpoint == u.endpoint.String() &&
			now.Before(a.expires) && now.Sub(a.heartbeat) < 3*time.Second {
			largeLimit = activeProbeAge
			if budget && a.establishedUDPBudget {
				mediumLimit = activeProbeAge
				largeLimit = udpBudgetLargeAge
				if s.extendedUDPCapable.Load() {
					largeLimit = udpExtendedLargeAge
				}
				budgetScope, budgetEpoch = p.view.Scope, p.view.Epoch
			}
		}
		if now.Sub(u.probes[64]) >= udpLegacyProofAge || mediumAge >= mediumLimit || largeAge >= largeLimit {
			return false
		}
	}
	u.selected = enabled
	u.extendedSelection = enabled && budgetScope != 0 && s.extendedUDPCapable.Load()
	u.relaxedSelection = enabled && (mediumAge >= udpLegacyProofAge || largeAge >= udpLegacyProofAge)
	u.budgetScope, u.budgetEpoch = budgetScope, budgetEpoch
	u.selectedAt = now
	return true
}
func (v *service) readUDP() {
	buffer := make([]byte, 1501)
	for {
		size, addr, err := v.udp.conn.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		b := buffer[:size]
		now := time.Now()
		if len(b) == udpChallengeSize && string(b[:4]) == "RUC1" {
			if !v.udp.admission.anonymous(addr.IP.String(), now) {
				v.udp.limited.Add(1)
				continue
			}
			s := v.registry.lookup(binary.BigEndian.Uint32(b[8:]))
			if s == nil || s.closed.Load() || !s.connected.Load() || !validChallenge(s, b, 1) {
				v.udp.rejected.Add(1)
				continue
			}
			if !hmac.Equal(b[44:60], make([]byte, 16)) {
				v.udp.rejected.Add(1)
				continue
			}
			u := s.udp
			u.mu.Lock()
			if !now.Before(u.pendingUntil) || u.challenge != hex.EncodeToString(b[20:36]) || u.replies >= 3 || (u.candidate != nil && !sameUDP(u.candidate, addr)) {
				u.mu.Unlock()
				v.udp.rejected.Add(1)
				continue
			}
			a := *addr
			u.candidate = &a
			u.replies++
			reply := challengeFrame(s, 2, u.challenge, u.receipt)
			u.mu.Unlock()
			v.udp.challengeSeen.Add(1)
			// Same-length response, at most three times per TLS-issued challenge.
			v.udp.conn.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
			if n, err := v.udp.conn.WriteToUDP(reply, addr); err == nil && n == len(reply) {
				v.udp.challengeReplied.Add(1)
			}
			continue
		}
		h, err := parseHeader(b)
		if err != nil {
			if !v.udp.admission.anonymous(addr.IP.String(), now) {
				v.udp.limited.Add(1)
				continue
			}
			v.udp.rejected.Add(1)
			continue
		}
		s := v.registry.lookup(h.Source)
		if s == nil || s.closed.Load() || !s.connected.Load() || h.Session != s.grant.Session {
			if !v.udp.admission.anonymous(addr.IP.String(), now) {
				v.udp.limited.Add(1)
				continue
			}
			v.udp.rejected.Add(1)
			continue
		}
		u := s.udp
		u.mu.Lock()
		allowed := sameUDP(u.endpoint, addr) && u.generation != ""
		u.mu.Unlock()
		if !allowed {
			if !v.udp.admission.anonymous(addr.IP.String(), now) {
				v.udp.limited.Add(1)
				continue
			}
			v.udp.rejected.Add(1)
			continue
		}
		if !v.udp.admission.authenticated(s, now) {
			v.udp.limited.Add(1)
			continue
		}
		// decode authenticates before touching replay/reassembly state. A forged
		// source endpoint cannot replace the TLS-confirmed endpoint.
		if v.inputFrame(s, b, true) {
			v.udp.received.Add(1)
		} else {
			v.udp.rejected.Add(1)
		}
	}
}
func (u *sessionUDP) destination(now time.Time, probe bool) *net.UDPAddr {
	addr, _ := u.destinationStatus(now, probe, false)
	return addr
}

func (u *sessionUDP) destinationStatus(now time.Time, probe, newAttempt bool) (*net.UDPAddr, nativeDropReason) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.proofFresh(now) {
		if u.endpoint == nil || u.generation == "" {
			return nil, dropEndpointMissing
		}
		return nil, dropUDPProofExpired
	}
	if !probe && !u.selectionFresh(now) && (newAttempt || !u.extendedSelectionFresh(now)) {
		if !u.selected {
			return nil, dropUDPSelectionWithdrawn
		}
		return nil, dropUDPSelectionExpired
	}
	// A renewal based on an older large echo only covers the installed path.
	if newAttempt && u.relaxedSelection && (now.Sub(u.probes[512]) >= udpLegacyProofAge || now.Sub(u.probes[udpLargeProbeSize]) >= udpLegacyProofAge) {
		return nil, dropUnknown
	}
	a := *u.endpoint
	return &a, dropUnknown
}

// The caller holds u.mu when reading the current proof and selection leases.
func (u *sessionUDP) proofFresh(now time.Time) bool {
	return u.endpoint != nil && u.generation != "" && now.Sub(u.lastReceive) < 1500*time.Millisecond
}

func (u *sessionUDP) selectionFresh(now time.Time) bool {
	return u.selected && now.Sub(u.selectedAt) < time.Second
}

func (u *sessionUDP) extendedSelectionFresh(now time.Time) bool {
	return u.selected && u.extendedSelection && now.Sub(u.selectedAt) < udpSelectionGrace
}

func (u *sessionUDP) routeStatus(now time.Time) (selected, verifying bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.proofFresh(now) {
		return false, false
	}
	selected = u.selectionFresh(now)
	return selected, !selected
}

func (u *sessionUDP) budgetedPath(now time.Time, path pathView) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	largeAge := udpBudgetLargeAge
	if u.extendedSelection {
		largeAge = udpExtendedLargeAge
	}
	return path.Mode == "udp" && !path.Failed && u.budgetScope == path.Scope && u.budgetEpoch == path.Epoch &&
		u.proofFresh(now) && (u.selectionFresh(now) || u.extendedSelectionFresh(now)) && now.Sub(u.probes[udpLargeProbeSize]) < largeAge
}

type edgeUDP struct {
	mu                                        sync.Mutex
	conn                                      *net.UDPConn
	endpoint, pending, receipt, generation    string
	preparedAt, sentAt, selectedAt, lastProbe time.Time
	lastMediumProbe                           time.Time
	lastLargeProbe                            time.Time
	standbyLarge                              standbyLargeProof
	staggeredLarge                            bool
	selected                                  bool
	steadyLarge                               bool
	budgetLarge                               bool
	extendedBudget                            bool
	extendedAcknowledged                      bool
	paused                                    bool
	verified                                  map[int]time.Time
}

func (e *edgeClient) udpDestination(probe bool) *net.UDPConn {
	u := e.udp
	if u == nil {
		return nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.conn == nil || u.generation == "" || (probe && u.paused) {
		return nil
	}
	if !probe {
		now := time.Now()
		if u.extendedAcknowledged && u.selected && now.Sub(u.selectedAt) < udpSelectionGrace &&
			now.Sub(u.verified[64]) < udpSelectionGrace {
			return u.conn
		}
		if !u.selected || now.Sub(u.selectedAt) >= time.Second {
			return nil
		}
		mediumLimit, largeLimit := udpLegacyProofAge, udpLegacyProofAge
		if u.steadyLarge {
			largeLimit = activeProbeAge
		}
		if u.budgetLarge {
			mediumLimit = activeProbeAge
			largeLimit = udpBudgetLargeAge
		}
		if !u.proofsFresh(time.Now(), udpLegacyProofAge, mediumLimit, largeLimit) {
			return nil
		}
	}
	return u.conn
}

func (u *edgeUDP) pauseProbes(paused bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.paused && !paused {
		// An authorized pending route needs a new round immediately. The
		// established endpoint can still be used if its leases are current.
		u.lastProbe = time.Time{}
		u.lastLargeProbe = time.Time{}
	}
	if paused {
		u.standbyLarge = standbyLargeProof{}
	}
	u.paused = paused
}

// Call under u.mu. Small probes keep the original expiry and cadence.
func (u *edgeUDP) proofsFresh(now time.Time, smallLimit, mediumLimit, largeLimit time.Duration) bool {
	return now.Sub(u.verified[64]) < smallLimit && now.Sub(u.verified[512]) < mediumLimit &&
		now.Sub(u.verified[udpLargeProbeSize]) < largeLimit
}

func (u *edgeUDP) stopSteadyProbes() {
	u.budgetLarge = false
	u.extendedBudget = false
	u.extendedAcknowledged = false
	if u.steadyLarge {
		u.steadyLarge = false
		u.lastProbe = time.Time{}
		u.lastLargeProbe = time.Time{}
	}
}
func (e *edgeClient) resetUDP() {
	if e.udp == nil {
		return
	}
	u := e.udp
	u.mu.Lock()
	conn := u.conn
	u.conn = nil
	u.selected = false
	u.generation = ""
	u.pending = ""
	u.receipt = ""
	u.verified = map[int]time.Time{}
	u.preparedAt = time.Time{}
	u.paused = false
	u.stopSteadyProbes()
	u.lastProbe = time.Time{}
	u.lastLargeProbe = time.Time{}
	u.standbyLarge = standbyLargeProof{}
	u.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
}
func (e *edgeClient) udpReader(ctx context.Context, conn *net.UDPConn) {
	b := make([]byte, 1501)
	for ctx.Err() == nil {
		conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		size, err := conn.Read(b)
		if err != nil {
			if n, ok := err.(net.Error); ok && n.Timeout() {
				continue
			}
			u := e.udp
			u.mu.Lock()
			if u.conn == conn {
				u.conn = nil
				u.selected = false
				u.generation = ""
				u.pending = ""
				u.receipt = ""
				u.verified = map[int]time.Time{}
				u.preparedAt = time.Time{}
				u.stopSteadyProbes()
				u.lastProbe = time.Time{}
				u.lastLargeProbe = time.Time{}
				u.standbyLarge = standbyLargeProof{}
			}
			u.mu.Unlock()
			conn.Close()
			return
		}
		raw := b[:size]
		if len(raw) == udpChallengeSize && string(raw[:4]) == "RUC1" {
			s := &relaySession{grant: e.cfg.Grant, secret: e.secret}
			if validChallenge(s, raw, 2) {
				u := e.udp
				u.mu.Lock()
				if u.conn == conn && u.pending == hex.EncodeToString(raw[20:36]) {
					u.receipt = hex.EncodeToString(raw[44:60])
				}
				u.mu.Unlock()
			}
			continue
		}
		if err = e.acceptFrameFrom(raw, true, conn); err != nil {
			e.failed.Add(1)
			return
		}
	}
}
func (e *edgeClient) suspendUDP(ctx context.Context) {
	u := e.udp
	if u == nil {
		return
	}
	u.mu.Lock()
	conn, generation := u.conn, u.generation
	selected := u.selected && time.Since(u.selectedAt) < time.Second
	u.mu.Unlock()
	if conn == nil {
		return
	}
	if selected && e.rpc(ctx, "POST", "/v1/edge/udp/select", map[string]any{"generation": generation, "enabled": false}, nil) != nil {
		// Leave the short local lease intact when withdrawal was not acknowledged.
		return
	}
	e.resetUDP()
}

func shouldUpdateUDPSelection(generation string, retaining, preferred, selected, mayWithdraw, due bool) bool {
	if generation == "" || retaining {
		return false
	}
	if preferred {
		return !selected || due
	}
	return selected && mayWithdraw
}

func (e *edgeClient) udpStep(ctx context.Context, endpoint string, steady, slowLarge, allowBudget, preparing, extended bool, firstLargeDelay time.Duration, renewal *udpRenewalFence, mayRenewShared, mayWithdraw, managedStandby, warm bool) {
	if endpoint == "" {
		return
	}
	u := e.udp
	if u == nil {
		return
	}
	u.mu.Lock()
	conn := u.conn
	priorEndpoint := u.endpoint
	u.mu.Unlock()
	now := time.Now()
	if renewal == nil {
		if conn == nil || priorEndpoint != endpoint {
			e.resetUDP()
			addr, err := net.ResolveUDPAddr("udp4", endpoint)
			if err != nil || addr.Port < 1 || addr.IP == nil || addr.IP.IsUnspecified() || addr.IP.IsMulticast() || addr.IP.Equal(net.IPv4bcast) {
				return
			}
			conn, err = net.DialUDP("udp4", nil, addr)
			if err != nil {
				return
			}
			u.mu.Lock()
			u.conn = conn
			u.endpoint = endpoint
			u.mu.Unlock()
			go e.udpReader(ctx, conn)
		}
		u.mu.Lock()
		pending, receipt := u.pending, u.receipt
		prepared := u.preparedAt
		u.mu.Unlock()
		if pending != "" && receipt != "" {
			var confirmed struct {
				Changed bool `json:"changed"`
			}
			if e.rpc(ctx, "POST", "/v1/edge/udp/confirm", map[string]any{"challenge": pending, "receipt": receipt}, &confirmed) == nil {
				u.mu.Lock()
				u.generation = pending
				u.pending = ""
				u.receipt = ""
				if confirmed.Changed {
					u.selected = false
					u.verified = map[int]time.Time{}
					u.lastProbe = time.Time{}
					u.lastLargeProbe = time.Time{}
					u.standbyLarge = standbyLargeProof{}
					slowLarge = false
					allowBudget = false
				}
				u.mu.Unlock()
			}
		}
		u.mu.Lock()
		lastEcho := u.verified[64]
		u.mu.Unlock()
		if now.Sub(prepared) >= 2*time.Second && (!steady || now.Sub(lastEcho) >= time.Second) {
			var response struct {
				Challenge string `json:"challenge"`
			}
			if e.rpc(ctx, "POST", "/v1/edge/udp/prepare", struct{}{}, &response) == nil {
				value, err := hex.DecodeString(response.Challenge)
				if err == nil && len(value) == 16 {
					u.mu.Lock()
					u.pending = response.Challenge
					u.receipt = ""
					u.preparedAt = now
					u.sentAt = time.Time{}
					u.mu.Unlock()
				}
			}
		}
		u.mu.Lock()
		pending = u.pending
		send := pending != "" && u.receipt == "" && now.Sub(u.sentAt) >= 250*time.Millisecond && now.Sub(u.preparedAt) < 1250*time.Millisecond
		if send {
			u.sentAt = now
		}
		u.mu.Unlock()
		if send {
			conn.SetWriteDeadline(now.Add(100 * time.Millisecond))
			conn.Write(challengeFrame(&relaySession{grant: e.cfg.Grant, secret: e.secret}, 1, pending, ""))
		}
	}
	u.mu.Lock()
	generation := u.generation
	if renewal != nil && !renewal.endpointPermitsLocked(u, now) {
		u.mu.Unlock()
		return
	}
	// A new control view can be acknowledged a tick after it is installed.
	// Keep the budgeted lease for the same route during that prewarm tick.
	if allowBudget && u.budgetLarge {
		slowLarge = true
	}
	if !slowLarge {
		u.stopSteadyProbes()
	}
	u.steadyLarge = slowLarge
	// Pending authority replaces the sparse schedule immediately. Keep the
	// existing leg's lease while that fresh full probe is in flight.
	budgetSchedule := allowBudget && !preparing
	if firstLargeDelay == 0 || !budgetSchedule {
		u.staggeredLarge = false
	}
	u.budgetLarge = slowLarge && (budgetSchedule || (preparing && u.budgetLarge &&
		(now.Sub(u.verified[512]) >= udpLegacyProofAge || now.Sub(u.verified[udpLargeProbeSize]) >= udpLegacyProofAge)))
	u.extendedBudget = u.budgetLarge && extended
	if !u.extendedBudget {
		u.extendedAcknowledged = false
	}
	interval := 500 * time.Millisecond
	if steady {
		interval = 3*edgePollTick - edgeSchedulingMargin
	}
	probe := generation != "" && now.Sub(u.lastProbe) >= interval
	if probe {
		u.lastProbe = now
	}
	mediumLimit, largeLimit := 1250*time.Millisecond, 1250*time.Millisecond
	mediumProbe := probe
	largeProbe := probe
	if slowLarge {
		largeLimit = activeProbeAge - edgeSchedulingMargin
		elapsed := now.Sub(u.lastLargeProbe)
		largeProbe = generation != "" && (elapsed >= steadyLargeProbePeriod ||
			(elapsed >= edgePollTick-edgeSchedulingMargin && now.Sub(u.verified[udpLargeProbeSize]) >= udpLegacyProofAge))
		if u.budgetLarge {
			mediumLimit = activeProbeAge - edgeSchedulingMargin
			largeLimit = udpBudgetLargeAge - edgeSchedulingMargin
		}
		if budgetSchedule {
			largePeriod, retryAge := udpBudgetLargePeriod, 4500*time.Millisecond
			if u.extendedBudget {
				largePeriod, retryAge = udpExtendedLargePeriod, 9500*time.Millisecond
				largeLimit = udpExtendedLargeAge - edgeSchedulingMargin
				if firstLargeDelay > 0 {
					largePeriod, retryAge = 10*time.Second-edgeSchedulingMargin, 10500*time.Millisecond
					if !u.staggeredLarge {
						largePeriod = firstLargeDelay - edgeSchedulingMargin
					}
				}
			}
			mediumElapsed := now.Sub(u.lastMediumProbe)
			mediumProbe = generation != "" && (mediumElapsed >= udpBudgetMediumPeriod ||
				(mediumElapsed >= edgePollTick-edgeSchedulingMargin && now.Sub(u.verified[512]) >= udpLegacyProofAge))
			largeProbe = generation != "" && (elapsed >= largePeriod ||
				(elapsed >= 500*time.Millisecond && now.Sub(u.verified[udpLargeProbeSize]) >= retryAge))
		}
	}
	if !slowLarge && generation != "" && (warm || u.standbyLarge.warmDeferred || u.standbyLarge.warmRetry) {
		fast := warm && !u.paused && !e.pilotWSSDown.Load() && u.selected && now.Sub(u.selectedAt) < time.Second &&
			u.proofsFresh(now, 1250*time.Millisecond, mediumLimit, largeLimit)
		largeProbe = u.standbyLarge.warmDue(now, u.lastLargeProbe, largeProbe, fast)
	} else if e.managedStandbyLarge && !slowLarge && generation != "" {
		standby := managedStandby && !e.pilotWSSDown.Load() && !u.paused && u.selected &&
			now.Sub(u.selectedAt) < time.Second &&
			u.proofsFresh(now, udpLegacyProofAge, udpLegacyProofAge, udpLegacyProofAge)
		largeProbe = u.standbyLarge.due(now, u.lastLargeProbe, largeProbe, standby)
	}
	if largeProbe {
		u.lastLargeProbe = now
		u.staggeredLarge = budgetSchedule && firstLargeDelay > 0
	}
	if mediumProbe {
		u.lastMediumProbe = now
	}
	preferred := generation != "" && u.proofsFresh(now, 1250*time.Millisecond, mediumLimit, largeLimit)
	renewAfter := 500 * time.Millisecond
	if u.extendedAcknowledged && !preparing {
		renewAfter = time.Second
	}
	retainSelection := u.extendedAcknowledged && u.selected && !preferred &&
		now.Sub(u.selectedAt) < udpSelectionGrace && now.Sub(u.verified[64]) < udpSelectionGrace
	// In a fixed UDP attempt a temporary gap in the probe set is not
	// consent to tear down the route. The normal server deadline still
	// expires a path whose proofs or selection do not recover.
	selectNow := shouldUpdateUDPSelection(generation, retainSelection, preferred, u.selected,
		mayWithdraw, now.Sub(u.selectedAt) >= renewAfter)
	u.mu.Unlock()
	var diagnostic *edgeACKDiagnostic
	var due time.Time
	if renewal != nil || (!mayRenewShared && preferred && conn != nil) {
		// Installed selections are renewed only by the independent control
		// lane. This pass owns the probe schedule, not the selection write.
		selectNow = false
	}
	if selectNow {
		diagnostic = e.activeACKDiagnostic()
		if diagnostic != nil {
			due = time.Now()
		}
	}
	var storage [3]int
	sizes := storage[:0]
	if probe {
		sizes = append(sizes, 64)
	}
	if mediumProbe {
		sizes = append(sizes, 512)
	}
	if largeProbe {
		sizes = append(sizes, udpLargeProbeSize)
	}
	if len(sizes) > 0 {
		_ = e.probeSizes(true, sizes)
	}
	if selectNow {
		diagnosticIndex := -1
		if diagnostic != nil {
			diagnosticIndex = diagnostic.selectionStarted(due, time.Now(), preferred)
		}
		e.mu.RLock()
		routeVersion, routePath, nativeGeneration := e.remote.Version, e.remote.Transport, e.nativeGeneration
		deadline := time.Time{}
		if e.remote.Active {
			deadline = e.deadline
		}
		e.mu.RUnlock()
		requestCtx := ctx
		var cancel context.CancelFunc
		if !deadline.IsZero() {
			requestCtx, cancel = context.WithDeadline(ctx, deadline)
		}
		err := e.rpc(requestCtx, "POST", "/v1/edge/udp/select", map[string]any{"generation": generation, "enabled": preferred}, nil)
		if cancel != nil {
			cancel()
		}
		resultAt := time.Now()
		var appliedAt time.Time
		e.mu.RLock()
		u.mu.Lock()
		now := time.Now()
		current := e.remote.Version == routeVersion && e.remote.Transport == routePath &&
			e.nativeGeneration == nativeGeneration && (deadline.IsZero() || now.Before(deadline))
		if err == nil && current && u.conn == conn && u.generation == generation && !u.paused {
			u.selected = preferred
			u.extendedAcknowledged = preferred && u.extendedBudget
			if preferred {
				u.selectedAt = now
			}
			appliedAt = now
		}
		u.mu.Unlock()
		e.mu.RUnlock()
		if diagnosticIndex >= 0 {
			diagnostic.selectionFinished(diagnosticIndex, resultAt, appliedAt, err == nil)
		}
	}
}
