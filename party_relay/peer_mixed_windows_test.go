//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"partyrelay/directparty"
)

// Exercise the actual x86 programs, with synthetic native UDP sockets and parent IPC.
// Only the two public failure codes may leave the child process's stderr.
type mixedWorker struct {
	mediaDir    string
	finishInput func() error
	eventPath   string
	normalPilotWorker
	mismatch, unavailable atomic.Uint32
}

func spawnMixedWorker(t *testing.T, f *pilotProofServer, g sessionGrant, id uint32, legacy bool) *mixedWorker {
	return spawnProfileWorker(t, f, g, id, legacy, false)
}
func spawnProfileWorker(t *testing.T, f *pilotProofServer, g sessionGrant, id uint32, legacy, exact bool) *mixedWorker {
	t.Helper()
	exe := os.Getenv("NINETYUS_PEER_ONLY_EXE")
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready.json")
	reportMode := os.Getenv("Q_ACK_TEST")
	if reportMode != "" {
		ready = filepath.Join(dir, "party-relay-ready.json")
	}
	args := []string{"-mode", "edge", "-ready", ready, "-direct-auto"}
	if exact {
		args[len(args)-1] = "-direct-exact-lan-wss"
	}
	if legacy {
		exe = os.Getenv("NINETYUS_PEER_OLD_EXE")
	} else {
		args = append(args, "-peer-only")
		for _, name := range []string{"report-keep", "pace-consent", "spread-large-proof", "spread-state-retry", "steady-large-proof", "reuse-peer-wss", "reuse-udp-mapping", "opening-wss-score"} {
			if os.Getenv("TEST_N_"+name) == "1" {
				args = append(args, "-"+name)
			}
		}
	}
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("local game socket unavailable")
	}
	t.Cleanup(func() { _ = sock.Close() })
	duration := 115 * time.Second
	if os.Getenv("N_CONTROL_LONG") == "1" {
		duration = 450 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), duration)
	t.Cleanup(cancel)
	if alternate := os.Getenv("NINETYUS_TEST_IPV6_ALT"); alternate != "" && !legacy && !exact {
		if id == 2 {
			exe = alternate
		}
		if id != 3 {
			args = append(args, "-peer-ipv6")
		}
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TEMP="+dir, "TMP="+dir)
	if reportMode != "" {
		opt := "0"
		if reportMode == "both" || reportMode == "one" && id == 1 {
			opt = "1"
		}
		cmd.Env = append(cmd.Env, "NINETYUS_PEER_DIAGNOSTIC=1", "NINETYUS_ACK_BATCH="+opt, "NINETYUS_NATIVE_EVENTS_PIPE=")
	}
	if f := os.Getenv("R_FIGHT_TEST"); f != "" {
		opt := "0"
		if f == "both" || (f == "one" && id == 1) {
			opt = "1"
		}
		cmd.Env = append(cmd.Env, "NINETYUS_FIGHT_PAIR="+opt)
	}
	var evt string
	if os.Getenv("P_TEST_EVENTS") == "both" || os.Getenv("P_TEST_EVENTS") == "one" && id == 1 {
		evt = `\\.\pipe\90us-relay-` + randomHex(16)
		cmd.Env = append(cmd.Env, "NINETYUS_NATIVE_EVENTS_PIPE="+evt)
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal("child input unavailable")
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal("child output unavailable")
	}
	notices, err := cmd.StderrPipe()
	if err != nil || cmd.Start() != nil {
		t.Fatal("unable to start x86 fixture")
	}
	t.Cleanup(func() { _ = input.Close(); cancel(); _ = cmd.Wait() })
	pid := uint32(os.Getpid())
	created, err := processCreated(pid)
	if err != nil {
		t.Fatal("parent not found")
	}
	w := &mixedWorker{mediaDir: dir, finishInput: input.Close, eventPath: evt, normalPilotWorker: normalPilotWorker{game: gameIdentity{PID: pid, Created: created}, actor: 100 + id, context: 1, native: sock, input: json.NewEncoder(input), output: json.NewDecoder(output)}}
	go func() {
		scan := bufio.NewScanner(notices)
		for scan.Scan() {
			switch scan.Text() {
			case "edge path code=peer_version_mismatch":
				w.mismatch.Add(1)
			case "edge path code=peer_unavailable":
				w.unavailable.Add(1)
			}
		}
	}()
	if w.input.Encode(edgeStartup{Grant: g, Relay: f.http.URL, CA: f.ca, Parent: pid, ParentCreated: created, ParentIPC: true}) != nil {
		t.Fatal("worker startup failed")
	}
	waitUDP(t, 4, func() bool {
		b, err := os.ReadFile(ready)
		var r struct {
			PID int  `json:"pid"`
			IPC bool `json:"parent_native_ipc"`
		}
		return err == nil && json.Unmarshal(b, &r) == nil && r.PID == cmd.Process.Pid && r.IPC
	})
	if w.input.Encode(w.game) != nil {
		t.Fatal("game binding failed")
	}
	return w
}

type meshLink [2]int

func meshPair(i, j int) meshLink { return meshLink{min(i, j), max(i, j)} }

type meshFixture struct {
	*pilotProofServer
	workers []*mixedWorker
	members []Member
	next    time.Time
	down    map[meshLink]bool
	solo    bool
	town    []uint32
	rooms   []peerRoomMember
	combat  []peerRoomMember
	batch   []uint32
}

func newPeerMesh(t *testing.T, n, old int) *meshFixture { return newRecoveryMesh(t, n, old, false) }
func newRecoveryMesh(t *testing.T, n, old int, recovery bool) *meshFixture {
	return newMeteredRecoveryMesh(t, n, old, recovery, nil)
}
func newMeteredRecoveryMesh(t *testing.T, n, old int, recovery bool, meter *testH2Meter) *meshFixture {
	t.Helper()
	if os.Getenv("NINETYUS_PEER_ONLY_EXE") == "" || old >= 0 && os.Getenv("NINETYUS_PEER_OLD_EXE") == "" {
		t.Skip("requires x86 fixtures")
	}
	var f *pilotProofServer
	if meter == nil {
		f = newPilotProofServer(t)
	} else {
		f = newPilotProofServerAt(t, netip.MustParseAddr("127.0.0.1"), meter)
		f.s.standaloneStream = true
	}
	close(f.allowSecond)
	f.s.directParty.pilotAccounts = nil
	f.s.enablePeerOnly(true, true, true, true)
	f.s.peerRecovery = recovery
	if os.Getenv("NINETYUS_TEST_IPV6_ALT") != "" {
		f.s.directParty.allowLANWSS = true
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("local discovery unavailable")
	}
	if f.s.attachUDP(conn, conn.LocalAddr().String()) != nil {
		conn.Close()
		t.Fatal("UDP setup failed")
	}
	m := &meshFixture{pilotProofServer: f, down: map[meshLink]bool{}}
	for i := 0; i < n; i++ {
		id := uint32(i + 1)
		g := f.grant(id)
		f.bind(g, id, 100+id, 10+id, 1)
		m.workers = append(m.workers, spawnMixedWorker(t, f, g, id, i == old))
		m.members = append(m.members, Member{ID: g.Member, Scope: 81, Epoch: 7, Active: true})
	}
	return m
}

// Report all peers, including which pair has lost native confirmation.
func (m *meshFixture) tick(t *testing.T) {
	t.Helper()
	if time.Now().After(m.next) {
		roster := m.members
		if m.solo {
			roster = nil
		}
		if code, _ := m.routesWithGate(roster, nil, true, m.town, m.rooms, m.batch, m.combat); code != 200 {
			t.Fatalf("authority status %d", code)
		}
		m.next = time.Now().Add(700 * time.Millisecond)
	}
	for i, w := range m.workers {
		count := len(m.members) - 1
		if m.solo {
			count = 0
		}
		b := make([]byte, 40+16*count)
		le := binary.LittleEndian
		le.PutUint32(b, w.game.PID)
		le.PutUint32(b[4:], w.actor)
		le.PutUint64(b[8:], w.game.Created)
		le.PutUint32(b[16:], w.actor+100)
		le.PutUint32(b[20:], w.context)
		le.PutUint64(b[24:], w.installed)
		le.PutUint16(b[32:], uint16(w.native.LocalAddr().(*net.UDPAddr).Port))
		le.PutUint16(b[34:], uint16(count))
		off := 40
		for j := range m.workers {
			if m.solo || i == j {
				continue
			}
			le.PutUint32(b[off:], uint32(j))
			le.PutUint32(b[off+4:], uint32(11+j))
			if m.down[meshPair(i, j)] {
				le.PutUint32(b[off+8:], 1)
			} else {
				le.PutUint32(b[off+12:], 1)
			}
			off += 16
		}
		w.sequence++
		payload, err := ipcFrame(1, w.sequence, b)
		var response parentExchange
		if err != nil || w.input.Encode(parentExchange{Sequence: w.sequence, Frame: base64.StdEncoding.EncodeToString(payload)}) != nil || w.output.Decode(&response) != nil || response.Sequence != w.sequence {
			t.Fatal("mesh IPC exchange failed")
		}
		wire, err := base64.StdEncoding.DecodeString(response.Frame)
		if err != nil || len(wire) < ipcHeader+40 {
			t.Fatal("invalid mesh response")
		}
		view := wire[ipcHeader:]
		w.installed = le.Uint64(view[16:])
		n := int(le.Uint32(view[36:]))
		if n > 3 || len(view) != 40+40*n {
			t.Fatal("invalid peer list")
		}
		w.ports = map[uint32]uint16{}
		for k := 0; k < n; k++ {
			row := view[40+k*40:]
			w.ports[le.Uint32(row)] = le.Uint16(row[18:])
		}
	}
}

func (m *meshFixture) spin(t *testing.T, d time.Duration) {
	for stop := time.Now().Add(d); time.Now().Before(stop); time.Sleep(25 * time.Millisecond) {
		m.tick(t)
	}
}
func (m *meshFixture) waitPairs(t *testing.T, udp, wss, down, old int) {
	t.Helper()
	var modes map[string]int
	start := time.Now()
	nextTrace := time.Time{}
	defer func() {
		if t.Failed() {
			t.Log("pair counts", modes)
		}
	}()
	waitUDP(t, 7, func() bool {
		m.tick(t)
		teams := m.s.trafficPage(0)["teams"].([]teamSample)
		if len(teams) != 1 {
			return false
		}
		modes = teams[0].Pairs
		if os.Getenv("NINETYUS_PEER_ONLY_TRACE") == "1" && time.Now().After(nextTrace) {
			m.trace(t, start)
			nextTrace = time.Now().Add(300 * time.Millisecond)
		}
		return modes["peer_udp"] == udp && modes["peer_wss"] == wss && modes["unavailable"] == down && modes["incompatible"] == old
	})
	// The server commits on the second install; the first worker still
	// needs one 500 ms multiplayer poll to observe that ACK before sending.
	m.spin(t, 650*time.Millisecond)
	t.Logf("paired UDP=%d WSS=%d unavailable=%d incompatible=%d", udp, wss, down, old)
}

// Only the endpoint loss report is simulated. The clients must negotiate the
// new path themselves and exchange real game datagrams after the transition.
func (m *meshFixture) fallback(t *testing.T, p meshLink, mode string) {
	t.Helper()
	reg := m.s.registry
	reg.mu.RLock()
	s := reg.byID[m.members[p[0]].ID]
	q := directSignalRequest{Action: "probe", Peer: m.members[p[1]].ID, Scope: 81, Epoch: 7, Context: s.report.Native.Context, View: reg.view}
	reg.mu.RUnlock()
	current, err := m.s.exchangeDirectSignal(s, q, time.Now())
	if err != nil {
		t.Fatal("no current authority")
	}
	q.Action = "fallback"
	q.Revision = current.Revision
	r, err := m.s.exchangeDirectSignal(s, q, time.Now())
	if err != nil || r.Mode != mode {
		t.Fatal("unexpected fallback")
	}
	if mode == "unavailable" {
		checkOnlyTerminal(t, r, mode)
		m.down[p] = true
	}
}
func (m *meshFixture) stable(t *testing.T) map[meshLink]directparty.View {
	t.Helper()
	c := m.s.directParty
	c.mu.Lock()
	defer c.mu.Unlock()
	team := c.teams[directparty.Team{Scope: 81, Epoch: 7}]
	if team == nil {
		t.Fatal("lost mesh")
	}
	result := map[meshLink]directparty.View{}
	for i, a := range m.members {
		for j, b := range m.members {
			if i >= j || m.down[meshPair(i, j)] {
				continue
			}
			v, ok := team.coordinator.Inspect(directparty.Pair{Low: min(a.ID, b.ID), High: max(a.ID, b.ID)})
			if !ok || v.Mode != directparty.Direct && v.Mode != directparty.DirectWSS || !time.Now().Before(v.Expires) {
				m.history.dump(t, a.ID, b.ID)
				t.Fatalf("unrelated pair not live: test slots %d-%d known=%v mode=%d rev=%d remaining=%dms metrics=%v", i, j, ok, v.Mode, v.Revision, time.Until(v.Expires).Milliseconds(), m.s.peerMetrics.snapshot())
			}
			result[meshPair(i, j)] = v
		}
	}
	return result
}

// Send each direction of each live pair before reading. The receiving native
// sockets must get exactly their own payloads even with UDP and WSS in flight.
func (m *meshFixture) burst(t *testing.T, round byte) int {
	t.Helper()
	n := 0
	for _, size := range []int{8, 8192} {
		m.tick(t)
		want := make([]map[byte][]byte, len(m.workers))
		for i := range want {
			want[i] = map[byte][]byte{}
		}
		for i, w := range m.workers {
			for j, target := range m.members {
				if i == j || m.down[meshPair(i, j)] {
					continue
				}
				tag := byte(1 + i*4 + j)
				data := bytes.Repeat([]byte{tag, round}, size/2)
				want[j][tag] = data
				port := w.ports[target.ID]
				if port == 0 {
					t.Fatal("no live forwarding port")
				}
				if _, err := w.native.WriteToUDP(data, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)}); err != nil {
					t.Fatal("mesh send failed")
				}
				n++
			}
		}
		until := time.Now().Add(750 * time.Millisecond)
		for j, w := range m.workers {
			_ = w.native.SetReadDeadline(until)
			for len(want[j]) > 0 {
				b := make([]byte, 8193)
				k, _, err := w.native.ReadFromUDP(b)
				if err != nil || k != size || !bytes.Equal(want[j][b[0]], b[:k]) {
					t.Fatalf("unexpected delivery round=%d size=%d outstanding=%d", round, size, len(want[j]))
				}
				delete(want[j], b[0])
			}
		}
	}
	return n
}
func (m *meshFixture) noRelay(t *testing.T) {
	t.Helper()
	total := &m.s.registry.authority.traffic.total
	if m.s.nativeForwarded.Load() != 0 || total.udpGame.snapshot() != (byteSnapshot{}) || total.wssGame.snapshot() != (byteSnapshot{}) {
		t.Fatal("unexpected server game traffic")
	}
	for _, n := range m.s.peerOnlyStatus() {
		if n != 0 {
			t.Fatal("unexpected media attempt")
		}
	}
}
func (m *meshFixture) quiet(t *testing.T, p meshLink) {
	t.Helper()
	for _, i := range p {
		j := p[0] + p[1] - i
		if port := m.workers[i].ports[m.members[j].ID]; port != 0 {
			if _, err := m.workers[i].native.WriteToUDP([]byte("disabled"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)}); err != nil {
				t.Fatal("blocked edge fixture send")
			}
		}
	}
	m.spin(t, 170*time.Millisecond)
	for _, w := range m.workers {
		_ = w.native.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		if _, _, err := w.native.ReadFromUDP(make([]byte, 8193)); err == nil {
			t.Fatal("unexpected post-stop delivery")
		}
	}
}

func (m *meshFixture) trace(t *testing.T, start time.Time) {
	c := m.s.directParty
	c.mu.Lock()
	defer c.mu.Unlock()
	team := c.teams[directparty.Team{Scope: 81, Epoch: 7}]
	if team == nil {
		return
	}
	var rows [][4]int64
	for i, a := range m.members {
		for j, b := range m.members {
			if i >= j {
				continue
			}
			p := directparty.Pair{Low: min(a.ID, b.ID), High: max(a.ID, b.ID)}
			v, ok := team.coordinator.Inspect(p)
			if !ok {
				continue
			}
			row := [4]int64{int64(v.Mode), v.Expires.Sub(start).Milliseconds(), -1, -1}
			if pair := team.pairs[p]; pair != nil {
				for side, r := range pair.consent {
					if !r.at.IsZero() {
						row[side+2] = r.at.Sub(start).Milliseconds()
					}
				}
			}
			rows = append(rows, row)
		}
	}
	t.Logf("elapsed=%d mode/expiry/pending receipts=%v 409=%d 429=%d", time.Since(start).Milliseconds(), rows, m.status[409].Load(), m.status[429].Load())
}

func TestPeerOnlyWindowsSteady(t *testing.T) {
	m := newPeerMesh(t, 4, -1)
	defer func() {
		t.Logf("steady UDP HTTP/2 OK=%d 400=%d 401=%d 409=%d 429=%d", m.status[200].Load(), m.status[400].Load(), m.status[401].Load(), m.status[409].Load(), m.status[429].Load())
	}()
	m.waitPairs(t, 6, 0, 0, 0)
	prior := m.stable(t)
	var sent int
	start := time.Now()
	for i := byte(0); i < 9; i++ {
		for j := 0; j < 3; j++ {
			m.spin(t, 285*time.Millisecond)
			if os.Getenv("NINETYUS_PEER_ONLY_TRACE") == "1" {
				m.trace(t, start)
			}
		}
		for p, v := range m.stable(t) {
			if v.Mode != prior[p].Mode || v.Revision != prior[p].Revision {
				t.Fatal("steady direct pair restarted")
			}
		}
		sent += m.burst(t, i)
	}
	m.noRelay(t)
	if m.status[401].Load() != 0 || m.status[429].Load() != 0 {
		t.Fatal("direct signaling budget exceeded")
	}
	t.Logf("steady UDP, six unchanged revisions, %d exact deliveries", sent)
}

func TestPeerOnlyWindowsMesh(t *testing.T) {
	m := newPeerMesh(t, 4, -1)
	defer func() {
		t.Logf("signal HTTP/2 OK=%d 400=%d 401=%d 409=%d 429=%d", m.status[200].Load(), m.status[400].Load(), m.status[401].Load(), m.status[409].Load(), m.status[429].Load())
	}()
	m.waitPairs(t, 6, 0, 0, 0)
	t.Logf("initial signals OK=%d 409=%d 429=%d", m.status[200].Load(), m.status[409].Load(), m.status[429].Load())
	sent := m.burst(t, 1)
	lost := meshLink{0, 1}
	for _, p := range []meshLink{lost, {0, 2}, {1, 3}} {
		m.fallback(t, p, "probing_wss")
	}
	m.waitPairs(t, 3, 3, 0, 0)
	prior := m.stable(t)
	if len(prior) != 6 {
		t.Fatal("incomplete mesh")
	}
	sent += m.burst(t, 2)
	m.fallback(t, lost, "unavailable")
	m.waitPairs(t, 3, 2, 1, 0)
	m.spin(t, 500*time.Millisecond)
	m.quiet(t, lost)
	for r := byte(3); r <= 6; r++ {
		sent += m.burst(t, r)
		m.spin(t, 820*time.Millisecond)
		latest := m.stable(t)
		if len(latest) != 5 {
			t.Fatal("isolated loss was not local")
		}
		for p, v := range latest {
			if v.Mode != prior[p].Mode || v.Revision != prior[p].Revision {
				t.Fatal("unrelated pair was restarted")
			}
		}
	}
	m.waitPairs(t, 3, 2, 1, 0)
	for i, w := range m.workers {
		if w.mismatch.Load() != 0 || (w.unavailable.Load() > 0) != (i < 2) {
			t.Fatal("unrelated peer alert or missing notice")
		}
	}
	m.noRelay(t)
	if m.status[401].Load() != 0 || m.status[429].Load() != 0 {
		t.Fatal("mixed direct signaling rejected")
	}
	t.Logf("mesh: %d exact deliveries, five remaining revisions stable beyond consent lease, no relay", sent)
}

func TestPeerOnlyWindowsSoak(t *testing.T) {
	if os.Getenv("NINETYUS_PEER_ONLY_SOAK") != "1" {
		t.Skip("select -Soak for a long-lived mixed mesh")
	}
	m := newPeerMesh(t, 4, -1)
	defer func() {
		t.Logf("long mixed HTTP/2 OK=%d 400=%d 401=%d 409=%d 429=%d", m.status[200].Load(), m.status[400].Load(), m.status[401].Load(), m.status[409].Load(), m.status[429].Load())
	}()
	m.waitPairs(t, 6, 0, 0, 0)
	for _, p := range []meshLink{{0, 1}, {0, 2}, {1, 3}} {
		m.fallback(t, p, "probing_wss")
	}
	m.waitPairs(t, 3, 3, 0, 0)
	initial := m.stable(t)
	sent := 0
	start := time.Now()
	for i := byte(1); i <= 75; i++ {
		m.spin(t, time.Until(start.Add(time.Duration(i)*time.Second)))
		for k, v := range m.stable(t) {
			if initial[k].Mode != v.Mode || initial[k].Revision != v.Revision {
				t.Fatal("mixed pair changed during soak")
			}
		}
		if i < 21 || i > 55 {
			sent += m.burst(t, i)
		}
		if i%15 == 0 {
			t.Logf("%ds identical revisions, %d payloads", i, sent)
		}
	}
	m.noRelay(t)
	if m.status[401].Load() != 0 || m.status[429].Load() != 0 {
		t.Fatal("long mixed signaling rejected")
	}
	for _, w := range m.workers {
		if w.mismatch.Load() != 0 || w.unavailable.Load() != 0 {
			t.Fatal("unexpected mixed alert")
		}
	}
}

func TestPeerOnlyWindowsLegacy(t *testing.T) {
	m := newPeerMesh(t, 3, 2)
	m.solo = true
	m.spin(t, 600*time.Millisecond)
	for _, w := range m.workers {
		if w.mismatch.Load() != 0 || w.unavailable.Load() != 0 {
			t.Fatal("solo alert")
		}
	}
	m.down[meshLink{0, 2}] = true
	m.down[meshLink{1, 2}] = true
	m.solo = false
	m.next = time.Time{}
	m.waitPairs(t, 1, 0, 0, 2)
	waitUDP(t, 5, func() bool {
		m.tick(t)
		return m.workers[0].mismatch.Load() > 0 && m.workers[1].mismatch.Load() > 0
	})
	sent := m.burst(t, 1)
	// Attempt from a new client to the old peer; the legacy client is never instructed to forward.
	if port := m.workers[0].ports[m.members[2].ID]; port != 0 {
		if _, err := m.workers[0].native.WriteToUDP([]byte("disabled"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)}); err != nil {
			t.Fatal("incompatible target fixture send")
		}
	}
	m.spin(t, 250*time.Millisecond)
	sock := m.workers[2].native
	_ = sock.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, _, err := sock.ReadFromUDP(make([]byte, 32)); err == nil {
		t.Fatal("legacy client received game data")
	}
	m.noRelay(t)
	m.solo = true
	m.next = time.Time{}
	m.spin(t, 800*time.Millisecond)
	for i, w := range m.workers {
		if len(w.ports) > 0 || w.unavailable.Load() != 0 || i == 2 && w.mismatch.Load() != 0 {
			t.Fatal("solo state after mixed roster")
		}
		session := m.s.registry.lookup(m.members[i].ID)
		if session == nil || !session.connected.Load() || session.closed.Load() {
			t.Fatal("control session interrupted")
		}
	}
	t.Logf("real 1538 solo before and after mixed roster; two version mismatch notices and %d intact 1539 deliveries", sent)
}
