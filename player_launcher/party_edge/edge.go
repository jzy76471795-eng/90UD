package main

import (
	ordered "90us.local/ordered-reliable"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gorilla/websocket"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type sameHostPilotKey struct{}
type peerOnlyKey struct{}

const peerRecoveryHeader = "X-Relay-Player-Recovery"
const peerOnlyHeader = "X-Relay-Peer-Only"

type edgeStartup struct {
	local6              netip.Addr
	peerOnly            bool
	shadowProfile       string
	Grant               sessionGrant `json:"grant"`
	Relay               string       `json:"relay_url"`
	CA                  string       `json:"ca_file"`
	Pipe                string       `json:"pipe_name"`
	Parent              uint32       `json:"parent_pid"`
	ParentCreated       uint64       `json:"parent_created"`
	ParentIPC           bool         `json:"parent_native_ipc"`
	directLoopbackPilot bool
	directSameHost      bool
	publicOptIn         bool
	autoPeer            bool
	directExactLAN      bool
	directWSSLab        bool
}
type remoteView struct {
	Boot            string       `json:"boot"`
	Member          uint32       `json:"member_id"`
	Binding         binding      `json:"binding"`
	Version         uint64       `json:"route_view"`
	Active          bool         `json:"active"`
	Peers           []localRoute `json:"peers"`
	Lease           int64        `json:"lease_ms"`
	UDP             string       `json:"udp_endpoint"`
	Transport       pathView     `json:"transport"`
	idleProbe       bool
	warmProbe       bool
	steadyUDPProbe  bool
	pauseUDP        bool
	legacyOnly      bool
	udpBudget       string
	extendedUDP     bool
	wssBudget       bool
	cacheRoutes     bool
	guardedUDPRenew bool
}
type probeSent struct {
	Size              int
	At                time.Time
	UDP               bool
	standbyGeneration string
	standbyConn       *net.UDPConn
}
type edgeRoute struct {
	qaTeam, qaCurve, qaRoom uint64
	qaLastTeam              uint64
	ackWindow               *ackBatchWindow
	lastRoomPhase           uint64
	roomV2                  *nativeRoomProof
	nextMapping             *pendingMapping
	nextStream              *pendingOStream
	batchUntil, batchStart  time.Time
	batchPhase              uint64
	mediaLink               *peerMediaLink
	handoff                 *pendingUDP
	cut                     *cutLane
	cutGate                 chan struct{}
	cutOwner                uint64
	shadowReceiver          *preparedShadowReceiver
	Route                   localRoute
	Conn                    *net.UDPConn
	NativePort              uint16
	Context                 uint32
	Actor                   uint32
	Progress                nativeProgress
	partyWire               partyWireRoute
	managedUDPLease         managedUDPLease
}
type retiredRoute struct {
	Node *edgeRoute
	At   time.Time
}
type edgeClient struct {
	reportPending reportAttempt

	qaNext                                     uint64
	ackBatch, fightPair                        bool
	roomV2                                     bool
	eventsV2                                   nativeEventHub
	mediaBits                                  bool
	rankDual, combatPack                       bool
	peerUDPReference                           bool
	roomPack                                   bool
	peerReference                              bool
	pilotCompactProof                          atomic.Bool
	roomSwitch                                 bool
	peerTrial                                  bool
	peerCompact                                bool
	quality                                    peerQualityBook
	verifiedHairpin                            bool
	localMedia                                 *peerMediaAudit
	peerBudgetMu                               sync.Mutex
	peerNext                                   time.Time
	peerExpeditedAt                            time.Time
	shadowProfile                              string
	shadowAttempts                             map[[16]byte]time.Time
	cfg                                        edgeStartup
	conn                                       *websocket.Conn
	http                                       *http.Client
	stateCache                                 edgeStateCache
	directPilot                                bool
	pilotCompactState                          atomic.Bool
	directWSSLab                               bool
	directLAN                                  bool
	directWAN                                  bool
	udpPack                                    bool
	readyWSS                                   bool
	autoPeer                                   bool
	parallelUDP                                bool
	lan6Retry, rankLAN                         bool
	directLANIP                                netip.Addr
	offset                                     time.Duration
	secret                                     []byte
	up, down                                   *Codec
	data, control                              *Queue
	mu                                         sync.RWMutex
	native                                     nativeReport
	remote                                     remoteView
	deadline                                   time.Time
	nodes                                      map[uint32]*edgeRoute
	pending                                    map[[32]byte]probeSent
	verified                                   map[int]time.Time
	wssVerified                                map[int]time.Time
	warmEchoes                                 [3]warmEcho
	pathFailed                                 bool
	nativeAt                                   time.Time
	nativeGeneration                           uint64
	nativeChangedAt                            time.Time
	lastStateSample                            time.Time
	published                                  uint64
	activeVersion                              uint64
	retired                                    []retiredRoute
	udp                                        *edgeUDP
	compactUDP                                 bool
	udpStandby                                 bool
	pilotIndependent                           bool
	pilotWSSDown                               atomic.Bool
	pilotLeaseMu                               sync.Mutex
	pilotLeaseUntil                            time.Time
	reportLeaseUntil                           time.Time
	reportLeaseFence                           pilotFence
	peerMedia                                  bool
	peerRecovery                               bool
	managedRelayWire                           bool
	managedStandbyLarge                        bool
	wssRepetition                              *wssOrderedReliable
	stateStreamNegotiated                      bool
	partyStateStream                           bool
	standaloneStream                           bool
	ackDiagnostic                              atomic.Pointer[edgeACKDiagnostic]
	sent, received, rejected, failed           atomic.Uint64
	nativeDropped, nativePartial, probeDropped atomic.Uint64
}

func edgeTLS(path string) (*tls.Config, error) {
	pem, e := os.ReadFile(path)
	if e != nil {
		return nil, errors.New("trusted CA unavailable")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid trusted CA")
	}
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}
func newEdgeHTTPSClient(tlsConfig *tls.Config, allowHTTP2 bool) *http.Client {
	config := tlsConfig.Clone()
	config.NextProtos = []string{"http/1.1"}
	if allowHTTP2 {
		config.NextProtos = []string{"h2", "http/1.1"}
	}
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:     config,
			Protocols:           edgeHTTPSProtocols(allowHTTP2),
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     15 * time.Second,
		},
		Timeout: 2 * time.Second,
	}
}

func dialEdge(ctx context.Context, cfg edgeStartup) (*edgeClient, error) {
	return dialEdgeWithExtensions(ctx, cfg, true)
}

func dialEdgeWithExtensions(ctx context.Context, cfg edgeStartup, extensions bool) (*edgeClient, error) {
	return dialEdgeWithHTTPSProfile(ctx, cfg, extensions, true)
}

func dialEdgeWithHTTPSProfile(ctx context.Context, cfg edgeStartup, extensions, allowHTTP2 bool) (*edgeClient, error) {
	base, e := url.Parse(cfg.Relay)
	if e != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || base.Path != "" && base.Path != "/" || base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("invalid relay TLS endpoint")
	}
	if cfg.directWSSLab && !cfg.directLoopbackPilot {
		return nil, errors.New("direct WSS lab requires direct loopback pilot")
	}
	if cfg.directExactLAN {
		if !cfg.directLoopbackPilot || cfg.directSameHost || !cfg.ParentIPC {
			return nil, errors.New("exact LAN requires the authenticated launcher pilot")
		}
	}
	if cfg.directLoopbackPilot && (!directLoopbackPilotBuilt || !cfg.ParentIPC ||
		(!cfg.directSameHost && !cfg.directExactLAN && base.Hostname() != "127.0.0.1")) {
		return nil, errors.New("direct loopback pilot requires the parent IPC and a pinned loopback TLS relay")
	}
	if cfg.Grant.Member == 0 || cfg.Grant.Session == 0 || cfg.Grant.MTU < 512 || cfg.Grant.MTU > 1400 || len(cfg.Grant.Token) != 64 || len(cfg.Grant.Boot) != 32 {
		return nil, errors.New("invalid single-use startup")
	}
	secret, e := hex.DecodeString(cfg.Grant.Secret)
	if e != nil || len(secret) != 32 {
		return nil, errors.New("invalid session key")
	}
	tlsConfig, e := edgeTLS(cfg.CA)
	if e != nil {
		return nil, e
	}
	client := newEdgeHTTPSClient(tlsConfig, false)
	at := time.Now()
	request, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(cfg.Relay, "/")+"/v1/clock", nil)
	var origin netip.Addr
	if cfg.autoPeer {
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { origin = autoIP(info.Conn.LocalAddr()) }}
		request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))
	}
	response, e := client.Do(request)
	if e != nil {
		return nil, errors.New("relay TLS clock unavailable")
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	response.Body.Close()
	var clock struct {
		Now int64 `json:"server_ms"`
	}
	if response.StatusCode != 200 || strictJSON(body, &clock) != nil || clock.Now <= 0 {
		return nil, errors.New("relay clock authentication failed")
	}
	offset := time.UnixMilli(clock.Now).Sub(at.Add(time.Since(at) / 2))
	endpoint := *base
	endpoint.Scheme = "wss"
	endpoint.Path = "/v1/edge"
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+cfg.Grant.Token)
	if cfg.directLoopbackPilot {
		headers.Set(pilotSignalHeader, pilotSignalProfile)
		if cfg.peerOnly {
			headers.Set(peerOnlyHeader, "v1")
			headers.Set("X-Relay-Commit-Notify", "v1")
			headers.Set(playerRoomHeader, playerRoomVersion)
			headers.Set(roomPackHeader, roomPackVersion)
			if cfg.ParentIPC && os.Getenv("NINETYUS_ACK_BATCH") == "1" {
				headers.Set(ackBatchHeader, ackBatchVersion)
				if os.Getenv("NINETYUS_FIGHT_PAIR") == "1" {
					headers.Set(fightPairHeader, fightPairVersion)
				}
			}
			if cfg.ParentIPC && nativeEventPipeName() != "" {
				headers.Set(roomSourceHeader, roomSourceVersion)
			}
			headers.Set(combatBatchHeader, combatBatchVersion)
			headers.Set(mediaBitsHeader, mediaBitsVersion)
			headers.Set(peerTrialHeader, peerTrialVersion)
			if *reuseWSS {
				headers.Set("X-Relay-Reoffer-Wss", "v1")
			}
			if *openingScore {
				headers.Set(openingHeader, "v1")
			}
			headers.Set(peerRecoveryHeader, "v1")
			headers.Set(peerMediaHeader, wssScopedProfile)
			headers.Set(peerCompactHeader, peerCompactProfile)
			headers.Set(peerReferenceHeader, peerReferenceProfile)
			headers.Set(peerUDPReferenceHeader, peerUDPReferenceProfile)
		}
		if cfg.publicOptIn && cfg.directSameHost && allowHTTP2 {
			headers.Set(publicHeader, publicProfile)
			if cfg.autoPeer {
				headers.Set(peerAutoHeader, autoAddress(origin))
				if *discoverLAN && cfg.peerOnly && !cfg.directExactLAN && origin.Is4() && origin.IsPrivate() {
					headers.Set(observedLANHeader, "v1")
				}
				if cfg.peerOnly && global6(cfg.local6) {
					headers.Set(peer6Header, cfg.local6.String())
					if reuseMappingEnabled {
						headers.Set(reoffer6Header, "v1")
					}
					headers.Set(parallelUDPHeader, parallelUDPProfile)
					headers.Set(rankDualHeader, rankDualVersion)
					headers.Set(lan6RetryHeader, lan6RetryProfile)
					headers.Set(lanRankHeader, lanRankProfile)
				}
				if cfg.peerOnly && !cfg.directExactLAN {
					headers.Set(hairpinHeader, hairpinProfile)
				}
			}
		}
		if cfg.directExactLAN {
			// Legacy relays must not mistake an exclusive LAN offer for
			// a same-host request and install a conflicting wire policy.
			headers.Set(pilotSignalHeader, pilotLANProfile)
			headers.Set(pilotLANHeader, pilotLANProfile)
		}
		if cfg.directWSSLab {
			headers.Set(pilotWSSHeader, pilotWSSCapability(cfg.directExactLAN))
		}
		if allowHTTP2 {
			headers.Set(pilotIndependentHeader, pilotIndependentProfile)
			headers.Set(pilotManagedWireHeader, pilotManagedWireProfile)
			if !cfg.peerOnly {
				if cfg.shadowProfile != "" && !cfg.directExactLAN {
					headers.Set(shadowHeader, cfg.shadowProfile)
				}
				headers.Set(ordered.Header, ordered.Profile)
				headers.Set(packetDeflateHeader, packetDeflateProfile)
				headers.Set(referenceDeflateHeader, referenceDeflateProfile)
				headers.Set(udpPackHeader, udpPackProfile)
				headers.Set(readyWSSHeader, readyWSSProfile)
			}
			headers.Set(managedStandbyProbeHeader, managedStandbyProbeProfile)
			headers.Set(edgeStateStreamHeader, edgeStateStreamProfile)
			headers.Set(partyStreamHeader, partyStreamProfile)
		}
	}
	if extensions {
		headers.Set(compactUDPHeader, compactUDPPolicy)
	}
	if allowHTTP2 {
		headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
		headers.Set(standaloneStreamHeader, partyStreamProfile)
	}
	websocketTLS := tlsConfig.Clone()
	websocketTLS.NextProtos = []string{"http/1.1"}
	dial := websocket.Dialer{TLSClientConfig: websocketTLS, Subprotocols: []string{"90us-rlv2-v1"}, HandshakeTimeout: 5 * time.Second, ReadBufferSize: cfg.Grant.MTU, WriteBufferSize: cfg.Grant.MTU}
	connection, resp, e := dial.DialContext(ctx, endpoint.String(), headers)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if e != nil {
		client.CloseIdleConnections()
		return nil, errors.New("single-use edge connection failed")
	}
	if allowHTTP2 && resp.Header.Get(edgeHTTPSProfileHeader) == edgeHTTPSHTTP2Profile {
		client.CloseIdleConnections()
		client = newEdgeHTTPSClient(tlsConfig, true)
	}
	connection.SetReadLimit(int64(cfg.Grant.MTU))
	label := fmt.Sprintf("product/boot-%s/member-%d", cfg.Grant.Boot, cfg.Grant.Member)
	budget := &Budget{limit: 512 * 1024}
	edge := &edgeClient{cfg: cfg, conn: connection, http: client, offset: offset, secret: secret, up: newCodec(secret, label+"/to-relay", cfg.Grant.Session, 1, cfg.Grant.MTU, budget), down: newCodec(secret, label+"/from-relay", cfg.Grant.Session, 1, cfg.Grant.MTU, budget), data: newBudgetQueue(&Budget{limit: 256 * 1024}), control: newControlQueue(&Budget{limit: controlQueueBytes}), nodes: map[uint32]*edgeRoute{}, pending: map[[32]byte]probeSent{}, verified: map[int]time.Time{}}
	edge.udp = &edgeUDP{verified: map[int]time.Time{}}
	edge.compactUDP = resp.Header.Get(compactUDPHeader) == compactUDPPolicy
	edge.udpStandby = extensions
	edge.directPilot = cfg.directLoopbackPilot && resp.Header.Get(pilotSignalHeader) == pilotSignalProfile
	if cfg.directExactLAN {
		edge.directLANIP = approvedLANAddress(connection.NetConn().LocalAddr())
		edge.directLAN = edge.directPilot && edge.directLANIP.IsValid() &&
			resp.Header.Get(pilotLANHeader) == pilotLANProfile && len(resp.Header.Values(pilotLANHeader)) == 1
		edge.directPilot = edge.directLAN
	}
	edge.directWSSLab = edge.directPilot && cfg.directWSSLab && len(resp.Header.Values(pilotWSSHeader)) == 1 &&
		resp.Header.Get(pilotWSSHeader) == pilotWSSCapability(cfg.directExactLAN)
	edge.pilotIndependent = edge.directPilot && allowHTTP2 &&
		resp.Header.Get(edgeHTTPSProfileHeader) == edgeHTTPSHTTP2Profile &&
		resp.Header.Get(pilotIndependentHeader) == pilotIndependentProfile
	edge.managedRelayWire = edge.pilotIndependent && resp.Header.Get(pilotManagedWireHeader) == pilotManagedWireProfile
	if cfg.peerOnly && (!edge.managedRelayWire || len(resp.Header.Values(peerOnlyHeader)) != 1 || resp.Header.Get(peerOnlyHeader) != "v1") {
		// An incompatible server may still host solo play, never downgrade game data.
		edge.directPilot = false
		edge.managedRelayWire = false
	}
	if len(resp.Header.Values(peer6Header)) != 1 || resp.Header.Get(peer6Header) != "paired-v1" {
		edge.cfg.local6 = netip.Addr{}
	}
	edge.peerMedia = cfg.peerOnly && edge.managedRelayWire && len(resp.Header.Values(peerMediaHeader)) == 1 && resp.Header.Get(peerMediaHeader) == wssScopedProfile
	edge.peerCompact = edge.peerMedia && len(resp.Header.Values(peerCompactHeader)) == 1 && resp.Header.Get(peerCompactHeader) == peerCompactProfile
	edge.peerReference = edge.peerCompact && len(resp.Header.Values(peerReferenceHeader)) == 1 && resp.Header.Get(peerReferenceHeader) == peerReferenceProfile
	edge.peerUDPReference = edge.peerCompact && len(resp.Header.Values(peerUDPReferenceHeader)) == 1 && resp.Header.Get(peerUDPReferenceHeader) == peerUDPReferenceProfile
	edge.peerRecovery = cfg.peerOnly && edge.managedRelayWire && len(resp.Header.Values(peerRecoveryHeader)) == 1 && resp.Header.Get(peerRecoveryHeader) == "v1"
	edge.peerTrial = edge.peerRecovery && len(resp.Header.Values(peerTrialHeader)) == 1 && resp.Header.Get(peerTrialHeader) == peerTrialVersion
	edge.roomSwitch = edge.peerRecovery && len(resp.Header.Values(playerRoomHeader)) == 1 && resp.Header.Get(playerRoomHeader) == playerRoomVersion
	edge.roomPack = edge.roomSwitch && edge.peerMedia && len(resp.Header.Values(roomPackHeader)) == 1 && resp.Header.Get(roomPackHeader) == roomPackVersion
	edge.fightPair = headers.Get(fightPairHeader) == fightPairVersion && len(resp.Header.Values(fightPairHeader)) == 1 && resp.Header.Get(fightPairHeader) == fightPairVersion
	edge.ackBatch = edge.roomPack && cfg.ParentIPC && headers.Get(ackBatchHeader) == ackBatchVersion && len(resp.Header.Values(ackBatchHeader)) == 1 && resp.Header.Get(ackBatchHeader) == ackBatchVersion
	edge.roomV2 = edge.roomPack && cfg.ParentIPC && headers.Get(roomSourceHeader) == roomSourceVersion && len(resp.Header.Values(roomSourceHeader)) == 1 && resp.Header.Get(roomSourceHeader) == roomSourceVersion
	edge.autoPeer = cfg.autoPeer && edge.managedRelayWire && edge.directWSSLab && len(resp.Header.Values(peerAutoHeader)) == 1 && resp.Header.Get(peerAutoHeader) == peerAutoProfile
	edge.mediaBits = edge.peerMedia && len(resp.Header.Values(mediaBitsHeader)) == 1 && resp.Header.Get(mediaBitsHeader) == mediaBitsVersion
	edge.combatPack = edge.roomPack && len(resp.Header.Values(combatBatchHeader)) == 1 && resp.Header.Get(combatBatchHeader) == combatBatchVersion
	edge.parallelUDP = cfg.peerOnly && edge.autoPeer && global6(edge.cfg.local6) && len(resp.Header.Values(parallelUDPHeader)) == 1 && resp.Header.Get(parallelUDPHeader) == parallelUDPProfile
	edge.rankDual = edge.parallelUDP && edge.peerTrial && len(resp.Header.Values(rankDualHeader)) == 1 && resp.Header.Get(rankDualHeader) == rankDualVersion
	edge.lan6Retry = cfg.peerOnly && edge.autoPeer && edge.peerRecovery && !cfg.directExactLAN && global6(edge.cfg.local6) && len(resp.Header.Values(lan6RetryHeader)) == 1 && resp.Header.Get(lan6RetryHeader) == lan6RetryProfile
	edge.rankLAN = edge.rankDual && edge.lan6Retry && len(resp.Header.Values(lanRankHeader)) == 1 && resp.Header.Get(lanRankHeader) == lanRankProfile
	if edge.autoPeer {
		edge.directLANIP = approvedLANAddress(connection.NetConn().LocalAddr())
	}
	edge.readyWSS = readyNegotiated(edge.managedRelayWire, resp.Header) && readyNegotiated(true, headers)
	edge.udpPack = edge.managedRelayWire && len(resp.Header.Values(udpPackHeader)) == 1 && resp.Header.Get(udpPackHeader) == udpPackProfile
	if edge.managedRelayWire && len(resp.Header.Values(shadowHeader)) == 1 && resp.Header.Get(shadowHeader) == cfg.shadowProfile && !cfg.directExactLAN {
		edge.shadowProfile = cfg.shadowProfile
	}
	edge.directWAN = edge.managedRelayWire && cfg.publicOptIn && cfg.directSameHost && len(resp.Header.Values(publicHeader)) == 1 && resp.Header.Get(publicHeader) == publicProfile
	edge.verifiedHairpin = edge.directWAN && edge.autoPeer && edge.peerRecovery && cfg.peerOnly && !cfg.directExactLAN && headers.Get(hairpinHeader) == hairpinProfile && len(resp.Header.Values(hairpinHeader)) == 1 && resp.Header.Get(hairpinHeader) == hairpinProfile
	if edge.managedRelayWire && resp.Header.Get(ordered.Header) == ordered.Profile {
		edge.wssRepetition = newWSSOrderedReliable(connection, secret, false)
		edge.wssRepetition.packetDeflate = packetDeflateNegotiated(true, resp.Header)
		edge.wssRepetition.referenceDeflate = referenceDeflateNegotiated(edge.wssRepetition.packetDeflate, resp.Header)
	}
	edge.managedStandbyLarge = edge.managedRelayWire &&
		resp.Header.Get(managedStandbyProbeHeader) == managedStandbyProbeProfile
	edge.stateStreamNegotiated = edge.managedRelayWire && resp.Header.Get(edgeStateStreamHeader) == edgeStateStreamProfile
	edge.partyStateStream = edge.stateStreamNegotiated && resp.Header.Get(partyStreamHeader) == partyStreamProfile
	if !edge.managedRelayWire && allowHTTP2 &&
		len(resp.Header.Values(edgeHTTPSProfileHeader)) == 1 &&
		resp.Header.Get(edgeHTTPSProfileHeader) == edgeHTTPSHTTP2Profile &&
		len(resp.Header.Values(standaloneStreamHeader)) == 1 &&
		resp.Header.Get(standaloneStreamHeader) == partyStreamProfile {
		edge.standaloneStream = true
		edge.stateStreamNegotiated = true
		edge.partyStateStream = true
	}
	edge.wssVerified = map[int]time.Time{}
	return edge, nil
}

const edgeStatePath = "/v1/edge/state"

type edgeStateCache struct {
	view remoteView
	tag  string
}

func (e *edgeClient) rpc(ctx context.Context, method, path string, payload any, result any) error {
	if path == edgeStatePath {
		return e.controlRequest(ctx, method, path, payload, result, &e.stateCache)
	}
	return e.controlRequest(ctx, method, path, payload, result, nil)
}

func (e *edgeClient) controlRequest(ctx context.Context, method, path string, payload any, result any, cache *edgeStateCache) error {
	var body []byte
	if payload != nil {
		body, _ = json.Marshal(payload)
	}
	if path == pilotIndependentPath && (!e.pilotIndependent || !e.managedRelayWire || method != "POST" || len(body) != 0) {
		return errors.New("independent pilot control is unavailable")
	}
	if path == shadowPath && (e.shadowProfile == "" || len(body) > 4096 || method != "POST") {
		return errors.New("recovery signaling unavailable")
	}
	if path == pilotSignalPath && (!e.directPilot || len(body) > 4096) {
		return errors.New("direct loopback signaling is unavailable")
	}
	request, _ := http.NewRequestWithContext(ctx, method, strings.TrimRight(e.cfg.Relay, "/")+path, bytes.NewReader(body))
	signRequestAt(request, body, derive(e.secret, "product/edge-http"), "edge-v1", time.Now().Add(e.offset))
	request.Header.Set("X-Relay-Member", fmt.Sprint(e.cfg.Grant.Member))
	request.Header.Set("X-Relay-Session", fmt.Sprint(e.cfg.Grant.Session))
	if path == shadowPath {
		request.Header.Set(shadowHeader, e.shadowProfile)
	}
	if path == pilotSignalPath {
		request.Header.Set(pilotSignalHeader, pilotSignalProfile)
		if allowSteadyNames(path, e.cfg.peerOnly, payload) {
			request.Header.Set(signalNameHeader, signalNameProfile)
		}
		if e.directWAN {
			request.Header.Set(publicHeader, publicProfile)
		}
		if e.directLAN {
			request.Header.Set(pilotLANHeader, pilotLANProfile)
		}
		request.Header.Set(pilotCompactStateHeader, pilotCompactStateProfile)
		if e.cfg.peerOnly {
			request.Header.Set(cacheConsentHeader, cacheConsentV2)
		}
	} else if path == pilotIndependentPath {
		request.Header.Set(pilotIndependentHeader, pilotIndependentProfile)
	} else if cache != nil {
		e.setStateCapabilities(request.Header)
		tag := cache.tag
		if tag == "" {
			tag = `""`
		}
		request.Header.Set("If-None-Match", tag)
	} else if (path == "/v1/edge/udp/select" || path == udpGuardedRenewPath) && e.udp != nil {
		if path == udpGuardedRenewPath {
			request.Header.Set(udpGuardedRenewHeader, udpGuardedRenewPolicy)
		}
		e.udp.mu.Lock()
		steady, budget := e.udp.steadyLarge, e.udp.budgetLarge
		e.udp.mu.Unlock()
		if steady {
			request.Header.Set(steadyUDPProbeHeader, steadyUDPProbePolicy)
		}
		if budget {
			request.Header.Set(udpBudgetHeader, udpBudgetPolicy)
		}
	}
	var reportFence pilotFence
	var reportStart time.Time
	var attempt reportAttempt
	if reportKeepEnabled && path == "/v1/edge/report" && method == "POST" && e.cfg.peerOnly && e.managedRelayWire && e.pilotIndependent && !e.pilotWSSDown.Load() {
		if report, ok := payload.(nativeReport); ok {
			reportFence = e.reportKeepFence(report)
			attempt = e.beginReportAttempt(reportFence, time.Now())
			if attempt.ready {
				request.Header.Set(reportKeepHeader, reportKeepProfile)
				reportStart = time.Now()
			}
		}
	}
	response, err := e.http.Do(request)
	if err != nil {
		return errors.New("edge control unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotModified {
		if cache == nil {
			return errors.New("unexpected unchanged edge response")
		}
		view, ok := result.(*remoteView)
		routeCache := cache.view.cacheRoutes && response.Header.Get(edgeStateCacheHeader) == edgeStateCachePolicy
		idleCache := cache.view.idleProbe && response.Header.Get(idleProbeHeader) == "idle-v1"
		if !ok || cache.tag == "" ||
			response.Header.Get("ETag") != cache.tag || (!routeCache && !idleCache) {
			cache.tag = ""
			return errors.New("unexpected unchanged edge state")
		}
		*view = cache.view
		view.guardedUDPRenew = response.Header.Get(udpGuardedRenewHeader) == udpGuardedRenewPolicy
		cache.view = *view
		return nil
	}
	if cache != nil {
		cache.tag = ""
	}
	limit := 64 * 1024
	if path == udpGuardedRenewPath {
		limit = 256
		if response.Header.Get(udpGuardedRenewHeader) != udpGuardedRenewPolicy ||
			response.Header.Get("Cache-Control") != "no-store" {
			return errors.New("invalid guarded UDP renew response")
		}
	}
	if path == pilotIndependentPath {
		limit = 256
		if response.StatusCode != 200 || response.ProtoMajor != 2 || response.TLS == nil ||
			response.TLS.NegotiatedProtocol != "h2" || response.Header.Get(pilotIndependentHeader) != pilotIndependentProfile ||
			response.Header.Get("Cache-Control") != "no-store" {
			return errors.New("invalid independent pilot response")
		}
	}
	if path == shadowPath {
		limit = 4096
		if response.ProtoMajor != 2 || response.TLS == nil || response.TLS.NegotiatedProtocol != "h2" || len(response.Header.Values(shadowHeader)) != 1 || response.Header.Get(shadowHeader) != e.shadowProfile || response.Header.Get("Cache-Control") != "no-store" {
			return errors.New("invalid recovery signaling response")
		}
	}
	if path == pilotSignalPath {
		limit = 4096
		if response.Header.Get(pilotSignalHeader) != pilotSignalProfile ||
			(e.directWAN && (response.ProtoMajor != 2 || response.TLS == nil || response.TLS.NegotiatedProtocol != "h2" || len(response.Header.Values(publicHeader)) != 1 || response.Header.Get(publicHeader) != publicProfile)) ||
			(e.directLAN && (response.ProtoMajor != 2 || response.TLS == nil || response.TLS.NegotiatedProtocol != "h2" ||
				response.Header.Get(pilotLANHeader) != pilotLANProfile || len(response.Header.Values(pilotLANHeader)) != 1)) ||
			response.Header.Get("Cache-Control") != "no-store" {
			return errors.New("invalid direct loopback response profile")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, int64(limit)+1))
	if err != nil || len(raw) > limit || response.StatusCode != 200 {
		return errors.New("edge control refused")
	}
	if path == pilotSignalPath && len(response.Header.Values(signalNameHeader)) != 0 {
		raw, err = expandSteadyResponse(signalNameAgreed(request.Header), response, raw, payload, result)
		if err != nil {
			return err
		}
	}
	if result != nil && strictJSON(raw, result) != nil {
		return errors.New("invalid edge control response")
	}
	if reportFence.node != nil && response.ProtoMajor == 2 && response.TLS != nil && response.TLS.NegotiatedProtocol == "h2" &&
		response.Header.Get("Cache-Control") == "no-store" && len(response.Header.Values(reportKeepHeader)) == 1 &&
		response.Header.Get(reportKeepHeader) == reportKeepProfile {
		var ack struct {
			OK bool `json:"ok"`
		}
		if strictJSON(raw, &ack) == nil && ack.OK {
			e.confirmReportAttempt(attempt, reportStart, time.Now())
		}
	}
	if path == pilotSignalPath {
		e.pilotCompactState.Store(response.Header.Get(pilotCompactStateHeader) == pilotCompactStateProfile)
		e.pilotCompactProof.Store(e.cfg.peerOnly && e.pilotCompactState.Load() && len(response.Header.Values(cacheConsentHeader)) == 1 && response.Header.Get(cacheConsentHeader) == cacheConsentV2)
	}
	if view, ok := result.(*remoteView); ok && cache != nil {
		e.applyStateCapabilities(view, response.Header)
		if view.idleProbe || view.cacheRoutes {
			cache.view, cache.tag = *view, response.Header.Get("ETag")
		}
	}
	return nil
}
func (e *edgeClient) setStateCapabilities(headers http.Header) {
	headers.Set(wssProbeHeader, wssProbePolicy)
	headers.Set(edgeStateCacheHeader, edgeStateCachePolicy)
	headers.Set(udpGuardedRenewHeader, udpGuardedRenewPolicy)
	headers.Set(idleProbeHeader, "idle-v1")
	headers.Set(steadyUDPProbeHeader, steadyUDPProbePolicy)
	headers.Set(udpBudgetHeader, udpBudgetPolicy)
	if e.udpStandby {
		headers.Set(udpStandbyHeader, udpStandbyPolicy)
		headers.Set(warmProbeHeader, warmProbePolicy)
		if e.managedRelayWire {
			headers.Set(legacyOnlyHeader, legacyOnlyPolicy)
		}
		headers.Set(udpExtendedHeader, udpExtendedPolicy)
	}
}

func (e *edgeClient) applyStateCapabilities(view *remoteView, headers http.Header) {
	view.idleProbe = !view.Active && view.Transport.Scope == 0 && headers.Get(idleProbeHeader) == "idle-v1"
	view.steadyUDPProbe = headers.Get(steadyUDPProbeHeader) == steadyUDPProbePolicy
	view.pauseUDP = e.udpStandby && headers.Get(udpStandbyHeader) == udpStandbyPolicy
	view.legacyOnly = view.pauseUDP && view.Active && view.Transport.Mode == "wss" && !view.Transport.Failed &&
		headers.Get(legacyOnlyHeader) == legacyOnlyPolicy
	view.udpBudget = headers.Get(udpBudgetHeader)
	view.extendedUDP = headers.Get(udpExtendedHeader) == udpExtendedPolicy
	view.warmProbe = !view.idleProbe && !view.Active && view.Transport.Scope == 0 && view.extendedUDP &&
		headers.Get(warmProbeHeader) == warmProbePolicy
	view.wssBudget = headers.Get(wssProbeHeader) == wssProbePolicy
	view.cacheRoutes = headers.Get(edgeStateCacheHeader) == edgeStateCachePolicy
	view.guardedUDPRenew = headers.Get(udpGuardedRenewHeader) == udpGuardedRenewPolicy
}

func (e *edgeClient) permits(h Header) bool {
	if isSessionProbe(h, e.cfg.Grant.Member) {
		return true
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.permitsLocked(h)
}
func (e *edgeClient) permitsLocked(h Header) bool {
	if h.Kind != 1 || e.pathFailed || e.remote.Transport.Failed || e.failed.Load() != 0 || e.published == 0 || e.native.Installed < e.activeVersion || e.native.Installed > e.published || !e.remote.Active || time.Now().After(e.deadline) || time.Since(e.nativeAt) > time.Second || e.native.Port == 0 || e.native.Actor != e.remote.Binding.Actor || e.native.Context == 0 {
		return false
	}
	peer := h.Source
	if peer == e.cfg.Grant.Member {
		peer = h.Target
	} else if h.Target != e.cfg.Grant.Member {
		return false
	}
	n := e.nodes[peer]
	return n != nil && n.Context == e.native.Context && n.Actor == e.native.Actor && n.NativePort == e.native.Port && n.Route.Scope == h.Scope && n.Route.Epoch == h.Epoch
}
func (e *edgeClient) nativeExchange(native nativeReport) localView {
	e.mu.Lock()
	changed := native.Context != e.native.Context || native.Actor != e.native.Actor || native.Socket != e.native.Socket || native.Port != e.native.Port
	old := []*edgeRoute{}
	if changed {
		e.nativeGeneration++
		e.nativeChangedAt = time.Now()
		for _, n := range e.nodes {
			b5Retire(n)
			old = append(old, n)
		}
		e.nodes = map[uint32]*edgeRoute{}
		e.deadline = time.Time{}
		e.published = 0
		e.activeVersion = 0
	}
	e.native = native
	if changed {
		e.noteACKViewLocked()
	}
	e.nativeAt = time.Now()
	routes := []localRoute{}
	until := uint64(0)
	var progress nativeProgressReport
	if e.published != 0 && !e.pathFailed && !e.remote.Transport.Failed && e.failed.Load() == 0 && e.remote.Active && time.Now().Before(e.deadline) && native.Actor == e.remote.Binding.Actor && native.Context != 0 {
		until = ticks() + uint64(max(0, time.Until(e.deadline).Milliseconds()))
		now := time.Now()
		for _, n := range e.nodes {
			if native.Installed == e.published && e.cfg.ParentIPC {
				if age, fresh := n.Progress.age(now); fresh {
					progress.Routes |= 1 << len(routes)
					progress.AgeMS = max(progress.AgeMS, age)
				}
			}
			routes = append(routes, n.Route)
		}
	} else {
		for _, n := range e.nodes {
			n.Progress.reset()
		}
	}
	view := localView{Context: native.Context, Version: e.published, Until: until, Required: true, Routes: routes}
	if progress.Routes != 0 {
		view.Progress = &progress
	}
	e.mu.Unlock()
	if changed {
		e.data.clear()
		e.down.clear()
	}
	e.retire(old)
	return view
}
func (e *edgeClient) installRemote(ctx context.Context, v remoteView, failures chan<- error) error {
	_, err := e.installRemoteState(ctx, v, failures, nil)
	return err
}

func (e *edgeClient) installRemoteState(ctx context.Context, v remoteView, failures chan<- error, fence *edgeStateFence) (bool, error) {
	if v.Boot != e.cfg.Grant.Boot || v.Member != e.cfg.Grant.Member || len(v.Peers) > 3 || v.Lease < 1 || v.Lease > 1000 {
		return false, errors.New("relay view binding mismatch")
	}
	e.mu.RLock()
	if fence != nil && !fence.permitsLocked(e, v, time.Now()) {
		e.mu.RUnlock()
		return false, nil
	}
	native := e.native
	oldRemote := e.remote
	current := map[uint32]*edgeRoute{}
	for id, n := range e.nodes {
		current[id] = n
	}
	e.mu.RUnlock()
	if v.Version < oldRemote.Version ||
		(v.Transport.Scope != 0 && v.Transport.Scope == oldRemote.Transport.Scope &&
			v.Transport.Epoch == oldRemote.Transport.Epoch && v.Transport.Revision < oldRemote.Transport.Revision) {
		return false, errors.New("relay view rolled back")
	}
	desired := map[uint32]*edgeRoute{}
	fresh := []*edgeRoute{}
	closeFresh := func() {
		for _, n := range fresh {
			n.Conn.Close()
		}
	}
	enabled := v.Active && native.Actor == v.Binding.Actor && native.Actor != 0 && native.Context != 0 && native.Port != 0 && native.Socket != 0 && native.Socket != ^uint32(0)
	if enabled {
		for _, p := range v.Peers {
			if p.Member == e.cfg.Grant.Member || desired[p.Member] != nil {
				closeFresh()
				return false, errors.New("duplicate local peer")
			}
			base := p
			base.Local = 0
			if old := current[p.Member]; old != nil && old.Context == native.Context && old.NativePort == native.Port && old.Actor == native.Actor {
				prior := old.Route
				prior.Local = 0
				if reflect.DeepEqual(prior, base) {
					desired[p.Member] = old
					continue
				}
			}
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				closeFresh()
				return false, err
			}
			p.Local = uint16(conn.LocalAddr().(*net.UDPAddr).Port)
			node := &edgeRoute{Route: p, Conn: conn, NativePort: native.Port, Context: native.Context, Actor: native.Actor}
			desired[p.Member] = node
			fresh = append(fresh, node)
		}
	}
	validation := localView{Game: gameIdentity{PID: 1, Created: 1}, Context: native.Context, Version: v.Version, Until: 1, Required: true}
	for _, n := range desired {
		validation.Routes = append(validation.Routes, n.Route)
	}
	if _, err := encodeLocalView(validation); err != nil {
		closeFresh()
		return false, err
	}
	e.mu.Lock()
	now := time.Now()
	if fence != nil && !fence.permitsLocked(e, v, now) {
		e.mu.Unlock()
		closeFresh()
		return false, nil
	}
	if e.native.Context != native.Context || e.native.Actor != native.Actor || e.native.Port != native.Port || e.native.Socket != native.Socket {
		e.mu.Unlock()
		closeFresh()
		return false, nil
	}
	old := e.nodes
	changed := len(old) != len(desired)
	for id, n := range old {
		if desired[id] != n {
			b5Retire(n)
			changed = true
		}
	}
	e.nodes = desired
	newScope := v.Transport.Scope != e.remote.Transport.Scope || v.Transport.Epoch != e.remote.Transport.Epoch
	if newScope {
		e.pathFailed = false
	}
	if e.udp != nil && (v.Transport != e.remote.Transport || !v.Active || !v.steadyUDPProbe) {
		e.udp.mu.Lock()
		e.udp.stopSteadyProbes()
		if newScope {
			// The previous attempt's staggered schedule is not a proof for
			// the new route. Request a complete probe round immediately.
			e.udp.lastProbe = time.Time{}
			e.udp.lastMediumProbe = time.Time{}
			e.udp.lastLargeProbe = time.Time{}
		}
		e.udp.mu.Unlock()
	}
	if changed || v.Transport != e.remote.Transport || !v.Active || !time.Now().Before(e.deadline) {
		for _, n := range desired {
			n.Progress.reset()
		}
	}
	e.remote = v
	e.noteACKViewLocked()
	e.deadline = now.Add(time.Duration(v.Lease) * time.Millisecond)
	if fence != nil {
		// A reply does not create lease time while it waits in flight or in poll.
		e.deadline = fence.startedAt.Add(time.Duration(v.Lease) * time.Millisecond)
		e.lastStateSample = fence.startedAt
	}
	if changed {
		e.published = 0
		e.activeVersion = v.Version
	}
	e.mu.Unlock()
	if changed {
		e.data.clear()
		e.down.clear()
	}
	e.mu.Lock()
	if e.native.Context == native.Context && e.native.Actor == native.Actor && e.native.Port == native.Port && e.remote.Version == v.Version && (!v.Active || enabled) {
		e.published = v.Version
	}
	e.mu.Unlock()
	removed := []*edgeRoute{}
	for id, n := range old {
		if desired[id] != n {
			removed = append(removed, n)
		}
	}
	e.retire(removed)
	for _, n := range fresh {
		go func(n *edgeRoute) {
			if err := e.readNative(ctx, n); err != nil {
				select {
				case failures <- err:
				case <-ctx.Done():
				}
			}
		}(n)
	}
	return true, nil
}
func (e *edgeClient) readNative(ctx context.Context, n *edgeRoute) error {
	buffer := make([]byte, maxNative+1)
	for ctx.Err() == nil {
		n.Conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		size, source, err := n.Conn.ReadFromUDP(buffer)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			e.mu.RLock()
			current := e.nodes[n.Route.Member] == n
			e.mu.RUnlock()
			if !current {
				return nil
			}
			return errors.New("native route socket closed")
		}
		if size < 1 || size > maxNative || !source.IP.Equal(net.IPv4(127, 0, 0, 1)) || source.Port != int(n.NativePort) {
			e.rejected.Add(1)
			continue
		}
		h := Header{Kind: 1, Source: e.cfg.Grant.Member, Target: n.Route.Member, Scope: n.Route.Scope, Epoch: n.Route.Epoch}
		audit := e.ackDiagnostic.Load()
		var observedAt time.Time
		e.mu.RLock()
		for e.nodes[n.Route.Member] == n && n.cutGate != nil {
			gate := n.cutGate
			e.mu.RUnlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-gate:
			}
			e.mu.RLock()
		}
		valid := e.nodes[n.Route.Member] == n && e.permitsLocked(h)
		if valid && audit != nil && audit.matchesLocked(e, n) {
			observedAt = nativeClock()
		}
		managed := valid && (e.cfg.peerOnly || n.partyWire.revision != 0)
		if managed {
			e.offerPartyWireLocked(n, h, buffer[:size])
		} else if valid && e.pilotWSSDown.Load() {
			e.nativeDropped.Add(1)
			managed = true
		}
		e.mu.RUnlock()
		if !valid {
			e.rejected.Add(1)
			continue
		}
		if !observedAt.IsZero() {
			audit.observe(observedAt, true, buffer[:size])
		}
		if managed {
			continue
		}
		if !e.data.put(Packet{H: h, Data: append([]byte{}, buffer[:size]...), At: time.Now()}) {
			e.failed.Add(1)
			return errors.New("edge upstream congestion")
		}
	}
	return ctx.Err()
}
func (e *edgeClient) reader(ctx context.Context) error {
	defer e.wssRepetition.stop()
	for ctx.Err() == nil {
		e.conn.SetReadDeadline(time.Now().Add(15 * time.Second))
		kind, b, err := e.conn.ReadMessage()
		if err != nil {
			if ctx.Err() == nil && e.noteWSSClose() {
				return nil
			}
			return errors.New("edge transport closed")
		}
		if kind != websocket.BinaryMessage {
			return errors.New("unexpected edge message")
		}
		if err = readyRead(b, e.readyWSS, e.cfg.Grant.MTU, func(frame []byte, _ int) error { return e.acceptFrame(frame, false) }); err != nil {
			return err
		}
	}
	return ctx.Err()
}
func (e *edgeClient) acceptFrame(b []byte, udp bool) error {
	return e.acceptFrameFrom(b, udp, nil)
}

func (e *edgeClient) acceptFrameFrom(b []byte, udp bool, conn *net.UDPConn) error {
	h, p, err := e.down.decodeDatagram(b, time.Now(), udp && e.compactUDP, e.managedRelayWire, !udp && e.wssRepetition != nil, udp && e.udpPack, func(h Header) bool {
		if isSessionProbe(h, e.cfg.Grant.Member) {
			return true
		}
		e.mu.RLock()
		defer e.mu.RUnlock()
		node := e.nodes[h.Source]
		return e.permitsLocked(h) && e.receiverPartyWireLocked(h, udp) &&
			(!h.Ordered || node != nil && node.partyWire.orderedReliable)
	})
	if err != nil {
		e.rejected.Add(1)
		return nil
	}
	if p == nil {
		return nil
	}
	if h.PackedUDP {
		p, err = unpackWSSPacket(p)
		if err != nil {
			e.rejected.Add(1)
			return nil
		}
	}
	if !udp && h.PairRevision != 0 && e.wssRepetition != nil {
		e.mu.RLock()
		node := e.nodes[h.Source]
		reliable := node != nil && node.partyWire.orderedReliable && e.receiverPartyWireLocked(h, false)
		e.mu.RUnlock()
		if h.Ordered && !reliable {
			e.rejected.Add(1)
			return nil
		}
		if reliable {
			p, err = e.wssRepetition.receive(h, p)
			if err != nil {
				e.rejected.Add(1)
				return nil
			}
		}
	}
	if isSessionProbe(h, e.cfg.Grant.Member) {
		hash := sha256.Sum256(p)
		e.mu.Lock()
		sent, ok := e.pending[hash]
		now := time.Now()
		if ok && sent.UDP == udp && sent.Size == len(p) && now.Sub(sent.At) < 2*time.Second {
			e.verified[len(p)] = now
			if !udp {
				e.wssVerified[len(p)] = now
				e.noteWarmEcho(len(p), sent.At, now)
			}
			delete(e.pending, hash)
			if udp && e.udp != nil {
				u := e.udp
				u.mu.Lock()
				if conn == nil || u.conn == conn {
					u.verified[len(p)] = now
				}
				if len(p) == udpLargeProbeSize && conn != nil && u.conn == conn &&
					sent.standbyConn == conn && sent.standbyGeneration != "" && sent.standbyGeneration == u.generation {
					u.standbyLarge.observe(sent.At, now)
				}
				u.mu.Unlock()
			}
		} else {
			e.rejected.Add(1)
		}
		e.mu.Unlock()
		return nil
	}
	audit := e.ackDiagnostic.Load()
	var observedAt time.Time
	e.mu.RLock()
	node := e.nodes[h.Source]
	valid := node != nil && e.permitsLocked(h) && e.receiverPartyWireLocked(h, udp)
	if valid {
		observedAt, err = e.deliverNativeLocked(node, p, e.cfg.ParentIPC && e.receiverPartyWireLocked(h, udp), audit)
		if err == nil && node.cut != nil && h.PairRevision != 0 {
			node.cut.record(p, false)
		}
	}
	e.mu.RUnlock()
	if !valid {
		e.rejected.Add(1)
		return nil
	}
	if err != nil {
		return errors.New("native delivery failed")
	}
	if !observedAt.IsZero() {
		audit.observe(observedAt, false, p)
	}
	e.received.Add(1)
	return nil
}
func (e *edgeClient) deliverNativeLocked(node *edgeRoute, data []byte, observeProgress bool, audit *edgeACKDiagnostic) (time.Time, error) {
	if err := node.Conn.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		return time.Time{}, err
	}
	written, err := node.Conn.WriteToUDP(data, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(e.native.Port)})
	if err != nil {
		return time.Time{}, err
	}
	if written != len(data) {
		return time.Time{}, io.ErrShortWrite
	}
	now := time.Now()
	if observeProgress {
		node.Progress.observe(data, false, now)
	}
	if audit != nil && audit.matchesLocked(e, node) {
		return nativeClock(), nil
	}
	return time.Time{}, nil
}

func (e *edgeClient) writer(ctx context.Context) error {
	rate := Rate{}
	for ctx.Err() == nil {
		p, ok := e.control.pop()
		if !ok {
			p, ok = e.data.pop()
		}
		if !ok {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-e.control.wake:
				continue
			case <-e.data.wake:
				continue
			case <-time.After(time.Second):
				continue
			}
		}
		if time.Since(p.At) >= 100*time.Millisecond || !rate.allow(len(p.Data), time.Now()) {
			if isSessionProbe(p.H, e.cfg.Grant.Member) {
				e.dropProbe(p)
				continue
			}
			if p.H.PairRevision != 0 {
				e.nativeDropped.Add(1)
				continue
			}
			return errors.New("bounded edge upstream failed")
		}
		native := p.H.Kind == 1
		// Keep the route read lock across writes to preserve the retirement fence.
		// A path error is committed after releasing it, then reported over TLS.
		mode := "wss"
		if native {
			e.mu.RLock()
			var allowed bool
			if e.cfg.peerOnly {
				e.mu.RUnlock()
				e.rejected.Add(1)
				continue
			}
			if p.H.PairRevision == 0 {
				mode, allowed = e.remote.Transport.Mode, e.legacyPartyWireLocked(p.H)
			} else {
				mode, allowed = e.managedRelayModeLocked(p.H)
			}
			if !e.permitsLocked(p.H) || !allowed {
				e.mu.RUnlock()
				e.rejected.Add(1)
				continue
			}
		}
		if e.pilotWSSDown.Load() && ((!p.UDP && mode == "wss") || (native && p.H.PairRevision == 0)) {
			if native {
				e.mu.RUnlock()
				e.nativeDropped.Add(1)
			} else {
				e.dropProbe(p)
			}
			continue
		}
		udp := (*net.UDPConn)(nil)
		if native && mode == "udp" && p.H.PairRevision != 0 {
			udp = e.managedUDPDestinationLocked(p.H.Target, p.H.PairRevision, time.Now())
		}
		if udp == nil && (p.UDP || native && mode == "udp") {
			udp = e.udpDestination(p.UDP)
		}
		pathError := (p.UDP || native && mode == "udp") && udp == nil
		wssError := false
		written := 0
		var err error
		if !pathError {
			var frames [][]byte
			node := e.nodes[p.H.Target]
			if p.H.PairRevision != 0 && mode == "wss" && e.wssRepetition != nil && node != nil && node.partyWire.orderedReliable {
				frames, err = e.wssRepetition.encode(e.up, p.H, p.Data)
			} else if p.H.PairRevision != 0 {
				frames, err = e.up.encodePairUDP(p.H, p.Data, mode == "udp" && e.udpPack)
			} else {
				frames, err = e.up.encodeTransport(p.H.Source, p.H.Target, p.H.Scope, p.H.Epoch, p.Data, p.H.Kind, native && udp != nil && e.compactUDP)
			}
			if err == nil {
				deadline := time.Now().Add(100 * time.Millisecond)
				if udp != nil {
					udp.SetWriteDeadline(deadline)
				} else {
					e.conn.SetWriteDeadline(deadline)
				}
				if e.readyWSS && native && udp == nil && mode == "wss" && p.H.PairRevision != 0 && len(frames) == 1 && e.permitsLocked(p.H) {
					if mate, ok := e.data.readyPop(p, e.cfg.Grant.MTU, &rate, time.Now()); ok {
						var tail [][]byte
						var encodeErr error
						if e.wssRepetition != nil && node != nil && node.partyWire.orderedReliable {
							tail, encodeErr = e.wssRepetition.encode(e.up, mate.H, mate.Data)
						} else {
							tail, encodeErr = e.up.encodePairUDP(mate.H, mate.Data, false)
						}
						sent, pairErr := readyWrite(frames[0], tail, encodeErr, e.cfg.Grant.MTU, func(wire []byte) error {
							if time.Now().After(deadline) {
								return errors.New("WSS ready pair deadline")
							}
							return e.conn.WriteMessage(websocket.BinaryMessage, wire)
						})
						if e.cfg.ParentIPC && node != nil && p.H.Source == e.cfg.Grant.Member {
							if sent >= 1 {
								node.Progress.observe(p.Data, true, time.Now())
							}
							if sent == 2 {
								node.Progress.observe(mate.Data, true, time.Now())
							}
						}
						e.mu.RUnlock()
						e.sent.Add(uint64(sent))
						if pairErr != nil {
							e.nativeDropped.Add(uint64(2 - sent))
							if !e.noteWSSClose() {
								return errors.New("WSS ready pair write failed")
							}
						}
						continue
					}
				}
				for _, b := range frames {
					if time.Now().After(deadline) {
						err = errors.New("native datagram write deadline")
						pathError = udp != nil
						break
					}
					if udp != nil {
						var n int
						n, err = udp.Write(b)
						if err == nil && n != len(b) {
							err = io.ErrShortWrite
						}
						if err != nil {
							pathError = true
							break
						}
					} else {
						if err = e.conn.WriteMessage(websocket.BinaryMessage, b); err != nil {
							wssError = true
							break
						}
					}
					written++
				}
			}
		}
		if native {
			if !pathError && err == nil && written > 0 && e.cfg.ParentIPC {
				if node := e.nodes[p.H.Target]; p.H.Source == e.cfg.Grant.Member && node != nil {
					node.Progress.observe(p.Data, true, time.Now())
				}
			}
			e.mu.RUnlock()
		}
		if pathError || err != nil {
			if native {
				e.nativeDropped.Add(1)
				if written > 0 {
					e.nativePartial.Add(1)
				}
				if pathError && p.H.PairRevision == 0 {
					e.mu.Lock()
					if e.remote.Transport.Scope == p.H.Scope && e.remote.Transport.Epoch == p.H.Epoch {
						e.failTransportLocked()
					}
					e.mu.Unlock()
				}
			} else {
				e.probeDropped.Add(1)
			}
			if wssError && e.noteWSSClose() {
				continue
			}
			if pathError || p.H.PairRevision != 0 {
				continue
			}
			return errors.New("edge write deadline failed")
		}
		if native {
			e.sent.Add(1)
		}
	}
	return ctx.Err()
}
func (e *edgeClient) probe() error {
	return e.probeTransport(false)
}

func (e *edgeClient) dropProbe(p Packet) {
	e.mu.Lock()
	delete(e.pending, sha256.Sum256(p.Data))
	e.mu.Unlock()
	e.probeDropped.Add(1)
}

func (e *edgeClient) probeTransport(udp bool) error {
	return e.probeSizes(udp, []int{64, 512, 8192})
}
func (e *edgeClient) probeSizes(udp bool, sizes []int) error {
	if e.control.failed() {
		return errors.New("probe queue closed")
	}
	now := time.Now()
	e.mu.Lock()
	for hash, p := range e.pending {
		if now.Sub(p.At) >= 2*time.Second {
			delete(e.pending, hash)
		}
	}
	e.mu.Unlock()
	for _, size := range sizes {
		p := make([]byte, size)
		if _, err := rand.Read(p); err != nil {
			return err
		}
		hash := sha256.Sum256(p)
		e.mu.Lock()
		if len(e.pending) >= 18 {
			e.mu.Unlock()
			e.probeDropped.Add(1)
			continue
		}
		sent := probeSent{Size: size, At: now, UDP: udp}
		if udp && size == udpLargeProbeSize && e.udp != nil {
			e.udp.mu.Lock()
			sent.standbyConn, sent.standbyGeneration = e.udp.conn, e.udp.generation
			e.udp.mu.Unlock()
		}
		e.pending[hash] = sent
		e.mu.Unlock()
		packet := Packet{H: Header{Kind: 2, Source: e.cfg.Grant.Member, Target: e.cfg.Grant.Member, Scope: ^uint64(0), Epoch: 1}, Data: p, At: now, UDP: udp}
		if !e.control.putProbe(packet) {
			e.dropProbe(packet)
			if e.control.failed() {
				return errors.New("probe queue closed")
			}
		}
	}
	return nil
}

const (
	edgePollTick          = 250 * time.Millisecond
	edgeSchedulingMargin  = 50 * time.Millisecond
	steadyControlInterval = 2 * edgePollTick
)

func (e *edgeClient) installedPath(view remoteView) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return view.Active && view.Transport.Scope != 0 && !view.Transport.Failed &&
		!e.pathFailed && e.remote.Transport == view.Transport && e.published == view.Version &&
		e.published != 0 && e.native.Installed == view.Version && time.Now().Before(e.deadline)
}

func (e *edgeClient) confirmedNativePeers(view remoteView) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if len(view.Peers) == 0 || time.Since(e.nativeAt) >= time.Second {
		return false
	}
	for _, peer := range view.Peers {
		confirmed := false
		for _, current := range e.native.Peers {
			if current.Key == peer.Key && current.State == 0 && current.Confirmed {
				confirmed = true
				break
			}
		}
		if !confirmed {
			return false
		}
	}
	return true
}

func (e *edgeClient) stepViewUDP(ctx context.Context, view remoteView, steadyUDP, warmUDP bool, renewal *udpRenewalFence) {
	// An already proven unscoped UDP path can use the same renewal
	// cadence as an installed UDP route. A WSS route still proves WSS.
	budget := view.Active && view.Transport.Mode == "udp" && view.steadyUDPProbe &&
		(view.udpBudget == udpBudgetPolicy || view.udpBudget == udpBudgetPreparing)
	preparing := budget && (!steadyUDP || view.udpBudget == udpBudgetPreparing || !e.confirmedNativePeers(view))
	probeDelay := time.Duration(0)
	if view.cacheRoutes && view.extendedUDP && budget && !preparing {
		rank := 0
		for _, peer := range view.Peers {
			if peer.Member < view.Member {
				rank++
			}
		}
		// Slot order keeps two-player probes apart without delaying the first path proof.
		probeDelay = 5*time.Second + time.Duration(rank)*4*time.Second/time.Duration(len(view.Peers))
	}
	sharedSelection := e.mayRenewSharedSelection(view)
	fixedUDP := view.Active && view.Transport.Mode == "udp" && view.Transport.Scope != 0 && !view.Transport.Failed
	e.udpStep(ctx, view.UDP, steadyUDP || warmUDP || !sharedSelection, steadyUDP && view.steadyUDPProbe,
		budget, preparing, view.extendedUDP, probeDelay, renewal, sharedSelection, !fixedUDP,
		e.hasEstablishedManagedUDPStandby(view), warmUDP && view.warmProbe)
}

func (e *edgeClient) poll(ctx context.Context, failures chan<- error) error {
	ticker := time.NewTicker(edgePollTick)
	defer ticker.Stop()
	renewCtx, stopRenew := context.WithCancel(ctx)
	renewDone := make(chan struct{})
	managedRenewDone := make(chan struct{})
	var udpWork chan edgeUDPStateWork
	var udpWorkerDone chan struct{}
	if e.stateStreamNegotiated {
		udpWork = make(chan edgeUDPStateWork, 1)
		udpWorkerDone = make(chan struct{})
		go func() {
			defer close(udpWorkerDone)
			e.runStateStreamUDP(renewCtx, udpWork)
		}()
	}
	go func() {
		defer close(renewDone)
		e.runInstalledUDPRenewal(renewCtx)
	}()
	go func() {
		defer close(managedRenewDone)
		e.runManagedUDPRenewal(renewCtx)
	}()
	defer func() {
		stopRenew()
		<-renewDone
		<-managedRenewDone
		if udpWorkerDone != nil {
			<-udpWorkerDone
		}
	}()
	var warmSchedule warmWSSSchedule
	var playerClock playerProbeClock

	lastProbe, lastKeepalive, lastLargeWSS := time.Time{}, time.Time{}, time.Time{}
	var view remoteView
	var stateOK bool
	var pendingState <-chan edgeStateReply
	var stateStream <-chan edgePushedState
	var pendingPush *edgePushedState
	var nextState, lastReport, pushUntil time.Time
	fallbackTimer := time.NewTimer(time.Hour)
	fallbackTimer.Stop()
	defer fallbackTimer.Stop()
	if e.stateStreamNegotiated {
		push := make(chan edgePushedState, 1)
		stateStream = push
		go e.runEdgeStateStream(renewCtx, push)
	}
	var udpFirstSince time.Time
	var lastReportedNative nativeReport
	var lastReportedVersion uint64
	var lastReportedProofs [3]bool
	var reportInFlight <-chan edgeNativeReportResult
	wasIdle := false
	wasLightWSS, wasBudgetWSS, wasManagedUDPOnly := false, false, false
	for ctx.Err() == nil {
		e.reap()
		if e.failed.Load() != 0 {
			return errors.New("native retirement bound")
		}
		now := time.Now()
		if pendingPush == nil {
			select {
			case pushed := <-stateStream:
				pendingPush = &pushed
			default:
			}
		}
		if pendingPush != nil {
			pushed := *pendingPush
			pendingPush = nil
			fence, usable := e.pushedStateFence(pushed.issued, now)
			if usable {
				applied, err := e.installRemoteState(ctx, pushed.view, failures, &fence)
				if err != nil {
					return err
				}
				if applied {
					view, stateOK = pushed.view, true
					hold := min(550*time.Millisecond, time.Duration(view.Lease)*time.Millisecond-edgeStatePullHeadroom)
					pushUntil = fence.startedAt.Add(hold)
					pendingState = nil // Discard any older legacy response.
					e.stateCache = edgeStateCache{}
				}
			} else if pushed.issued == 0 {
				// EOF starts polling immediately. A delayed frame is only
				// discarded; it must not invalidate a fresher signed view.
				pushUntil, nextState = time.Time{}, time.Time{}
			}
		}
		if !pushUntil.IsZero() && !now.Before(pushUntil) {
			pushUntil, nextState = time.Time{}, time.Time{}
		}
		if pendingState == nil && !now.Before(pushUntil) &&
			(!stateOK || !now.Before(nextState) || (view.Active && !e.installedPath(view))) {
			nextState = now.Add(steadyControlInterval - edgeSchedulingMargin)
			pendingState = e.requestEdgeState(ctx, now)
		}
		if pendingState != nil {
			var reply edgeStateReply
			select {
			case reply = <-pendingState:
			default:
				if stateOK {
					if renewal, valid := e.installedUDPRenewal(view); valid {
						e.scheduleStateStreamUDP(ctx, udpWork, edgeUDPStateWork{view: view, steady: true, renewal: &renewal})
					}
				}
				select {
				case reply = <-pendingState:
				case pushed := <-stateStream:
					pendingPush = &pushed
					continue
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					continue
				}
			}
			pendingState = nil
			stateOK = false
			if reply.err == nil {
				var err error
				stateOK, err = e.installRemoteState(ctx, reply.view, failures, &reply.fence)
				if err != nil {
					return err
				}
				if stateOK {
					view = reply.view
					if view.idleProbe {
						nextState = reply.fence.startedAt.Add(time.Duration(idleStatePollTicks)*edgePollTick - edgeSchedulingMargin)
					} else if !e.installedPath(view) {
						nextState = reply.fence.startedAt
					}
				}
			}
			if stateOK {
				e.stateCache = reply.cache
			} else {
				e.stateCache = edgeStateCache{}
			}
			now = time.Now()
		}
		idle := stateOK && view.idleProbe
		steady := stateOK && e.installedPath(view)
		pauseUDP := steady && view.Transport.Mode == "wss" && view.pauseUDP && (!e.managedRelayWire || e.fixedLegacyWSS(view))
		if e.udp != nil {
			e.udp.pauseProbes(pauseUDP)
		}
		// Peer-only game routes have no server UDP fallback. Their UDP
		// mapping uses mapSocket independently. Keep the authoritative WSS
		// proofs (including the original size/age limits) as soon as we start.
		controlWSS := e.peerWSSProofOnly(view)
		udpReady := !controlWSS && stateOK && e.udpDestination(false) != nil
		steadyUDP := steady && view.Transport.Mode == "udp" && udpReady
		warmUDP := !idle && !view.Active && view.Transport.Scope == 0 && udpReady
		udpFirst := !controlWSS && stateOK && view.extendedUDP && !idle && !view.Active && view.Transport.Scope == 0 && view.UDP != ""
		if !udpFirst {
			udpFirstSince = time.Time{}
		} else if udpFirstSince.IsZero() {
			udpFirstSince = now
		}
		fixedUDP := stateOK && view.extendedUDP && view.Active && view.Transport.Mode == "udp" && !view.Transport.Failed
		lightWSS := idle || steadyUDP || warmUDP || fixedUDP || (udpFirst && now.Sub(udpFirstSince) < udpFirstProofWindow)
		budgetWSS := steady && view.Transport.Mode == "wss" && view.wssBudget && e.confirmedNativePeers(view)
		managedUDPOnly := stateOK && e.allGamePairsUseManagedUDP(view)
		resumeLargeWSS := wasManagedUDPOnly && !managedUDPOnly && time.Since(lastLargeWSS) >= time.Second-edgeSchedulingMargin
		probeNow := time.Now()
		warmSizesDue, warmScheduled, leavingWarm := warmSchedule.plan(e, view, stateOK, probeNow)
		var largeEcho warmEcho
		var eligible bool
		if budgetWSS && !lightWSS && !warmScheduled && !managedUDPOnly && !leavingWarm && !wasLightWSS && !resumeLargeWSS {
			largeEcho, eligible = e.settledProof(view, probeNow)
		}
		if probeSpreadEnabled && eligible {
			playerClock.lead = proofLead(view)
		}
		adaptive, forceLarge := playerClock.plan(view, lastLargeWSS, probeNow, largeEcho, eligible)
		if e.pilotWSSDown.Load() {
			// Only UDP/STUN probes use the surviving socket after WSS retires.
		} else if lightWSS {
			if time.Since(lastKeepalive) >= idleProbeInterval {
				if err := e.probeSizes(false, []int{64}); err != nil {
					return err
				}
				lastKeepalive = time.Now()
			}
		} else if warmScheduled {
			if len(warmSizesDue) != 0 {
				if err := e.probeSizes(false, warmSizesDue); err != nil {
					return err
				}
				for _, n := range warmSizesDue {
					if n == udpLargeProbeSize {
						lastLargeWSS = probeNow
					} else {
						lastProbe = probeNow
					}
				}
			}
		} else if forceLarge && !managedUDPOnly && !leavingWarm && !wasLightWSS && !resumeLargeWSS && !(wasBudgetWSS && !budgetWSS) && time.Since(lastProbe) < time.Second {
			if err := e.probeSizes(false, []int{udpLargeProbeSize}); err != nil {
				return err
			}
			lastLargeWSS = probeNow
		} else if leavingWarm || (wasLightWSS && !e.freshWarmWSS(view, stateOK, lastProbe, lastLargeWSS, time.Now())) || (wasBudgetWSS && !budgetWSS) || resumeLargeWSS || time.Since(lastProbe) >= time.Second {
			sizes := []int{64, 512}
			if !managedUDPOnly && (leavingWarm || resumeLargeWSS || !budgetWSS || forceLarge || (!adaptive && time.Since(lastLargeWSS) >= wssLargePeriod)) {
				sizes = append(sizes, udpLargeProbeSize)
				lastLargeWSS = probeNow
			}
			if err := e.probeSizes(false, sizes); err != nil {
				return err
			}
			lastProbe = time.Now()
		}
		e.mu.RLock()
		failedPath := e.pathFailed
		path := e.remote.Transport
		e.mu.RUnlock()
		if failedPath && path.Scope != 0 && path.Revision != 0 && !path.Failed {
			_ = e.rpc(ctx, "POST", "/v1/edge/transport-failed", path, nil)
		}
		if idle || controlWSS {
			e.scheduleStateStreamUDP(ctx, udpWork, edgeUDPStateWork{view: view, suspend: true})
		} else if stateOK && !pauseUDP {
			var installed *udpRenewalFence
			if renewal, valid := e.installedUDPRenewal(view); valid {
				installed = &renewal
			}
			e.scheduleStateStreamUDP(ctx, udpWork, edgeUDPStateWork{
				view: view, steady: steadyUDP, warm: warmUDP, renewal: installed,
			})
		}
		e.mu.RLock()
		report := e.native
		report.Verified = map[int]int64{}
		verified := e.verified
		largeAge := activeProbeAge
		if controlWSS || e.remote.Active && e.remote.Transport.Mode == "wss" {
			verified = e.wssVerified
			if budgetWSS {
				largeAge = udpBudgetLargeAge
			}
		}
		if e.remote.Active && e.remote.Transport.Mode == "udp" && e.udp != nil {
			e.udp.mu.Lock()
			if e.udp.budgetLarge {
				largeAge = udpBudgetLargeAge
			}
			if e.udp.extendedBudget {
				largeAge = udpExtendedLargeAge
			}
			verified = map[int]time.Time{}
			for size, at := range e.udp.verified {
				verified[size] = at
			}
			e.udp.mu.Unlock()
			if e.udpDestination(false) == nil {
				verified = map[int]time.Time{}
			}
		}
		for size, at := range verified {
			limit := activeProbeAge
			if size == udpLargeProbeSize {
				limit = largeAge
			}
			if age := time.Since(at).Milliseconds(); age >= 0 && age <= limit.Milliseconds() {
				report.Verified[size] = age
			}
		}
		e.mu.RUnlock()
		native := report
		native.Verified = nil
		var proofs [3]bool
		for i, size := range [...]int{64, 512, udpLargeProbeSize} {
			_, proofs[i] = report.Verified[size]
		}
		select {
		case result := <-reportInFlight:
			reportInFlight = nil
			if result.applied {
				lastReportedVersion, lastReportedNative = result.version, result.native
				lastReportedProofs, lastReport = result.proofs, result.at
			}
		default:
		}
		reportChanged := view.Version != lastReportedVersion || proofs != lastReportedProofs || !reflect.DeepEqual(native, lastReportedNative)
		reportInterval := steadyControlInterval
		if steadyUDP && view.cacheRoutes && view.udpBudget == udpBudgetPolicy && e.confirmedNativePeers(view) {
			reportInterval = time.Second
		}
		reportDue := !steady || reportChanged || now.Sub(lastReport) >= reportInterval-edgeSchedulingMargin
		if idle {
			reportDue = !wasIdle || time.Since(lastReport) >= idleReportInterval
		}
		if report.Installed <= view.Version && reportDue && reportInFlight == nil {
			if e.stateStreamNegotiated {
				reportInFlight = e.sendStateStreamReport(renewCtx, report, edgeNativeReportResult{
					native: native, version: view.Version, proofs: proofs, at: now,
				})
			} else if e.rpc(ctx, "POST", "/v1/edge/report", report, nil) == nil {
				lastReportedVersion, lastReportedNative = view.Version, native
				lastReportedProofs = proofs
				lastReport = now
			}
		}
		wasIdle = idle
		wasLightWSS, wasBudgetWSS, wasManagedUDPOnly = lightWSS, budgetWSS, managedUDPOnly
		var wakeStateFallback <-chan time.Time
		if e.stateStreamNegotiated {
			wakeAt := pushUntil
			if wakeAt.IsZero() && pendingState == nil {
				wakeAt = nextState
				if e.standaloneStream {
					// With no stream, match the normal poll cadence. The
					// scheduling margin is tolerance for an early ticker,
					// not a reason to shorten every polling interval.
					wakeAt = nextState.Add(edgeSchedulingMargin)
				}
			}
			if remaining := time.Until(wakeAt); remaining > 0 {
				fallbackTimer.Reset(remaining)
				wakeStateFallback = fallbackTimer.C
			}
		}
		select {
		case pushed := <-stateStream:
			pendingPush = &pushed
		case <-wakeStateFallback:
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		fallbackTimer.Stop()
	}
	return ctx.Err()
}
func (e *edgeClient) close() {
	e.wssRepetition.stop()
	e.resetUDP()
	e.conn.Close()
	e.data.fail()
	e.control.fail()
	e.mu.Lock()
	nodes := e.nodes
	for _, n := range nodes {
		n.discardMappingLocked()
		n.discardStreamLocked()
	}
	retired := e.retired
	e.retired = nil
	for _, n := range e.nodes {
		b5Retire(n)
	}
	e.nodes = map[uint32]*edgeRoute{}
	e.deadline = time.Time{}
	e.mu.Unlock()
	for _, n := range nodes {
		n.Conn.Close()
	}
	for _, n := range retired {
		n.Node.Conn.Close()
	}
	e.up.clear()
	e.down.clear()
	e.http.CloseIdleConnections()
}

// Retired loopback listeners discard old-generation traffic during the bounded
// native table handoff. Keeping them briefly open avoids ICMP resetting the
// game's shared socket. They never authorize or forward a retired route.
func (e *edgeClient) retire(nodes []*edgeRoute) {
	if len(nodes) == 0 {
		return
	}
	e.mu.Lock()
	for _, n := range nodes {
		n.discardMappingLocked()
		n.discardStreamLocked()
	}
	overflow := len(e.retired)+len(nodes) > 24
	if !overflow {
		for _, n := range nodes {
			e.retired = append(e.retired, retiredRoute{n, time.Now()})
		}
	} else {
		e.failed.Add(1)
	}
	e.mu.Unlock()
	if overflow {
		for _, n := range nodes {
			n.Conn.Close()
		}
	}
}
func (e *edgeClient) reap() {
	e.mu.Lock()
	keep := e.retired[:0]
	closeNodes := []*edgeRoute{}
	for _, n := range e.retired {
		if time.Since(n.At) >= 2*time.Second {
			closeNodes = append(closeNodes, n.Node)
		} else {
			keep = append(keep, n)
		}
	}
	e.retired = keep
	e.mu.Unlock()
	for _, n := range closeNodes {
		n.Conn.Close()
	}
}
func readPrivateLine(reader *bufio.Reader, v any) error {
	b, e := reader.ReadSlice('\n')
	if e != nil || len(b) > 32768 {
		return errors.New("bounded private startup required")
	}
	if strictJSON(b, v) != nil {
		return errors.New("invalid private startup")
	}
	return nil
}
func runEdgeFromStdin(parent context.Context, input io.Reader, readyPath string) error {
	reader := bufio.NewReaderSize(input, 32769)
	var cfg edgeStartup
	if err := readPrivateLine(reader, &cfg); err != nil {
		return err
	}
	created, err := processCreated(cfg.Parent)
	if err != nil || cfg.Parent != uint32(os.Getppid()) || created != cfg.ParentCreated {
		return errors.New("launcher process identity mismatch")
	}
	cfg.peerOnly, _ = parent.Value(peerOnlyKey{}).(bool)
	cfg.directLoopbackPilot, _ = parent.Value(pilotContextKey{}).(bool)
	cfg.directSameHost, _ = parent.Value(sameHostPilotKey{}).(bool)
	cfg.autoPeer, _ = parent.Value(autoPeerKey{}).(bool)
	if yes, _ := parent.Value(allow6Key{}).(bool); yes && cfg.autoPeer && cfg.peerOnly {
		cfg.local6 = own6()
	}
	cfg.shadowProfile, _ = parent.Value(shadowStartupKey{}).(string)
	cfg.publicOptIn, _ = parent.Value(publicPilotKey{}).(bool)
	cfg.directExactLAN, _ = parent.Value(exactLANPilotKey{}).(bool)
	cfg.directWSSLab, _ = parent.Value(pilotWSSKey{}).(bool)
	if cfg.directLoopbackPilot && !cfg.ParentIPC {
		return errors.New("direct loopback pilot requires parent IPC")
	}
	if cfg.ParentIPC {
		return runParentEdge(parent, cfg, reader, readyPath)
	}
	bridge, err := newPipeBridge(cfg.Pipe)
	if err != nil {
		return errors.New("private native pipe unavailable")
	}
	defer bridge.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	edge, err := dialEdge(ctx, cfg)
	if err != nil {
		return err
	}
	defer edge.close()
	failures := make(chan error, 8)
	run := func(f func() error) {
		go func() {
			if err := f(); err != nil {
				select {
				case failures <- err:
				case <-ctx.Done():
				}
			}
		}()
	}
	run(func() error { return edge.writer(ctx) })
	run(func() error { return edge.reader(ctx) })
	run(func() error { return edge.poll(ctx, failures) })
	run(func() error { return bridge.serve(ctx, edge.nativeExchange) })
	run(func() error {
		var identity gameIdentity
		if err := readPrivateLine(reader, &identity); err != nil {
			return err
		}
		if err := bridge.bind(identity); err != nil {
			return err
		}
		if _, err := reader.ReadByte(); err == io.EOF {
			return errors.New("launcher private channel closed")
		}
		return errors.New("unexpected launcher command")
	})
	if readyPath != "" {
		b, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "role": "edge", "transport": "wss", "member_id": cfg.Grant.Member, "native_pipe_ready": true})
		if os.WriteFile(readyPath, b, 0600) != nil {
			return errors.New("edge readiness report unavailable")
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-failures:
		return err
	}
}
