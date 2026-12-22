//go:build windows && localackdiag

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/pe"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

type localACKProcess struct {
	game      gameIdentity
	actor     uint32
	native    *net.UDPConn
	input     *json.Encoder
	output    *json.Decoder
	dir       string
	sequence  uint64
	installed uint64
	port      uint16
}

func spawnLocalACKProcess(t *testing.T, h *serviceHarness, grant sessionGrant, actor uint32, executable string, lifetime time.Duration) *localACKProcess {
	t.Helper()
	dir := t.TempDir()
	ready := filepath.Join(dir, "party-relay-ready.json")
	ca := filepath.Join(dir, "relay-ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.http.Certificate().Raw}), 0600); err != nil {
		t.Fatal("cannot stage synthetic TLS certificate")
	}
	native, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("synthetic native socket failed")
	}
	t.Cleanup(func() { _ = native.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), lifetime)
	command := exec.CommandContext(ctx, executable, "-mode", "edge", "-ready", ready)
	command.Dir = dir
	command.Env = append(os.Environ(), "TEMP="+dir, "TMP="+dir)
	command.Stderr = io.Discard
	in, err := command.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal("private parent pipe unavailable")
	}
	out, err := command.StdoutPipe()
	if err != nil || command.Start() != nil {
		cancel()
		t.Fatal("cannot launch scratch Windows edge")
	}
	t.Cleanup(func() {
		_ = in.Close()
		cancel()
		_ = command.Wait()
	})
	pid := uint32(os.Getpid())
	created, err := processCreated(pid)
	if err != nil {
		t.Fatal("synthetic parent process identity unavailable")
	}
	child := &localACKProcess{game: gameIdentity{PID: pid, Created: created}, actor: actor, native: native,
		input: json.NewEncoder(in), output: json.NewDecoder(out), dir: dir}
	if err := child.input.Encode(edgeStartup{Grant: grant, Relay: h.http.URL, CA: ca,
		Parent: pid, ParentCreated: created, ParentIPC: true}); err != nil {
		t.Fatal("signed startup fixture could not be sent through inherited pipe")
	}
	waitUDP(t, 3, func() bool {
		data, err := os.ReadFile(ready)
		var marker struct {
			PID       int  `json:"pid"`
			ParentIPC bool `json:"parent_native_ipc"`
		}
		return err == nil && json.Unmarshal(data, &marker) == nil && marker.PID == command.Process.Pid && marker.ParentIPC
	})
	if err := child.input.Encode(child.game); err != nil {
		t.Fatal("synthetic game process could not bind")
	}
	return child
}

func (c *localACKProcess) exchange(t *testing.T, plan *localACKPlan) *bool {
	t.Helper()
	raw := make([]byte, 40)
	binary.LittleEndian.PutUint32(raw, c.game.PID)
	binary.LittleEndian.PutUint32(raw[4:], c.actor)
	binary.LittleEndian.PutUint64(raw[8:], c.game.Created)
	binary.LittleEndian.PutUint32(raw[16:], c.actor+100)
	binary.LittleEndian.PutUint32(raw[20:], 1)
	binary.LittleEndian.PutUint64(raw[24:], c.installed)
	binary.LittleEndian.PutUint16(raw[32:], uint16(c.native.LocalAddr().(*net.UDPAddr).Port))
	c.sequence++
	frame, err := ipcFrame(1, c.sequence, raw)
	if err != nil {
		t.Fatal("cannot encode synthetic native snapshot")
	}
	out := parentExchange{Sequence: c.sequence, Frame: base64.StdEncoding.EncodeToString(frame)}
	out.LocalNativeACK = plan
	var reply parentExchange
	if err := c.input.Encode(out); err != nil || c.output.Decode(&reply) != nil || reply.Sequence != c.sequence {
		t.Fatal("private native exchange failed")
	}
	raw, err = base64.StdEncoding.DecodeString(reply.Frame)
	if err != nil || len(raw) < ipcHeader+40 {
		t.Fatal("bad private native reply")
	}
	view := raw[ipcHeader:]
	c.installed = binary.LittleEndian.Uint64(view[16:])
	if binary.LittleEndian.Uint32(view[36:]) == 1 && len(view) == 80 {
		c.port = binary.LittleEndian.Uint16(view[58:])
	}
	return reply.LocalNativeACKArmed
}

func transferLocalACKPayload(t *testing.T, from, to *localACKProcess, data []byte) {
	t.Helper()
	if _, err := from.native.WriteToUDP(data, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(from.port)}); err != nil {
		t.Fatal("synthetic payload not accepted by local socket")
	}
	_ = to.native.SetReadDeadline(time.Now().Add(time.Second))
	buffer := make([]byte, maxNative)
	n, _, err := to.native.ReadFromUDP(buffer)
	if err != nil || !bytes.Equal(buffer[:n], data) {
		t.Fatal("diagnostic changed native payload delivery")
	}
}

func TestLocalACKRealWindowsProcessPair(t *testing.T) {
	executable := os.Getenv("NINETYUS_LOCAL_ACK_EXE")
	if executable == "" {
		t.Skip("explicit executable from this local diagnostic scratch is required")
	}
	file, err := pe.Open(executable)
	if err != nil {
		t.Fatal("cannot read the scratch Windows PE image")
	}
	if file.Machine != pe.IMAGE_FILE_MACHINE_I386 {
		file.Close()
		t.Fatal("the local process fixture requires the actual x86 candidate")
	}
	file.Close()
	durationMS := int64(2200)
	if os.Getenv("NINETYUS_LOCAL_ACK_TEST_FULL_WINDOWS") == "1" {
		durationMS = ackDiagnosticMaxDuration.Milliseconds()
	}
	lifetime := 20*time.Second + 2*time.Duration(durationMS)*time.Millisecond
	h := udpHarness(t)
	one, two := h.grant(1), h.grant(2)
	h.bind(one, 1, 101, 71, 10)
	h.bind(two, 2, 102, 72, 10)
	a, b := spawnLocalACKProcess(t, h, one, 101, executable, lifetime),
		spawnLocalACKProcess(t, h, two, 102, executable, lifetime)
	active := []Member{{ID: one.Member, Scope: 75, Epoch: 1, Active: true},
		{ID: two.Member, Scope: 75, Epoch: 1, Active: true}}
	pump := func() {
		a.exchange(t, nil)
		b.exchange(t, nil)
	}
	// Prove both actual subprocess UDP legs before installing the synthetic group.
	waitUDP(t, 3, func() bool {
		pump()
		first, _ := h.s.registry.lookup(one.Member).udp.routeStatus(time.Now())
		second, _ := h.s.registry.lookup(two.Member).udp.routeStatus(time.Now())
		return first && second
	})
	publish := func() {
		if code, _ := h.routesWithBudget(active, nil, true); code != 200 {
			t.Fatal("synthetic authority installation failed")
		}
	}
	publish()
	waitUDP(t, 2, func() bool {
		pump()
		return a.port != 0 && b.port != 0
	})
	pump()
	digest := sha256.Sum256([]byte(h.http.URL))

	children := []*localACKProcess{a, b}
	requireRefused := func(client *localACKProcess, plan *localACKPlan) {
		t.Helper()
		if accepted := client.exchange(t, plan); accepted == nil || *accepted {
			t.Fatal("ineligible plan did not receive an explicit diagnostic refusal")
		}
	}
	runWindow := func(seqA, seqB uint32) localACKPlan {
		t.Helper()
		start := time.Now().Add(350 * time.Millisecond).UnixMilli()
		plan := localACKPlan{Boot: one.Boot, Pair: [2]uint32{one.Member, two.Member}, RelayURLHash: hex.EncodeToString(digest[:]),
			StartUnixMS: start, DurationMS: durationMS, AutoSlots: true}
		invalid := plan
		invalid.Pair[1] += 100
		requireRefused(a, &invalid)
		for _, child := range children {
			if accepted := child.exchange(t, &plan); accepted == nil || !*accepted {
				t.Fatal("approved synthetic edge did not acknowledge its local diagnostic window")
			}
		}
		invalid = plan
		invalid.StartUnixMS++
		for _, child := range children {
			requireRefused(child, &plan)
			requireRefused(child, &invalid)
		}
		time.Sleep(time.Until(time.UnixMilli(start).Add(40 * time.Millisecond)))
		record := diagReliable(2, seqA)
		transferLocalACKPayload(t, a, b, record)
		time.Sleep(12 * time.Millisecond)
		transferLocalACKPayload(t, a, b, record)
		time.Sleep(12 * time.Millisecond)
		transferLocalACKPayload(t, b, a, diagACK(5, seqA+1, 0, nil))
		time.Sleep(12 * time.Millisecond)
		transferLocalACKPayload(t, a, b, record)
		transferLocalACKPayload(t, b, a, diagReliable(8, seqB))
		transferLocalACKPayload(t, a, b, diagACK(4, seqB, 1, []byte{0x80}))
		filename := "native-ack-window-" + strconv.FormatInt(start, 10) + ".json"
		var reports [2]localACKWindowReport
		var lastPublish, lastPump time.Time
		waitUDP(t, int(durationMS/1000)+5, func() bool {
			now := time.Now()
			if now.Sub(lastPublish) >= 500*time.Millisecond {
				publish()
				lastPublish = now
			}
			if now.Sub(lastPump) >= 100*time.Millisecond {
				pump()
				lastPump = now
			}
			for i, client := range children {
				data, err := os.ReadFile(filepath.Join(client.dir, filename))
				if err != nil {
					return false
				}
				if json.Unmarshal(data, &reports[i]) != nil {
					t.Fatal("partial or malformed aggregate was published")
				}
				for _, forbidden := range [][]byte{[]byte("\"sequence\""), []byte("\"member_id\""), []byte("\"secret\""),
					[]byte("\"launch_token\""), []byte("\"boot\""), []byte("\"pair\""), []byte("\"frame\""),
					[]byte("\"url\""), []byte("\"status\""), []byte("\"payload\"")} {
					if bytes.Contains(data, forbidden) {
						t.Fatal("the local sample retained raw or identifying data")
					}
				}
			}
			return true
		})
		for i, out := range reports {
			flow, reverse := out.LocalIO.DFOToEdge, out.LocalIO.EdgeToDFO
			if i != 0 {
				flow, reverse = reverse, flow
			}
			if !out.Complete || out.StartUnixMS != start || out.DurationMS != durationMS ||
				flow.CumulativeACKMatches != 1 || flow.RetryBeforeObservedACK != 1 ||
				flow.RetryAfterObservedACK != 1 || reverse.SelectiveACKMatches != 1 {
				t.Fatalf("unexpected aggregate from local subprocess %d: %+v", i, out)
			}
			var afterACK uint64
			for _, count := range flow.ACKToRepeatBuckets {
				afterACK += count
			}
			if afterACK != 1 {
				t.Fatal("the ACK-to-repeat interval did not account for the post-ACK retry")
			}
			accepted := 0
			for _, selection := range out.Selection {
				if selection.Accepted != nil && *selection.Accepted && selection.Desired && selection.ResultMS != nil &&
					selection.AppliedMS != nil && selection.DueMS <= selection.StartMS &&
					selection.StartMS <= *selection.ResultMS && *selection.ResultMS <= *selection.AppliedMS {
					accepted++
				}
			}
			if accepted == 0 {
				t.Fatal("no local selection attempt included ordered due, start, accepted response and application times")
			}
			stateSuccess := 0
			for _, event := range out.StateRPC {
				if event.StartMS < 0 || event.StartMS >= durationMS {
					t.Fatal("state RPC start is outside its diagnostic window")
				}
				if event.ResultMS == nil && event.Success == nil {
					continue
				}
				if event.ResultMS == nil || event.Success == nil || *event.ResultMS < event.StartMS || *event.ResultMS >= durationMS {
					t.Fatal("state RPC has inconsistent result timing")
				}
				if *event.Success {
					stateSuccess++
				}
			}
			if stateSuccess == 0 || out.StateRPCOverflow != 0 || out.ViewInvalidatedMS != nil {
				t.Fatal("steady local route lacks usable state RPC timing or lost its fixed view")
			}
		}
		for _, child := range children {
			requireRefused(child, &plan)
		}
		t.Logf("same two x86 workers completed a %d ms window with native ACK and state RPC timing", durationMS)
		return plan
	}
	first := runWindow(100, 43)
	second := runWindow(200, 143)
	if second.StartUnixMS < first.StartUnixMS+first.DurationMS {
		t.Fatal("the two accepted windows overlapped")
	}
}
