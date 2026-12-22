package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitUDP(t *testing.T, seconds int, predicate func() bool) {
	t.Helper()
	end := time.Now().Add(time.Duration(seconds) * time.Second)
	for !predicate() {
		if time.Now().After(end) {
			t.Fatal("bounded UDP condition timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestEstablishedUDPSelectionSurvivesOneLateRenewal(t *testing.T) {
	now := time.Now()
	u := selectedUDP(now, 10001)
	u.extendedSelection = true
	u.selectedAt = now.Add(-1300 * time.Millisecond)
	if addr, reason := u.destinationStatus(now, false, false); addr == nil {
		t.Fatalf("fresh endpoint lost after a delayed renewal: %v", reason)
	}
	if addr, _ := u.destinationStatus(now, false, true); addr != nil {
		t.Fatal("renewal grace admitted a new route")
	}
	u.selectedAt = now.Add(-udpSelectionGrace)
	if addr, reason := u.destinationStatus(now, false, false); addr != nil || reason != dropUDPSelectionExpired {
		t.Fatalf("expired UDP selection was retained: %v", reason)
	}
	u.selectedAt = now
	u.selected = false
	if addr, reason := u.destinationStatus(now, false, false); addr != nil || reason != dropUDPSelectionWithdrawn {
		t.Fatalf("withdrawn UDP selection was retained: %v", reason)
	}
}
func udpHarness(t *testing.T, limits ...udpIngressLimits) *serviceHarness {
	h := harness(t)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if err = h.s.attachUDP(conn, conn.LocalAddr().String(), limits...); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	return h
}
func productTestEdge(t *testing.T, h *serviceHarness, g sessionGrant, actor uint32) (*edgeClient, *net.UDPConn) {
	return productTestEdgeWithExtensions(t, h, g, actor, true)
}

func productTestEdgeWithExtensions(t *testing.T, h *serviceHarness, g sessionGrant, actor uint32, extensions bool) (*edgeClient, *net.UDPConn) {
	t.Helper()
	scratch := t.TempDir()
	cert := filepath.Join(scratch, "udp-test-ca-"+randomHex(8)+".pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.http.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e, err := dialEdgeWithExtensions(ctx, edgeStartup{Grant: g, Relay: h.http.URL, CA: cert}, extensions)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	native, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		e.close()
		cancel()
		t.Fatal(err)
	}
	e.nativeExchange(nativeReport{Actor: actor, Socket: 100 + actor, Port: uint16(native.LocalAddr().(*net.UDPAddr).Port), Context: 1})
	failures := make(chan error, 16)
	var workers sync.WaitGroup
	run := func(f func() error) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if err := f(); err != nil {
				select {
				case failures <- err:
				default:
				}
			}
		}()
	}
	run(func() error { return e.writer(ctx) })
	run(func() error { return e.reader(ctx) })
	run(func() error { return e.poll(ctx, failures) })
	run(func() error {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				e.mu.RLock()
				n := e.native
				n.Installed = e.published
				e.mu.RUnlock()
				e.nativeExchange(n)
			}
		}
	})
	t.Cleanup(func() { cancel(); e.close(); native.Close(); workers.Wait() })
	return e, native
}
func nativeRoundTrip(t *testing.T, from, to *edgeClient, a, b *net.UDPConn, size int) {
	t.Helper()
	p := bytes.Repeat([]byte{byte(size%251 + 1)}, size)
	from.mu.RLock()
	n := from.nodes[to.cfg.Grant.Member]
	var port int
	if n != nil {
		port = int(n.Route.Local)
	}
	from.mu.RUnlock()
	if port == 0 {
		t.Fatal("native adapter route absent")
	}
	if _, err := a.WriteToUDP(p, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}); err != nil {
		t.Fatal(err)
	}
	b.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 8193)
	sizeRead, _, err := b.ReadFromUDP(buf)
	if err != nil || !bytes.Equal(p, buf[:sizeRead]) {
		t.Fatalf("opaque native boundary size=%d: %v", size, err)
	}
}
func TestProductUDPTLSReturnProofEndpointAndReplay(t *testing.T) {
	h := udpHarness(t)
	g := h.grant(1)
	e, native := productTestEdge(t, h, g, 101)
	_ = native
	h.bind(g, 1, 101, 71, 10)
	waitUDP(t, 5, func() bool { return e.udpDestination(false) != nil })
	s := h.s.registry.lookup(g.Member)
	s.udp.mu.Lock()
	old := *s.udp.endpoint
	generation := s.udp.generation
	s.udp.mu.Unlock()
	if generation == "" {
		t.Fatal("UDP selected without TLS receipt")
	}
	// Valid encrypted data from a different local port cannot replace an
	// established endpoint, even with this synthetic session's own key.
	stranger, err := net.DialUDP("udp4", nil, h.s.udp.conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer stranger.Close()
	frames, err := e.up.encodeKind(g.Member, g.Member, ^uint64(0), 1, bytes.Repeat([]byte{0x37}, 64), 2)
	if err != nil {
		t.Fatal(err)
	}
	before := h.s.udp.rejected.Load()
	stranger.Write(frames[0])
	waitUDP(t, 2, func() bool { return h.s.udp.rejected.Load() > before })
	s.udp.mu.Lock()
	unchanged := sameUDP(s.udp.endpoint, &old)
	s.udp.mu.Unlock()
	if !unchanged {
		t.Fatal("unauthorized UDP endpoint replacement")
	}
	// Rebind the actual product edge. It must repeat TLS + returned UDP proof.
	e.resetUDP()
	waitUDP(t, 6, func() bool { return e.udpDestination(false) != nil })
	s.udp.mu.Lock()
	changed := !sameUDP(s.udp.endpoint, &old) && s.udp.generation != generation
	s.udp.mu.Unlock()
	if !changed {
		t.Fatal("new endpoint not independently confirmed")
	}
	before = h.s.udp.rejected.Load()
	stranger.Write(frames[0])
	waitUDP(t, 2, func() bool { return h.s.udp.rejected.Load() > before })
	// A recorded challenge cannot be used again after its TLS confirmation.
	secret, _ := hex.DecodeString(g.Secret)
	captured := challengeFrame(&relaySession{grant: g, secret: secret}, 1, generation, "")
	before = h.s.udp.rejected.Load()
	stranger.Write(captured)
	waitUDP(t, 2, func() bool { return h.s.udp.rejected.Load() > before })
}

func TestLongerLargeProbeRenewalOnlyCoversCurrentUDPAttempt(t *testing.T) {
	v := newService(make([]byte, 32), 4)
	s := &relaySession{grant: sessionGrant{Member: 1}, udp: &sessionUDP{}}
	now := time.Now()
	endpoint := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 21000}
	s.udp.endpoint = endpoint
	s.udp.generation = "generation"
	s.udp.lastReceive = now
	s.udp.probes = map[int]time.Time{64: now, 512: now, udpLargeProbeSize: now.Add(-1700 * time.Millisecond)}
	s.path.view = pathView{Scope: 9, Epoch: 1, Mode: "udp", Revision: 1}
	s.path.endpoint = endpoint.String()
	a := v.registry.authority
	a.members[1] = Member{ID: 1, Scope: 9, Epoch: 1, Active: true}
	a.heartbeat, a.expires = now, now.Add(3*time.Second)
	if v.selectUDP(s, now, "generation", true, false) {
		t.Fatal("legacy edge received extended proof validity")
	}
	if !v.selectUDP(s, now, "generation", true, true) {
		t.Fatal("proven current UDP path did not accept its extended large proof")
	}
	if current := s.transport(9, 1, now); current.Mode != "udp" || current.Failed {
		t.Fatalf("current UDP attempt lost its path: %+v", current)
	}
	if next := s.transport(9, 2, now); next.Mode != "wss" {
		t.Fatalf("new attempt borrowed the previous attempt's extended proof: %+v", next)
	}
	if v.selectUDP(s, now, "generation", true, true) {
		t.Fatal("WSS path accepted an extended UDP proof")
	}
	s.udp.probes[udpLargeProbeSize] = now
	if !v.selectUDP(s, now, "generation", true, true) {
		t.Fatal("fresh proofs did not renew UDP readiness")
	}
	if next := s.transport(9, 3, now); next.Mode != "udp" {
		t.Fatalf("new attempt could not use fresh UDP proofs: %+v", next)
	}
	a.members[1] = Member{ID: 1, Scope: 9, Epoch: 3, Active: true}
	s.udp.probes[512] = now.Add(-1700 * time.Millisecond)
	s.udp.probes[udpLargeProbeSize] = now.Add(-4 * time.Second)
	if v.selectUDPWithBudget(s, now, "generation", true, true, true) {
		t.Fatal("edge enabled the larger budget without opt-in from the controller")
	}
	a.establishedUDPBudget = true
	if !v.selectUDPWithBudget(s, now, "generation", true, true, true) {
		t.Fatal("existing route could not renew with its controller-approved budget")
	}
	s.udp.probes[udpLargeProbeSize] = now
	if next := s.transport(9, 4, now); next.Mode != "wss" {
		t.Fatalf("a new attempt accepted a stale medium probe: %+v", next)
	}
}

func TestProductUDPFixedAttemptBlackholeMixedLegAndFreshRecovery(t *testing.T) {
	h := udpHarness(t)
	// A bounded, owned application-layer NAT path supplies silent loss without
	// changing firewall/VPN/OS settings. The server still owns a real UDP socket.
	proxy, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	h.s.udp.public = proxy.LocalAddr().String()
	var blocked atomic.Bool
	var blockedMember atomic.Uint32
	var upstreamProbes atomic.Uint64
	var proxyDone sync.WaitGroup
	proxyDone.Add(1)
	go func() {
		defer proxyDone.Done()
		buf := make([]byte, 1501)
		clients := map[uint32]*net.UDPAddr{}
		relay := h.s.udp.conn.LocalAddr().(*net.UDPAddr)
		for {
			size, addr, err := proxy.ReadFromUDP(buf)
			if err != nil {
				return
			}
			raw := buf[:size]
			fromRelay := sameUDP(addr, relay)
			var member uint32
			if len(raw) == 128 && string(raw[:4]) == "RUC1" {
				member = uint32(raw[8])<<24 | uint32(raw[9])<<16 | uint32(raw[10])<<8 | uint32(raw[11])
			} else {
				header, err := parseHeader(raw)
				if err != nil {
					continue
				}
				if fromRelay {
					member = header.Target
				} else {
					member = header.Source
					if header.Kind == 2 && header.Index == 0 {
						upstreamProbes.Add(1)
					}
				}
			}
			if blocked.Load() || (blockedMember.Load() != 0 && blockedMember.Load() == member) {
				continue
			}
			if fromRelay {
				if dest := clients[member]; dest != nil {
					proxy.WriteToUDP(raw, dest)
				}
			} else {
				copyAddr := *addr
				clients[member] = &copyAddr
				proxy.WriteToUDP(raw, relay)
			}
		}
	}()
	t.Cleanup(func() { proxy.Close(); proxyDone.Wait() })
	a, b := h.grant(1), h.grant(2)
	h.bind(a, 1, 101, 71, 10)
	h.bind(b, 2, 102, 72, 10)
	ea, na := productTestEdge(t, h, a, 101)
	eb, nb := productTestEdge(t, h, b, 102)
	waitUDP(t, 6, func() bool { return ea.udpDestination(false) != nil && eb.udpDestination(false) != nil })
	var routeMu sync.Mutex
	route := []Member{{ID: a.Member, Scope: 9, Epoch: 1, Active: true}, {ID: b.Member, Scope: 9, Epoch: 1, Active: true}}
	var pending []Member
	var budget bool
	if code, _ := h.routes(route, nil); code != 200 {
		t.Fatal("authority")
	}
	// Renew the actual signed authority and retain real DLL installation gating.
	ctx, cancel := context.WithCancel(context.Background())
	var keeper sync.WaitGroup
	keeper.Add(1)
	go func() {
		defer keeper.Done()
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				routeMu.Lock()
				h.routesWithBudget(route, pending, budget)
				routeMu.Unlock()
			}
		}
	}()
	t.Cleanup(func() { cancel(); keeper.Wait() })
	newAttempt := func(scope, epoch uint64, amode, bmode string) {
		routeMu.Lock()
		route = []Member{{ID: a.Member, Scope: scope, Epoch: epoch, Active: true}, {ID: b.Member, Scope: scope, Epoch: epoch, Active: true}}
		pending = nil
		code, _ := h.routesWithBudget(route, nil, budget)
		routeMu.Unlock()
		if code != 200 {
			t.Fatal("new attempt authority")
		}
		waitUDP(t, 6, func() bool {
			ea.mu.RLock()
			ap := ea.remote.Transport
			ea.mu.RUnlock()
			eb.mu.RLock()
			bp := eb.remote.Transport
			eb.mu.RUnlock()
			header := Header{Kind: 1, Source: a.Member, Target: b.Member, Scope: scope, Epoch: epoch}
			return ap.Scope == scope && bp.Scope == scope && ap.Mode == amode && bp.Mode == bmode && ea.permits(header) && eb.permits(header)
		})
	}
	newAttempt(9, 1, "udp", "udp")
	for _, size := range []int{64, 512, 8192} {
		nativeRoundTrip(t, ea, eb, na, nb, size)
		nativeRoundTrip(t, eb, ea, nb, na, size)
	}
	if h.s.udp.nativeReceived.Load() != 6 || h.s.udp.nativeSent.Load() != 6 {
		t.Fatal("native UDP carrier not exercised")
	}
	s := h.s.registry.lookup(a.Member)
	readProbes := func() [3]time.Time {
		s.udp.mu.Lock()
		defer s.udp.mu.Unlock()
		return [3]time.Time{s.udp.probes[64], s.udp.probes[512], s.udp.probes[udpLargeProbeSize]}
	}
	lastProbes := readProbes()
	var probes [3]int
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
		nativeRoundTrip(t, ea, eb, na, nb, 38)
		nativeRoundTrip(t, eb, ea, nb, na, 38)
		if path := s.transport(9, 1, time.Now()); path.Failed || path.Mode != "udp" {
			t.Fatalf("steady UDP path changed while spacing out large probes: %+v", path)
		}
		next := readProbes()
		for i, probe := range next {
			if probe != lastProbes[i] {
				probes[i]++
			}
		}
		lastProbes = next
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("established UDP, 6s: 64-byte=%d 512-byte=%d 8192-byte=%d", probes[0], probes[1], probes[2])
	if probes[0] < 7 || probes[1] != probes[0] || probes[2] < 4 || probes[2]*4 > probes[0]*3 {
		t.Fatalf("unexpected steady UDP probe frequencies: %v", probes)
	}
	confirm := func(e *edgeClient, key uint32) {
		e.mu.Lock()
		e.native.Peers = []nativePeer{{Key: key, Confirmed: true}}
		e.mu.Unlock()
	}
	routeMu.Lock()
	budget = true
	code, _ := h.routesWithBudget(route, nil, budget)
	routeMu.Unlock()
	if code != 200 {
		t.Fatal("signed controller did not opt in to the probe budget")
	}
	waitUDP(t, 3, func() bool {
		confirm(ea, 72)
		confirm(eb, 71)
		now := time.Now()
		return s.udp.budgetedPath(now, s.transport(9, 1, now))
	})
	lastProbes = readProbes()
	probes = [3]int{}
	for deadline := time.Now().Add(9 * time.Second); time.Now().Before(deadline); {
		nativeRoundTrip(t, ea, eb, na, nb, 38)
		nativeRoundTrip(t, eb, ea, nb, na, 38)
		next := readProbes()
		for i, probe := range next {
			if probe != lastProbes[i] {
				probes[i]++
			}
		}
		lastProbes = next
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("confirmed UDP party, 9s: 64-byte=%d 512-byte=%d 8192-byte=%d", probes[0], probes[1], probes[2])
	if probes[0] < 11 || probes[1] < 5 || probes[1] > 7 || probes[2] < 1 || probes[2] > 2 {
		t.Fatalf("unexpected confirmed UDP probe frequencies: %v", probes)
	}
	routeMu.Lock()
	pending = []Member{{ID: a.Member, Scope: 10, Epoch: 2}, {ID: b.Member, Scope: 10, Epoch: 2}}
	code, _ = h.routesWithBudget(route, pending, budget)
	routeMu.Unlock()
	if code != 200 {
		t.Fatal("could not prewarm the next route while budgeted")
	}
	waitUDP(t, 3, func() bool {
		return readProbes()[2].After(lastProbes[2])
	})
	nativeRoundTrip(t, ea, eb, na, nb, 38)
	ea.mu.RLock()
	oldPort := ea.nodes[b.Member].Route.Local
	ea.mu.RUnlock()
	blockedMember.Store(a.Member)
	waitUDP(t, 4, func() bool { return h.s.registry.lookup(a.Member).transport(9, 1, time.Now()).Failed })
	waitUDP(t, 3, func() bool {
		return !ea.permits(Header{Kind: 1, Source: a.Member, Target: b.Member, Scope: 9, Epoch: 1})
	})
	sent := ea.sent.Load()
	na.WriteToUDP([]byte("must not fall back"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(oldPort)})
	nb.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if _, _, err = nb.ReadFromUDP(make([]byte, 64)); err == nil {
		t.Fatal("failed native attempt silently changed carrier")
	}
	if ea.sent.Load() != sent {
		t.Fatal("dropped old packet counted as sent")
	}
	newAttempt(10, 2, "wss", "udp")
	for _, size := range []int{64, 512, 8192} {
		nativeRoundTrip(t, ea, eb, na, nb, size)
		nativeRoundTrip(t, eb, ea, nb, na, size)
	}
	blocked.Store(true)
	waitUDP(t, 4, func() bool { return h.s.registry.lookup(b.Member).transport(10, 2, time.Now()).Failed })
	newAttempt(11, 3, "wss", "wss")
	nativeRoundTrip(t, ea, eb, na, nb, 8192)
	nativeRoundTrip(t, eb, ea, nb, na, 8192)
	waitUDP(t, 3, func() bool {
		for _, edge := range []*edgeClient{ea, eb} {
			edge.udp.mu.Lock()
			paused := edge.udp.paused
			edge.udp.mu.Unlock()
			if !paused {
				return false
			}
		}
		return true
	})
	blocked.Store(false)
	blockedMember.Store(0)
	standbyProbes := upstreamProbes.Load()
	for deadline := time.Now().Add(1700 * time.Millisecond); time.Now().Before(deadline); {
		nativeRoundTrip(t, ea, eb, na, nb, 38)
		nativeRoundTrip(t, eb, ea, nb, na, 38)
		time.Sleep(50 * time.Millisecond)
	}
	if after := upstreamProbes.Load(); after != standbyProbes {
		t.Fatalf("fixed WSS sent %d standby UDP probes", after-standbyProbes)
	}
	t.Log("fixed WSS: zero UDP probes while short game datagrams continued in both directions")
	routeMu.Lock()
	pending = []Member{{ID: a.Member, Scope: 12, Epoch: 4}, {ID: b.Member, Scope: 12, Epoch: 4}}
	code, _ = h.routesWithBudget(route, pending, budget)
	routeMu.Unlock()
	if code != 200 {
		t.Fatal("could not reserve pending route")
	}
	wakeStart := time.Now()
	waitUDP(t, 6, func() bool { return ea.udpDestination(false) != nil && eb.udpDestination(false) != nil })
	t.Logf("authorized pending route woke UDP in %v", time.Since(wakeStart).Round(time.Millisecond))
	before := h.s.udp.nativeSent.Load()
	nativeRoundTrip(t, ea, eb, na, nb, 8192)
	nativeRoundTrip(t, eb, ea, nb, na, 8192)
	if h.s.udp.nativeSent.Load() != before {
		t.Fatal("same WSS attempt switched to recovered UDP")
	}
	newAttempt(12, 4, "udp", "udp")
	nativeRoundTrip(t, ea, eb, na, nb, 8192)
	nativeRoundTrip(t, eb, ea, nb, na, 8192)
	if h.s.udp.nativeSent.Load() != before+2 {
		t.Fatal("fresh attempt did not use recovered UDP")
	}
	if ea.failed.Load() != 0 || eb.failed.Load() != 0 || !h.s.registry.lookup(a.Member).connected.Load() || !h.s.registry.lookup(b.Member).connected.Load() {
		t.Fatal("path failure killed control session")
	}
}

func TestCompactUDPWithPriorEdgeInSameParty(t *testing.T) {
	h := udpHarness(t)
	a, b := h.grant(1), h.grant(2)
	h.bind(a, 1, 101, 71, 10)
	h.bind(b, 2, 102, 72, 10)
	modern, na := productTestEdge(t, h, a, 101)
	prior, nb := productTestEdgeWithExtensions(t, h, b, 102, false)
	if !modern.compactUDP || prior.compactUDP || !h.s.registry.lookup(a.Member).compactUDP || h.s.registry.lookup(b.Member).compactUDP {
		t.Fatal("compact UDP negotiation was not per-client")
	}
	waitUDP(t, 6, func() bool { return modern.udpDestination(false) != nil && prior.udpDestination(false) != nil })
	if code, _ := h.routes([]Member{{ID: a.Member, Scope: 9, Epoch: 1, Active: true}, {ID: b.Member, Scope: 9, Epoch: 1, Active: true}}, nil); code != 200 {
		t.Fatal("authority")
	}
	header := Header{Kind: 1, Source: a.Member, Target: b.Member, Scope: 9, Epoch: 1}
	waitUDP(t, 3, func() bool { return modern.permits(header) && prior.permits(header) })
	for _, size := range []int{38, compactUDPLimit, compactUDPLimit + 1, 8192} {
		nativeRoundTrip(t, modern, prior, na, nb, size)
		nativeRoundTrip(t, prior, modern, nb, na, size)
	}
	if h.s.udp.nativeSent.Load() != 8 || h.s.udp.nativeReceived.Load() != 8 {
		t.Fatal("mixed-format datagrams did not all use UDP")
	}
}
