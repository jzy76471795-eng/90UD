//go:build nativeeventprocess

package main

import (
	partypayload "90us.local/direct-party-payload"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestPNativeProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	path := filepath.Join("..", "joint-1539s", "native", "native-owner-s.exe")
	useBroker := os.Getenv("Q_TEST_BROKER") == "1"
	if useBroker {
		path = filepath.Join("..", "joint-1539s", "launcher-check", "BrokerOwner.exe")
	}
	processCtx, stopProcess := context.WithTimeout(context.Background(), 9*time.Second)
	defer stopProcess()
	child := exec.CommandContext(processCtx, path)
	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(output)
	if err = child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		input.Close()
		if err := child.Wait(); err != nil {
			t.Errorf("native owner: %v", err)
		}
	}()
	var port uint16
	var socket uint32
	if _, err = fmt.Fscan(reader, &port, &socket); err != nil {
		t.Fatal(err)
	}
	name := `\\.\pipe\90us-relay-` + randomHex(16)
	bridge, err := newPipeBridge(name)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	endpoint, publisher := name, os.Getpid()
	if useBroker {
		fixture := filepath.Join("..", "joint-1539s", "launcher-check", "bin", "Release", "net8.0-windows", "Fixture.dll")
		cmd := exec.CommandContext(processCtx, filepath.Join(os.Getenv("DOTNET_ROOT"), "dotnet.exe"), fixture, "broker")
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal("broker input")
		}
		out, err := cmd.StdoutPipe()
		if err != nil || cmd.Start() != nil {
			t.Fatal("broker start")
		}
		fmt.Fprintln(in, child.Process.Pid, os.Getpid(), name)
		in.Close()
		if _, err = fmt.Fscan(out, &endpoint); err != nil || endpoint == name {
			t.Fatal("broker endpoint")
		}
		publisher = cmd.Process.Pid
		go func() { _ = cmd.Wait() }()
	}
	pid := uint32(child.Process.Pid)
	created, _ := processCreated(pid)
	if err = bridge.bind(gameIdentity{PID: pid, Created: created}); err != nil {
		t.Fatal(err)
	}
	e, edgeCtx, fail := nativeEdgeFixture(t)
	e.cfg.ParentIPC, e.cfg.peerOnly, e.roomV2, e.roomPack, e.peerMedia, e.peerCompact, e.combatPack = true, true, true, true, true, true, true
	e.native.Port, e.native.Socket = port, socket
	if err = e.installRemote(edgeCtx, peerView(1), fail); err != nil {
		t.Fatal(err)
	}
	native := e.native
	native.Installed = 1
	e.nativeExchange(native)
	n := e.nodes[2]
	out := make(chan Packet, 8)
	r := partyWireRoute{node: n, revision: 1, mode: partyWireDirectUDP, until: time.Now().Add(5 * time.Second), out: out, peerMedia: true, peerCompact: true}
	if !e.installPartyWire(r) {
		t.Fatal("carrier")
	}
	peer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	wire, err := net.DialUDP("udp4", nil, peer.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer wire.Close()
	var key [32]byte
	if _, err = rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	makeCodec := func(me, other uint32) *partypayload.Pair {
		c, err := partypayload.New(key, partypayload.Route{Local: me, Peer: other, Scope: 9, Epoch: 1, Revision: 1}, 1200)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a, b := makeCodec(1, 2), makeCodec(2, 1)
	defer b.Close()
	time.Sleep(1050 * time.Millisecond)
	e.mu.Lock()
	e.nativeAt = time.Now()
	e.deadline = e.nativeAt.Add(750 * time.Millisecond)
	e.mu.Unlock()
	finishAudit := armQProcessDiagnostic(t, e, n)
	grant := func(v uint64) {
		e.refreshPeerBatch(r, pilotReply{Revision: 1, Mode: "direct", RoomSource: true, RoomPack: v, PeerMedia: peerMediaProfile, PeerCompact: true, batchUntil: time.Now().Add(500 * time.Millisecond), until: r.until})
	}
	grant(70)
	done := make(chan error, 1)
	go func() { done <- e.serveNativeEvents(ctx, bridge) }()
	defer func() { cancel(); <-done }()
	parentCreated, _ := processCreated(uint32(publisher))
	fmt.Fprintln(input, endpoint, publisher, parentCreated, n.Conn.LocalAddr().(*net.UDPAddr).Port)
	var msg string
	if _, err = fmt.Fscan(reader, &msg); err != nil || msg != "ENTERED" {
		t.Fatal("native visit", err)
	}
	grant(71)
	fmt.Fprintln(input, 1)
	if _, err = fmt.Fscan(reader, &msg); err != nil || msg != "PAIR" {
		t.Fatal("pair handshake", err)
	}
	if len(out) != 2 {
		t.Fatal("pending producer pair")
	}
	finished := make(chan error, 1)
	go func() { finished <- e.runPartyUDP(ctx, wire, r, out, a, 1200) }()
	defer func() { cancel(); <-finished }()
	read := func() ([]byte, bool, int) {
		buf := make([]byte, 1200)
		peer.SetReadDeadline(time.Now().Add(time.Second))
		n, _, err := peer.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		raw, media, err := b.DecodeCompact(buf[:n], time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return raw, media, n
	}
	data, media, size := read()
	if !media || size != 89 || len(data) != 25 || data[0] != 9 || data[8] != 71 || !bytes.Equal(data[9:], []byte{1, 2, 3, 4, 5, 6, 7, 8, 8, 7, 6, 5, 4, 3, 2, 1}) {
		t.Fatalf("authenticated twin, size=%d", size)
	}
	grant(72)
	fmt.Fprintln(input, 72)
	raw, media, _ := read()
	if media || !bytes.Equal(raw, diagReliable(2, 100)) {
		t.Fatal("reliable queue write")
	}
	replies, err := b.EncodeCompact(diagACK(5, 101, 0, nil), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = peer.WriteToUDP(replies[0], wire.LocalAddr().(*net.UDPAddr)); err != nil {
		t.Fatal(err)
	}
	retried, media, _ := read()
	if media || !bytes.Equal(raw, retried) {
		t.Fatal("retry changed")
	}
	sendACK := func(data []byte) {
		frames, err := b.EncodeCompact(data, false)
		if err != nil || len(frames) != 1 {
			t.Fatal("ACK framing")
		}
		if _, err = peer.WriteToUDP(frames[0], wire.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatal(err)
		}
	}
	for i := uint32(110); i <= 114; i++ {
		got, media, _ := read()
		if media || !bytes.Equal(got, diagReliable(2, i)) {
			t.Fatalf("application queue data %d", i)
		}
	}
	sendACK(diagACK(5, 112, 3, []byte{0xa0}))
	for _, seq := range []uint32{110, 111} {
		got, media, _ := read()
		if media || !bytes.Equal(got, diagReliable(2, seq)) {
			t.Fatal("application retry")
		}
	}
	if _, err = fmt.Fscan(reader, &msg); err != nil || msg != "FOUR" {
		t.Fatal("multi-ACK report", err)
	}
	sendACK(diagACK(5, 105, 0, nil))
	if _, err = fmt.Fscan(reader, &msg); err != nil || msg != "EMPTY" {
		t.Fatal("zero deletion report", err)
	}
	sendACK(diagACK(5, 115, 0, nil))
	sendACK(diagACK(5, 115, 0, nil))
	if _, err = fmt.Fscan(reader, &msg); err != nil || msg != "RETIRED" {
		t.Fatal("native queue confirmation", err)
	}
	summary := finishAudit()
	got := summary.DFOToEdge
	if got.RetryBeforeDequeue != 2 || got.RetryBeforeConsumption != 1 || got.RetryNoConsumerEvidence != 0 || got.RetryAfterObservedACK != 3 {
		t.Fatalf("missing retirement: %+v", got)
	}
	c := summary.Consumer
	if c.Standalone != 5 || c.Dequeued != 3 || c.Removed != 5 || c.NoRemoval != 1 || c.Multiple != 1 || c.AmbiguousACK != 1 {
		t.Fatalf("unexpected consumer counts %+v", c)
	}
	t.Log("PID-bound x86; old queue removed 1, independent caller queue 4 (cumulative + selective); 1 empty dequeue, 1 duplicate rejected; 2 retries before dequeue, 1 before deletion")
}
