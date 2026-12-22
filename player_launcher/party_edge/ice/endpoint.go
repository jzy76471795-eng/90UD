package partyice

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"sort"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/stun/v4"
)

type Mode uint8

const (
	Disabled Mode = iota
	Loopback
	LAN
	Public
)

type Role uint8

const (
	Controlling Role = iota + 1
	Controlled
)

type State uint8

const (
	Idle State = iota
	Checking
	Connected
	Lost
	Failed
	Closed
)

var ErrDisabled = errors.New("direct ICE is disabled")
var ErrInvalidConfig = errors.New("invalid direct ICE configuration")
var ErrAttemptUsed = errors.New("direct ICE attempt has already been used or closed")
var ErrNotConnected = errors.New("direct ICE transport has no live selected pair")
var ErrNoCandidates = errors.New("no permitted direct ICE candidates gathered")

// AllowRemoteIP must be a stable, concurrency-safe predicate derived from
// authenticated party policy. LAN and Public have no implicit remote allowlist.
// STUN contains explicit UDP endpoints and is only used in Public mode.
type Config struct {
	BorrowMappedSocket                                    bool
	VerifiedHairpin                                       bool
	Mode                                                  Mode
	Role                                                  Role
	Attempt                                               [16]byte
	LocalMember, RemoteMember                             uint32
	STUN                                                  []netip.AddrPort
	ExactLAN                                              LANPair
	MappedSocket                                          *net.UDPConn
	MappedPair                                            PublicPair
	AllowRemoteIP                                         func(netip.Addr) bool
	GatherTimeout, ConnectTimeout                         time.Duration
	KeepaliveInterval, DisconnectedTimeout, FailedTimeout time.Duration
}

type Endpoint struct {
	config                                  Config
	agent                                   *ice.Agent
	exactLANMux                             *ice.UDPMuxDefault
	ctx                                     context.Context
	cancel                                  context.CancelFunc
	gatherDone                              chan struct{}
	changes                                 chan State
	mu                                      sync.Mutex
	state                                   State
	gatherStarted, gathered, connectStarted bool
	lastConsent                             time.Time
	closeOnce                               sync.Once
	closeErr                                error
}

func normalizeConfig(c Config) (Config, error) {
	if c.Mode == Disabled {
		return Config{}, ErrDisabled
	}
	if c.Mode > Public || (c.Role != Controlling && c.Role != Controlled) ||
		c.Attempt == ([16]byte{}) || c.LocalMember == 0 || c.RemoteMember == 0 ||
		c.LocalMember == c.RemoteMember || (c.Mode != Loopback && c.AllowRemoteIP == nil) ||
		(c.Mode != Public && len(c.STUN) != 0) || len(c.STUN) > 2 {
		return Config{}, ErrInvalidConfig
	}
	if c.VerifiedHairpin || c.MappedSocket != nil || c.MappedPair != (PublicPair{}) {
		b := c.bindAddr()
		if c.Mode != Public || c.VerifiedHairpin && !c.MappedPair.ValidHairpin() || !c.VerifiedHairpin && !c.MappedPair.Valid() || !c.AllowRemoteIP(c.MappedPair.Peer.Addr()) ||
			len(c.STUN) != 0 || !b.Addr().Is4() || b.Addr().IsUnspecified() || b.Port() < 1024 ||
			c.MappedSocket.RemoteAddr() != nil {
			return Config{}, ErrInvalidConfig
		}
	}
	if c.ExactLAN != (LANPair{}) && (c.Mode != LAN || !c.ExactLAN.Valid() ||
		!c.AllowRemoteIP(c.ExactLAN.Peer.Addr())) {
		return Config{}, ErrInvalidConfig
	}
	for _, value := range []struct {
		slot     *time.Duration
		fallback time.Duration
	}{
		{&c.GatherTimeout, 3 * time.Second}, {&c.ConnectTimeout, 3 * time.Second},
		{&c.KeepaliveInterval, time.Second}, {&c.DisconnectedTimeout, 5 * time.Second}, {&c.FailedTimeout, 5 * time.Second},
	} {
		if *value.slot == 0 {
			*value.slot = value.fallback
		}
		if *value.slot < 20*time.Millisecond || *value.slot > 30*time.Second {
			return Config{}, ErrInvalidConfig
		}
	}
	if c.KeepaliveInterval >= c.DisconnectedTimeout {
		return Config{}, ErrInvalidConfig
	}
	return c, nil
}

func isPublic(ip netip.Addr) bool {
	if !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	octets := ip.As4()
	a, b, c := octets[0], octets[1], octets[2]
	return !(a == 0 || a >= 224 || a == 100 && b >= 64 && b <= 127 ||
		a == 192 && b == 0 && (c == 0 || c == 2) || a == 198 && (b == 18 || b == 19 || b == 51 && c == 100) ||
		a == 203 && b == 0 && c == 113)
}

func (c Config) allowCandidateIP(ip netip.Addr) bool {
	switch c.Mode {
	case Loopback:
		return ip.Is4() && ip.IsLoopback()
	case LAN:
		return ip.Is4() && ip.IsPrivate()
	case Public:
		return isPublic(ip)
	default:
		return false
	}
}

func (c Config) allowPeerIP(ip netip.Addr) bool {
	return c.allowCandidateIP(ip) && (c.AllowRemoteIP == nil || c.AllowRemoteIP(ip))
}

func stunURLs(config Config) ([]*stun.URI, error) {
	urls := make([]*stun.URI, 0, len(config.STUN))
	seen := make(map[netip.AddrPort]struct{}, len(config.STUN))
	for _, endpoint := range config.STUN {
		ip := endpoint.Addr()
		if !ip.Is4() || endpoint.Port() == 0 || !ip.IsGlobalUnicast() && !ip.IsLoopback() {
			return nil, ErrInvalidConfig
		}
		if _, duplicate := seen[endpoint]; duplicate {
			return nil, ErrInvalidConfig
		}
		seen[endpoint] = struct{}{}
		uri, err := stun.ParseURI("stun:" + endpoint.String())
		if err != nil {
			return nil, ErrInvalidConfig
		}
		urls = append(urls, uri)
	}
	return urls, nil
}

func New(config Config) (*Endpoint, error) {
	config, err := normalizeConfig(config)
	if err != nil {
		return nil, err
	}
	urls, err := stunURLs(config)
	if err != nil {
		return nil, err
	}
	loopbackSTUN := len(config.STUN) != 0
	for _, endpoint := range config.STUN {
		loopbackSTUN = loopbackSTUN && endpoint.Addr().IsLoopback()
	}
	types := []ice.CandidateType{ice.CandidateTypeHost}
	options := []ice.AgentOption{
		ice.WithNetworkTypes([]ice.NetworkType{ice.NetworkTypeUDP4}),
		ice.WithMulticastDNSMode(ice.MulticastDNSModeDisabled),
		ice.WithIPFilter(func(value net.IP) bool {
			ip, ok := netip.AddrFromSlice(value)
			if !ok {
				return false
			}
			ip = ip.Unmap()
			if config.MappedSocket != nil {
				return ip == config.bindAddr().Addr()
			}
			// Public srflx gathering still needs to bind the private local interface.
			return config.allowCandidateIP(ip) || config.Mode == Public && len(urls) != 0 && ip.Is4() && (ip.IsPrivate() || loopbackSTUN && ip.IsLoopback())
		}),
		ice.WithRemoteIPFilter(func(value net.IP) bool {
			ip, ok := netip.AddrFromSlice(value)
			return ok && config.allowPeerIP(ip.Unmap())
		}),
		ice.WithKeepaliveInterval(config.KeepaliveInterval),
		ice.WithDisconnectedTimeout(config.DisconnectedTimeout),
		ice.WithFailedTimeout(config.FailedTimeout),
	}
	if config.Mode == Loopback || loopbackSTUN {
		options = append(options, ice.WithIncludeLoopback())
	}
	if len(urls) != 0 {
		types = append(types, ice.CandidateTypeServerReflexive)
		options = append(options, ice.WithUrls(urls), ice.WithSTUNGatherTimeout(config.GatherTimeout))
	}
	options = append(options, ice.WithCandidateTypes(types))
	var mux *ice.UDPMuxDefault
	if config.MappedSocket != nil {
		mapping := &mappedConn{config.MappedSocket, config.MappedPair.Peer}
		var path net.PacketConn = mapping
		if config.BorrowMappedSocket {
			path = &socketLease{peer: mapping}
		}
		mux = ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: path})
		options = append(options, ice.WithUDPMux(mux))
	}
	if config.ExactLAN.Valid() {
		exact, err := dialExactLAN(config.ExactLAN)
		if err != nil {
			return nil, err
		}
		mux = ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: exact})
		options = append(options, ice.WithUDPMux(mux))
	}
	agent, err := ice.NewAgentWithOptions(options...)
	if err != nil {
		if mux != nil {
			_ = mux.Close()
		}
		return nil, errors.New("cannot initialize direct ICE agent")
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := &Endpoint{agent: agent, exactLANMux: mux, config: config, ctx: ctx, cancel: cancel,
		gatherDone: make(chan struct{}), changes: make(chan State, 1)}
	if agent.OnCandidate(func(candidate ice.Candidate) {
		if candidate == nil {
			close(e.gatherDone)
		}
	}) != nil || agent.OnConnectionStateChange(e.onICEState) != nil {
		e.Close()
		return nil, errors.New("cannot initialize direct ICE callbacks")
	}
	return e, nil
}

func (e *Endpoint) onICEState(state ice.ConnectionState) {
	switch state {
	case ice.ConnectionStateChecking:
		e.publish(Checking)
	case ice.ConnectionStateConnected, ice.ConnectionStateCompleted:
		e.publish(Connected)
	case ice.ConnectionStateDisconnected:
		e.publish(Lost)
	case ice.ConnectionStateFailed:
		e.publish(Failed)
	case ice.ConnectionStateClosed:
		e.publish(Closed)
	}
}

// Changes is a coalesced notification stream. Read State for the current value.
// Loss is sticky for this attempt: a renewed route requires another attempt.
func (e *Endpoint) Changes() <-chan State { return e.changes }
func (e *Endpoint) State() State {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state
}
func (e *Endpoint) publish(state State) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state == state || e.state == Closed || ((e.state == Lost || e.state == Failed) &&
		(state == Checking || state == Connected || state == Lost)) {
		return
	}
	e.state = state
	select {
	case <-e.changes:
	default:
	}
	e.changes <- state
	if state == Closed {
		close(e.changes)
	}
}

func (e *Endpoint) bounded(ctx context.Context, duration time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(ctx, duration)
	stop := context.AfterFunc(e.ctx, cancel)
	return ctx, func() { stop(); cancel() }
}

func (e *Endpoint) Gather(ctx context.Context) (Signal, error) {
	e.mu.Lock()
	if e.gatherStarted || e.state == Closed {
		e.mu.Unlock()
		return Signal{}, ErrAttemptUsed
	}
	e.gatherStarted = true
	e.mu.Unlock()
	ctx, cancel := e.bounded(ctx, e.config.GatherTimeout)
	defer cancel()
	if ctx.Err() != nil {
		e.Close()
		return Signal{}, ctx.Err()
	}
	if err := e.agent.GatherCandidates(); err != nil {
		e.Close()
		return Signal{}, errors.New("cannot gather direct ICE candidates")
	}
	select {
	case <-e.gatherDone:
	case <-ctx.Done():
		e.Close()
		return Signal{}, ctx.Err()
	}
	candidates, err := e.agent.GetLocalCandidates()
	if err != nil {
		e.Close()
		return Signal{}, errors.New("cannot read gathered direct ICE candidates")
	}
	user, password, err := e.agent.GetLocalUserCredentials()
	if err != nil {
		e.Close()
		return Signal{}, errors.New("cannot obtain direct ICE attempt credentials")
	}
	signal := Signal{Attempt: hex.EncodeToString(e.config.Attempt[:]), From: e.config.LocalMember, To: e.config.RemoteMember,
		Ufrag: user, Password: password, Candidates: make([]Candidate, 0, MaxCandidates)}
	for _, candidate := range candidates {
		ip, err := netip.ParseAddr(candidate.Address())
		if e.config.MappedSocket != nil {
			if err == nil && netip.AddrPortFrom(ip, uint16(candidate.Port())) == e.config.bindAddr() {
				signal.Candidates = append(signal.Candidates, Candidate{Endpoint: e.config.MappedPair.Local, Reflexive: true, Priority: candidate.Priority(), Foundation: candidate.Foundation()})
			}
			continue
		}
		if err != nil || !e.config.allowCandidateIP(ip) || e.config.ExactLAN.Valid() &&
			netip.AddrPortFrom(ip, uint16(candidate.Port())) != e.config.ExactLAN.Local {
			continue
		}
		signal.Candidates = append(signal.Candidates, Candidate{
			Endpoint: netip.AddrPortFrom(ip, uint16(candidate.Port())), Reflexive: candidate.Type() == ice.CandidateTypeServerReflexive,
			Priority: candidate.Priority(), Foundation: candidate.Foundation(),
		})
	}
	sort.Slice(signal.Candidates, func(a, b int) bool { return signal.Candidates[a].Priority > signal.Candidates[b].Priority })
	written := 0
	for _, candidate := range signal.Candidates {
		if written == MaxCandidates {
			break
		}
		duplicate := false
		for _, previous := range signal.Candidates[:written] {
			if previous.Endpoint == candidate.Endpoint {
				duplicate = true
				break
			}
		}
		if !duplicate {
			signal.Candidates[written] = candidate
			written++
		}
	}
	signal.Candidates = signal.Candidates[:written]
	if len(signal.Candidates) == 0 {
		e.Close()
		return Signal{}, ErrNoCandidates
	}
	if err := signal.Validate(); err != nil {
		e.Close()
		return Signal{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state == Closed {
		return Signal{}, ErrAttemptUsed
	}
	e.gathered = true
	return signal, nil
}

func (e *Endpoint) candidates(signal Signal) ([]ice.Candidate, error) {
	if err := signal.Validate(); err != nil {
		return nil, err
	}
	if signal.Attempt != hex.EncodeToString(e.config.Attempt[:]) ||
		signal.From != e.config.RemoteMember || signal.To != e.config.LocalMember {
		return nil, ErrUnexpectedPeer
	}
	exact := e.config.ExactLAN
	if e.config.MappedSocket != nil && (len(signal.Candidates) != 1 || !signal.Candidates[0].Reflexive || signal.Candidates[0].Endpoint != e.config.MappedPair.Peer) {
		return nil, ErrUnexpectedPeer
	}
	if exact.Valid() && (len(signal.Candidates) != 1 || signal.Candidates[0].Endpoint != exact.Peer) {
		return nil, ErrUnexpectedPeer
	}
	converted := make([]ice.Candidate, 0, len(signal.Candidates))
	for _, candidate := range signal.Candidates {
		if !e.config.allowPeerIP(candidate.Endpoint.Addr()) || candidate.Reflexive && e.config.Mode != Public {
			return nil, ErrUnexpectedPeer
		}
		addr, port := candidate.Endpoint.Addr().String(), int(candidate.Endpoint.Port())
		var current ice.Candidate
		var err error
		if candidate.Reflexive {
			current, err = ice.NewCandidateServerReflexive(&ice.CandidateServerReflexiveConfig{
				Network: "udp4", Address: addr, Port: port, Component: 1, Priority: candidate.Priority, Foundation: candidate.Foundation,
				RelAddr: "0.0.0.0",
			})
		} else {
			current, err = ice.NewCandidateHost(&ice.CandidateHostConfig{
				Network: "udp4", Address: addr, Port: port, Component: 1, Priority: candidate.Priority, Foundation: candidate.Foundation,
			})
		}
		if err != nil {
			return nil, ErrInvalidSignal
		}
		converted = append(converted, current)
	}
	return converted, nil
}

// Connect completes transport checks. The application must still verify its
// own authenticated, bidirectional payload proof before promoting this path.
func (e *Endpoint) Connect(ctx context.Context, signal Signal) (net.Conn, error) {
	candidates, err := e.candidates(signal)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	if !e.gathered || e.connectStarted || e.state == Closed {
		e.mu.Unlock()
		return nil, ErrAttemptUsed
	}
	e.connectStarted = true
	e.mu.Unlock()
	ctx, cancel := e.bounded(ctx, e.config.ConnectTimeout)
	defer cancel()
	if ctx.Err() != nil {
		e.Close()
		return nil, ctx.Err()
	}
	for _, candidate := range candidates {
		if err := e.agent.AddRemoteCandidate(candidate); err != nil {
			e.Close()
			return nil, errors.New("cannot install authorized direct ICE candidate")
		}
	}
	var connected *ice.Conn
	if e.config.Role == Controlling {
		connected, err = e.agent.Dial(ctx, signal.Ufrag, signal.Password)
	} else {
		connected, err = e.agent.Accept(ctx, signal.Ufrag, signal.Password)
	}
	if err != nil {
		e.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrNotConnected
	}
	initial, err := e.awaitBindingResponse(ctx)
	if err != nil {
		e.Close()
		return nil, err
	}
	e.publish(Connected)
	e.noteConsent(time.Now())
	if !e.canWrite() {
		e.Close()
		return nil, ErrNotConnected
	}
	go e.watchConsent(initial)
	return &guardedConn{Conn: connected, endpoint: e}, nil
}

// Pion checks connectivity continuously with authenticated STUN Binding
// requests. Track replies to our own requests so incoming data or a peer's
// requests alone cannot refresh this attempt's send permission.
func (e *Endpoint) awaitBindingResponse(ctx context.Context) (ice.CandidatePairStats, error) {
	ticker := time.NewTicker(e.consentInterval())
	defer ticker.Stop()
	for {
		stats, available := e.agent.GetSelectedCandidatePairStats()
		if available && stats.Nominated && stats.ResponsesReceived > 0 {
			return stats, nil
		}
		select {
		case <-ctx.Done():
			return ice.CandidatePairStats{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (e *Endpoint) consentInterval() time.Duration {
	return min(250*time.Millisecond, e.config.KeepaliveInterval/2)
}

func (e *Endpoint) watchConsent(previous ice.CandidatePairStats) {
	ticker := time.NewTicker(e.consentInterval())
	defer ticker.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case now := <-ticker.C:
			if e.State() != Connected {
				return
			}
			stats, available := e.agent.GetSelectedCandidatePairStats()
			if available {
				if !stats.Nominated || stats.LocalCandidateID != previous.LocalCandidateID ||
					stats.RemoteCandidateID != previous.RemoteCandidateID {
					e.publish(Lost)
					return
				}
				if stats.ResponsesReceived > previous.ResponsesReceived {
					e.noteConsent(now)
					previous = stats
				}
			}
			if !e.canWrite() {
				e.publish(Lost)
				return
			}
		}
	}
}

func (e *Endpoint) noteConsent(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state == Connected {
		e.lastConsent = now
	}
}

func (e *Endpoint) canWrite() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state == Connected && !e.lastConsent.IsZero() &&
		time.Since(e.lastConsent) < e.config.DisconnectedTimeout
}

type guardedConn struct {
	net.Conn
	endpoint *Endpoint
}

func (c *guardedConn) Write(data []byte) (int, error) {
	if !c.endpoint.canWrite() {
		return 0, ErrNotConnected
	}
	return c.Conn.Write(data)
}
func (c *guardedConn) Close() error { return c.endpoint.Close() }

func (e *Endpoint) Close() error {
	e.closeOnce.Do(func() {
		e.cancel()
		e.publish(Closed)
		e.closeErr = e.agent.Close()
		if e.exactLANMux != nil {
			e.closeErr = errors.Join(e.closeErr, e.exactLANMux.Close())
		}
	})
	return e.closeErr
}
