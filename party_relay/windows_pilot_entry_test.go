//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"debug/pe"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"partyrelay/directparty"
)

type pilotProofServer struct {
	roomPause           atomic.Pointer[roomInstallPause]
	history             signalHistory
	loseCommitReply     atomic.Bool
	missedCommitReply   atomic.Bool
	shadowH2            atomic.Uint32
	shadowWrongProtocol atomic.Uint32
	shadowAccepted      atomic.Uint32
	shadowReady         atomic.Bool
	shadowByMember      map[uint32]bool
	shadowReadyByMember map[uint32]bool

	*serviceHarness
	ca                 string
	installs           atomic.Uint32
	directH2           atomic.Uint32
	directOther        atomic.Uint32
	wssOffers          atomic.Uint32
	compactAccepted    atomic.Uint32
	legacyStateReads   atomic.Uint32
	stateSubscriptions atomic.Uint32
	stopStateStreams   chan struct{}
	status             [600]atomic.Uint32
	secondInstalled    chan struct{}
	allowSecond        chan struct{}
	mu                 sync.Mutex
	verified           map[uint32]bool
}

type stateStreamTraceWriter struct {
	http.ResponseWriter
	status int
	writes int
}

func (w *stateStreamTraceWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *stateStreamTraceWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *stateStreamTraceWriter) Write(data []byte) (int, error) {
	w.writes++
	return w.ResponseWriter.Write(data)
}

func newPilotProofServer(t *testing.T) *pilotProofServer {
	t.Helper()
	return newPilotProofServerAt(t, netip.MustParseAddr("127.0.0.1"))
}

func newExactLANProofServer(t *testing.T) *pilotProofServer {
	t.Helper()
	return newPilotProofServerAt(t, availableLAN(t))
}

func newPilotProofServerAt(t *testing.T, ip netip.Addr, measure ...*testH2Meter) *pilotProofServer {
	t.Helper()
	cert, roots, err := laboratoryTLS(net.IP(ip.AsSlice()))
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "test-ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", netip.AddrPortFrom(ip, 0).String())
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{0x31}, 32)
	relay := newService(key, 16)
	relay.independentControl = true
	relay.directParty = newDirectController(false)
	relay.directParty.pilotAccounts = map[uint32]bool{1: true, 2: true, 3: true, 4: true}
	if ip.IsPrivate() {
		endpoints := reserveExactLAN(t, ip)
		relay.directParty.lanEndpoints = map[uint32]netip.AddrPort{1: endpoints[0], 2: endpoints[1]}
	}
	server := newRelayHTTPServer(relay, cert)
	if len(measure) == 1 {
		listener = measure[0].wrap(listener, server)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, Protocols: edgeHTTPSProtocols(false)}, Timeout: 2 * time.Second}
	p := &pilotProofServer{serviceHarness: &serviceHarness{t: t, s: relay, http: &httptest.Server{URL: "https://" + listener.Addr().String()}, client: client, key: key},
		ca: ca, secondInstalled: make(chan struct{}), allowSecond: make(chan struct{}), stopStateStreams: make(chan struct{}),
		verified: map[uint32]bool{}, shadowByMember: map[uint32]bool{}, shadowReadyByMember: map[uint32]bool{}}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case directRecoveryPath:
			if r.ProtoMajor != 2 || r.TLS == nil || r.TLS.NegotiatedProtocol != "h2" {
				p.shadowWrongProtocol.Add(1)
			} else {
				p.shadowH2.Add(1)
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, 4097))
			if err != nil || len(body) > 4096 {
				http.Error(w, "bad test request", 400)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			recorder := httptest.NewRecorder()
			relay.ServeHTTP(recorder, r)
			var q directRecoveryRequest
			var reply directRecoveryReply
			if recorder.Code == http.StatusOK && json.Unmarshal(body, &q) == nil &&
				json.Unmarshal(recorder.Body.Bytes(), &reply) == nil && (reply.Active.Mode == "relay" || reply.Active.Mode == "relay_udp") {
				if q.Action == "verified" {
					id, err := strconv.ParseUint(r.Header.Get("X-Relay-Member"), 10, 32)
					if err == nil {
						p.mu.Lock()
						p.shadowByMember[uint32(id)] = true
						p.mu.Unlock()
					}
					p.shadowAccepted.Add(1)
				}
				if q.Action == "receive_ready" {
					id, err := strconv.ParseUint(r.Header.Get("X-Relay-Member"), 10, 32)
					if err == nil {
						p.mu.Lock()
						p.shadowReadyByMember[uint32(id)] = true
						p.mu.Unlock()
					}
				}
				if reply.Phase == "committed" && p.loseCommitReply.CompareAndSwap(true, false) {
					p.missedCommitReply.Store(true)
					http.Error(w, "simulated lost commit response", http.StatusServiceUnavailable)
					return
				}
				if reply.Phase == "receive_ready" {
					p.shadowReady.Store(true)
				}
			}
			for name, values := range recorder.Header() {
				w.Header()[name] = values
			}
			w.WriteHeader(recorder.Code)
			_, _ = w.Write(recorder.Body.Bytes())
			return
		case edgeStateStreamPath:
			p.stateSubscriptions.Add(1)
			trace := &stateStreamTraceWriter{ResponseWriter: w}
			ctx, stop := context.WithCancel(r.Context())
			defer stop()
			go func() {
				select {
				case <-p.stopStateStreams:
					stop()
				case <-ctx.Done():
				}
			}()
			relay.ServeHTTP(trace, r.WithContext(ctx))
			t.Logf("stream completed HTTP/%d status=%d frames=%d", r.ProtoMajor, trace.status, trace.writes)
			return
		case "/v1/edge/state":
			p.legacyStateReads.Add(1)
		}
		if r.URL.Path == "/v1/edge" && r.ProtoMajor == 1 && (r.Header.Get(directSignalHeader) == directSignalProfile ||
			r.Header.Get(directSignalHeader) == directLANProfile) {
			p.wssOffers.Add(1)
			if os.Getenv("NINETYUS_TEST_STATE_POLL_ONLY") == "1" {
				r.Header.Del(edgeStateStreamHeader)
			}
		}
		var request directSignalRequest
		if r.URL.Path == directSignalPath {
			if r.ProtoMajor == 2 {
				p.directH2.Add(1)
			} else {
				p.directOther.Add(1)
			}
			data, err := io.ReadAll(io.LimitReader(r.Body, 4097))
			if err != nil || len(data) > 4096 {
				http.Error(w, "bad test request", 400)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			if json.Unmarshal(data, &request) == nil && request.Action == "installed" {
				if p := p.roomPause.Load(); p != nil && request.TrialOf != 0 && request.RoomPhase != 0 && p.count.Add(1) == 2 {
					close(p.pending)
					select {
					case <-p.resume:
					case <-r.Context().Done():
						return
					}
				}
				if p.installs.Add(1) == 2 {
					close(p.secondInstalled)
					select {
					case <-p.allowSecond:
					case <-r.Context().Done():
						return
					}
				}
			}
		}
		if r.URL.Path == directSignalPath {
			snapshot := httptest.NewRecorder()
			relay.ServeHTTP(snapshot, r)
			p.status[snapshot.Code].Add(1)
			if os.Getenv("NINETYUS_PEER_ONLY_TRACE") == "1" {
				id, _ := strconv.ParseUint(r.Header.Get("X-Relay-Member"), 10, 32)
				p.history.record(uint32(id), request, snapshot.Code, snapshot.Body.Bytes())
			}
			if snapshot.Code == http.StatusOK && r.Header.Get("X-Relay-Direct-State") == "active-v1" {
				var message struct {
					Unchanged bool `json:"materials_unchanged"`
				}
				if json.Unmarshal(snapshot.Body.Bytes(), &message) == nil && message.Unchanged {
					p.compactAccepted.Add(1)
				}
			}

			for key, values := range snapshot.Header() {
				for _, value := range values {
					w.Header().Add(key, value)
				}
			}
			w.WriteHeader(snapshot.Code)
			_, _ = w.Write(snapshot.Body.Bytes())
			return
		}
		relay.ServeHTTP(w, r)
	})
	go server.ServeTLS(listener, "", "")
	t.Cleanup(func() { client.CloseIdleConnections(); relay.close(); _ = server.Close() })
	return p
}

type normalPilotWorker struct {
	game                    gameIdentity
	actor, context, peerKey uint32
	native                  *net.UDPConn
	input                   *json.Encoder
	output                  *json.Decoder
	installed, sequence     uint64
	port                    uint16
	ports                   map[uint32]uint16
}

func spawnNormalPilotWorker(t *testing.T, server *pilotProofServer, path string, grant sessionGrant, actor, peerKey uint32, pilot bool) *normalPilotWorker {
	t.Helper()
	return spawnPilotWorkerWithLANWSS(t, server, path, grant, actor, peerKey, pilot, false)
}

func spawnPilotWorkerWithLANWSS(t *testing.T, server *pilotProofServer, path string, grant sessionGrant, actor, peerKey uint32, pilot, lanWSS bool, extra ...string) *normalPilotWorker {
	t.Helper()
	directory := t.TempDir()
	ready := filepath.Join(directory, "party-relay-ready.json")
	native, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { native.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	args := []string{"-mode", "edge", "-ready", ready}
	if pilot && os.Getenv("NINETYUS_TEST_AUTO_LAN") == "1" {
		args = append(args, "-direct-auto")
	} else if pilot && server.s.directParty.lanEndpoints != nil && lanWSS {
		args = append(args, "-direct-exact-lan-wss")
	} else if pilot && server.s.directParty.lanEndpoints != nil {
		args = append(args, "-direct-exact-lan-lab")
	} else if pilot && os.Getenv("NINETYUS_TEST_LAUNCHER_FLAGS") == "1" {
		args = append(args, "-direct-same-host-pilot")
	} else if pilot {
		args = append(args, "-direct-loopback-pilot")
	}
	args = append(args, extra...)
	command := exec.CommandContext(ctx, path, args...)
	command.Dir = directory
	command.Env = append(os.Environ(), "TEMP="+directory, "TMP="+directory)
	command.Stderr = io.Discard
	input, err := command.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil || command.Start() != nil {
		cancel()
		t.Fatal("could not start the real Windows edge entry point")
	}
	t.Cleanup(func() { _ = input.Close(); cancel(); _ = command.Wait() })
	pid := uint32(os.Getpid())
	created, err := processCreated(pid)
	if err != nil {
		t.Fatal(err)
	}
	worker := &normalPilotWorker{game: gameIdentity{PID: pid, Created: created}, actor: actor, context: 1, peerKey: peerKey,
		native: native, input: json.NewEncoder(input), output: json.NewDecoder(output)}
	if err := worker.input.Encode(edgeStartup{Grant: grant, Relay: server.http.URL, CA: server.ca, Parent: pid, ParentCreated: created, ParentIPC: true}); err != nil {
		t.Fatal("could not enter the actual parent-authenticated launcher path")
	}
	waitUDP(t, 3, func() bool {
		body, err := os.ReadFile(ready)
		var state struct {
			PID int  `json:"pid"`
			IPC bool `json:"parent_native_ipc"`
		}
		return err == nil && json.Unmarshal(body, &state) == nil && state.PID == command.Process.Pid && state.IPC
	})
	if err := worker.input.Encode(worker.game); err != nil {
		t.Fatal(err)
	}
	return worker
}

func (w *normalPilotWorker) exchange(t *testing.T) {
	t.Helper()
	raw := make([]byte, 56)
	binary.LittleEndian.PutUint32(raw, w.game.PID)
	binary.LittleEndian.PutUint32(raw[4:], w.actor)
	binary.LittleEndian.PutUint64(raw[8:], w.game.Created)
	binary.LittleEndian.PutUint32(raw[16:], w.actor+100)
	binary.LittleEndian.PutUint32(raw[20:], w.context)
	binary.LittleEndian.PutUint64(raw[24:], w.installed)
	binary.LittleEndian.PutUint16(raw[32:], uint16(w.native.LocalAddr().(*net.UDPAddr).Port))
	binary.LittleEndian.PutUint16(raw[34:], 1)
	binary.LittleEndian.PutUint32(raw[44:], w.peerKey)
	binary.LittleEndian.PutUint32(raw[52:], 1)
	w.sequence++
	payload, err := ipcFrame(1, w.sequence, raw)
	if err != nil {
		t.Fatal(err)
	}
	var reply parentExchange
	if w.input.Encode(parentExchange{Sequence: w.sequence, Frame: base64.StdEncoding.EncodeToString(payload)}) != nil ||
		w.output.Decode(&reply) != nil || reply.Sequence != w.sequence {
		t.Fatal("actual game-private IPC failed")
	}
	view, err := base64.StdEncoding.DecodeString(reply.Frame)
	if err != nil || len(view) < ipcHeader+40 {
		t.Fatal("invalid native-facing route response")
	}
	view = view[ipcHeader:]
	w.installed = binary.LittleEndian.Uint64(view[16:])
	w.port = 0
	count := int(binary.LittleEndian.Uint32(view[36:]))
	if count > 3 || len(view) != 40+40*count {
		t.Fatal("invalid launcher route row count")
	}
	w.ports = make(map[uint32]uint16, count)
	for i := 0; i < count; i++ {
		row := view[40+i*40:]
		w.ports[binary.LittleEndian.Uint32(row)] = binary.LittleEndian.Uint16(row[18:])
	}
	if count == 1 {
		w.port = binary.LittleEndian.Uint16(view[58:])
	}
}

func (p *pilotProofServer) mode(a, b sessionGrant) directparty.Mode {
	lab := p.s.directParty
	lab.mu.Lock()
	defer lab.mu.Unlock()
	team := lab.teams[directparty.Team{Scope: 81, Epoch: 7}]
	if team == nil {
		return directparty.LegacyRelay
	}
	view, found := team.coordinator.Current(directparty.Pair{Low: a.Member, High: b.Member}, time.Now())
	if !found {
		return directparty.LegacyRelay
	}
	return view.Mode
}

func transferPilotBytes(t *testing.T, source, target *normalPilotWorker, frame []byte) {
	t.Helper()
	if _, err := source.native.WriteToUDP(frame, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(source.port)}); err != nil {
		t.Fatal(err)
	}
	_ = target.native.SetReadDeadline(time.Now().Add(750 * time.Millisecond))
	out := make([]byte, maxNative+1)
	count, _, err := target.native.ReadFromUDP(out)
	if err != nil || !bytes.Equal(out[:count], frame) {
		t.Fatal("direct game-to-game delivery failed")
	}
}

func TestWindowsEdgeUsesPushWithoutInterruptingDirectLease(t *testing.T) {
	exe := os.Getenv("NINETYUS_DIRECT_PILOT_EXE")
	if exe == "" {
		t.Skip("requires explicit compiled Windows pilot executable")
	}
	image, err := pe.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	isX86 := image.Machine == pe.IMAGE_FILE_MACHINE_I386
	image.Close()
	if !isX86 {
		t.Fatal("expected the actual Windows x86 pilot")
	}
	fixture := newPilotProofServer(t)
	one, two := fixture.grant(1), fixture.grant(2)
	fixture.bind(one, 1, 101, 11, 1)
	fixture.bind(two, 2, 102, 12, 1)
	a := spawnNormalPilotWorker(t, fixture, exe, one, 101, 12, true)
	b := spawnNormalPilotWorker(t, fixture, exe, two, 102, 11, true)
	if code, _ := fixture.routes([]Member{
		{ID: one.Member, Scope: 81, Epoch: 7, Active: true},
		{ID: two.Member, Scope: 81, Epoch: 7, Active: true},
	}, nil); code != 200 {
		t.Fatal("unable to publish signed party authority")
	}
	pump := func() { a.exchange(t); b.exchange(t) }
	waitUDP(t, 4, func() bool {
		pump()
		select {
		case <-fixture.secondInstalled:
			return true
		default:
			return false
		}
	})
	if fixture.mode(one, two) == directparty.Direct {
		t.Fatal("one installed peer activated transport")
	}
	close(fixture.allowSecond)
	waitUDP(t, 2, func() bool {
		pump()
		return fixture.mode(one, two) == directparty.Direct && a.port != 0 && b.port != 0
	})
	time.Sleep(230 * time.Millisecond)
	pump()
	if fixture.directH2.Load() == 0 || fixture.directOther.Load() != 0 || fixture.wssOffers.Load() != 2 {
		t.Fatal("real clients did not use H1 WSS opt-in and H2 signed direct signaling")
	}
	transferPilotBytes(t, a, b, bytes.Repeat([]byte{0x37}, 8))
	transferPilotBytes(t, b, a, bytes.Repeat([]byte{0x5c}, 8192))
	if fixture.s.nativeForwarded.Load() != 0 {
		t.Fatal("direct data unexpectedly reached normal relay reprojection")
	}
	legacyAtStart := fixture.legacyStateReads.Load()
	// Cross two full ICE consent deadlines. Checking just before the first
	// one can pass even when all post-handshake STUN replies are blocked.
	retest := time.Now().Add(11200 * time.Millisecond)
	heartbeat := time.Now().Add(time.Second)
	for time.Now().Before(retest) {
		time.Sleep(80 * time.Millisecond)
		if !time.Now().Before(heartbeat) {
			if code, _ := fixture.routes([]Member{
				{ID: one.Member, Scope: 81, Epoch: 7, Active: true},
				{ID: two.Member, Scope: 81, Epoch: 7, Active: true},
			}, nil); code != 200 {
				t.Fatal("could not keep test game authority active")
			}
			heartbeat = time.Now().Add(time.Second)
		}
		pump()
	}
	if fixture.mode(one, two) != directparty.Direct {
		t.Fatal("real direct path expired despite both peers continuing to prove the route")
	}
	transferPilotBytes(t, a, b, bytes.Repeat([]byte{0x63}, 8192))
	transferPilotBytes(t, b, a, bytes.Repeat([]byte{0x46}, 8))
	if fixture.s.nativeForwarded.Load() != 0 {
		t.Fatal("continued direct route unexpectedly reprojectioned over relay")
	}
	if fixture.compactAccepted.Load() < 4 {
		t.Fatal("two active workers never adopted the negotiated compact direct state")
	}
	if os.Getenv("NINETYUS_TEST_STATE_POLL_ONLY") == "1" {
		if polled := fixture.legacyStateReads.Load() - legacyAtStart; polled < 10 {
			t.Fatalf("legacy control did not continue polling: %d", polled)
		}
		t.Logf("steady legacy /state polls without negotiated push: %d", fixture.legacyStateReads.Load()-legacyAtStart)
		return
	}
	t.Logf("accepted compact replies while direct data remained active: %d", fixture.compactAccepted.Load())
	if subscriptions := fixture.stateSubscriptions.Load(); subscriptions != 2 {
		t.Fatalf("expected two stable signed H2 subscriptions, got %d", subscriptions)
	}
	if polled := fixture.legacyStateReads.Load() - legacyAtStart; polled > 1 {
		t.Fatalf("legacy /state did not yield to push in steady play, got %d", polled)
	}
	t.Logf("steady /state polls across both workers: %d", fixture.legacyStateReads.Load()-legacyAtStart)
	// A changed private game context must remove the old scope's data path.
	oldPort := a.port
	a.context++
	a.exchange(t)
	if _, err := a.native.WriteToUDP([]byte("old-context"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(oldPort)}); err != nil {
		t.Fatal(err)
	}
	_ = b.native.SetReadDeadline(time.Now().Add(120 * time.Millisecond))
	var old [64]byte
	if _, _, err := b.native.ReadFromUDP(old[:]); err == nil {
		t.Fatal("retired game context delivered on the old route")
	}
	if code, _ := fixture.routes(nil, nil); code != http.StatusOK {
		t.Fatal("could not revoke signed team for push test")
	}
	revokedAt := time.Now()
	for a.port != 0 || b.port != 0 {
		if time.Since(revokedAt) > 600*time.Millisecond {
			t.Fatal("revocation did not arrive ahead of the former lease expiration")
		}
		time.Sleep(20 * time.Millisecond)
		pump()
	}
	t.Logf("both worker native views revoked in %s", time.Since(revokedAt))
	readsBeforeFault := fixture.legacyStateReads.Load()
	close(fixture.stopStateStreams)
	waitUDP(t, 1, func() bool {
		pump()
		return fixture.legacyStateReads.Load() >= readsBeforeFault+2
	})
	t.Log("both workers resumed legacy /state when the HTTP/2 streams closed")
	t.Log("real x86 workers proved UDP and committed twice over signed H2; 8/8192-byte game datagrams did not reach relay")
}

func TestFourRealWindowsWorkersSelectAllSixDirectPairs(t *testing.T) {
	exe := os.Getenv("NINETYUS_DIRECT_PILOT_EXE")
	if exe == "" {
		t.Skip("requires explicit compiled Windows pilot executable")
	}
	fixture := newPilotProofServer(t)
	close(fixture.allowSecond)
	var grants [4]sessionGrant
	var workers [4]*normalPilotWorker
	var members []Member
	for i := range workers {
		account := uint32(i + 1)
		grants[i] = fixture.grant(account)
		fixture.bind(grants[i], account, account+100, account+10, 1)
		workers[i] = spawnNormalPilotWorker(t, fixture, exe, grants[i], account+100, 11+(account%4), true)
		members = append(members, Member{ID: grants[i].Member, Scope: 81, Epoch: 7, Active: true})
	}
	if code, _ := fixture.routes(members, nil); code != 200 {
		t.Fatal("unable to publish signed four-player authority")
	}
	nextHeartbeat := time.Now().Add(900 * time.Millisecond)
	var modeCount map[directparty.Mode]int
	defer func() {
		if t.Failed() {
			t.Logf("pair mode counts %v, 200=%d 400=%d 401=%d 404=%d 409=%d 429=%d", modeCount, fixture.status[200].Load(), fixture.status[400].Load(), fixture.status[401].Load(), fixture.status[404].Load(), fixture.status[409].Load(), fixture.status[429].Load())
		}
	}()
	waitUDP(t, 7, func() bool {
		if !time.Now().Before(nextHeartbeat) {
			if code, _ := fixture.routes(members, nil); code != 200 {
				t.Fatal("unable to renew four-player authority")
			}
			nextHeartbeat = time.Now().Add(900 * time.Millisecond)
		}
		for _, worker := range workers {
			worker.exchange(t)
		}
		modeCount = make(map[directparty.Mode]int)
		for i, a := range grants {
			for _, b := range grants[i+1:] {
				modeCount[fixture.mode(a, b)]++
			}
		}
		return modeCount[directparty.Direct] == 6
	})
	time.Sleep(180 * time.Millisecond)
	for _, worker := range workers {
		worker.exchange(t)
	}
	for i, source := range workers {
		for j, target := range workers {
			if i == j {
				continue
			}
			source.port = source.ports[grants[j].Member]
			if source.port == 0 {
				t.Fatal("missing the per-peer game port")
			}
			transferPilotBytes(t, source, target, bytes.Repeat([]byte{byte(10*i + j)}, 8))
		}
	}
	if fixture.s.nativeForwarded.Load() != 0 {
		t.Fatal("one of the twelve directed flows went through the relay")
	}
	rows := fixture.s.trafficPage(0)["teams"].([]teamSample)
	if len(rows) != 1 || rows[0].Pairs["peer_udp"] != 6 || rows[0].Eligible != 4 {
		t.Fatalf("incorrect four-worker direct routes: %v", rows)
	}
}
