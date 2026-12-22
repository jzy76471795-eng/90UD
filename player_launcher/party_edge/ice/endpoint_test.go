package partyice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func cfg() Config {
	return Config{Mode: Loopback, Role: Controlling, Attempt: [16]byte{7}, LocalMember: 1, RemoteMember: 2}
}

func newTestEndpoint(t *testing.T, c Config) *Endpoint {
	t.Helper()
	endpoint, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { endpoint.Close() })
	return endpoint
}

func localSignal(t *testing.T, e *Endpoint) Signal {
	t.Helper()
	signal, err := e.Gather(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return signal
}

func TestClosedDefaultsAndBoundedCandidatePolicies(t *testing.T) {
	if endpoint, err := New(Config{}); endpoint != nil || !errors.Is(err, ErrDisabled) {
		t.Fatal("default mode created or exposed a network endpoint")
	}
	for _, mode := range []Mode{LAN, Public} {
		config := cfg()
		config.Mode = mode
		if endpoint, err := New(config); endpoint != nil || !errors.Is(err, ErrInvalidConfig) {
			t.Fatal("missing explicit authority allowlist reached the network")
		}
	}
	left := newTestEndpoint(t, cfg())
	one := localSignal(t, left)
	rightConfig := cfg()
	rightConfig.Role = Controlled
	rightConfig.LocalMember, rightConfig.RemoteMember = 2, 1
	right := newTestEndpoint(t, rightConfig)
	remote := localSignal(t, right)
	for _, mutate := range []func(*Signal){
		func(s *Signal) { s.From = 3 },
		func(s *Signal) { s.Attempt = one.Attempt[:31] + "1" },
		func(s *Signal) { s.Candidates[0].Endpoint = netip.MustParseAddrPort("192.168.1.1:4000") },
		func(s *Signal) { s.Candidates[0].Reflexive = true },
	} {
		hostile := remote
		hostile.Candidates = append([]Candidate(nil), remote.Candidates...)
		mutate(&hostile)
		if connection, err := left.Connect(context.Background(), hostile); connection != nil || !errors.Is(err, ErrUnexpectedPeer) {
			t.Fatal("unexpected peer/candidate passed validation")
		}
	}
	duplicate := remote
	duplicate.Candidates = append(append([]Candidate(nil), remote.Candidates...), remote.Candidates[0])
	if duplicate.Validate() == nil {
		t.Fatal("duplicate transport address accepted")
	}
	over := remote
	over.Candidates = make([]Candidate, MaxCandidates+1)
	if over.Validate() == nil {
		t.Fatal("oversized candidate count accepted")
	}
	if _, err := DecodeSignal(bytes.NewReader(make([]byte, MaxSignalBytes+1))); !errors.Is(err, ErrInvalidSignal) {
		t.Fatal("oversized serialized batch accepted")
	}
	if _, err := DecodeSignal(bytes.NewBufferString("{\"foreign\":true}")); !errors.Is(err, ErrInvalidSignal) {
		t.Fatal("foreign signaling field accepted")
	}
	if data, err := json.Marshal(remote); err != nil {
		t.Fatal(err)
	} else if parsed, err := DecodeSignal(bytes.NewReader(data)); err != nil || parsed.Attempt != remote.Attempt {
		t.Fatal("authentic candidate batch did not round trip")
	}
}

func TestCanceledAndClosedAttemptCannotBeReused(t *testing.T) {
	one := newTestEndpoint(t, cfg())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := one.Gather(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled gather was not stopped")
	}
	if _, err := one.Gather(context.Background()); !errors.Is(err, ErrAttemptUsed) {
		t.Fatal("closed gather was reused")
	}
	two := newTestEndpoint(t, cfg())
	localSignal(t, two)
	peerConfig := cfg()
	peerConfig.Role = Controlled
	peerConfig.LocalMember, peerConfig.RemoteMember = 2, 1
	peer := localSignal(t, newTestEndpoint(t, peerConfig))
	if conn, err := two.Connect(ctx, peer); conn != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("canceled connect did not stop")
	}
	if two.State() != Closed {
		t.Fatal("canceled connect did not close the attempt")
	}
}

type fixtureEvent struct {
	Kind   string  `json:"kind"`
	Signal *Signal `json:"signal,omitempty"`
	Data   string  `json:"data,omitempty"`
}
type fixtureProcess struct {
	command *exec.Cmd
	input   *json.Encoder
	events  chan fixtureEvent
}

func startFixtureProcess(t *testing.T, path, side string) fixtureProcess {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	command := exec.CommandContext(ctx, path, "-side", side)
	input, err := command.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil || command.Start() != nil {
		cancel()
		t.Fatal("cannot start the independent fixture process")
	}
	p := fixtureProcess{command: command, input: json.NewEncoder(input), events: make(chan fixtureEvent, 12)}
	t.Cleanup(func() { input.Close(); cancel(); _ = command.Wait() })
	go func() {
		defer close(p.events)
		decoder := json.NewDecoder(output)
		for {
			var event fixtureEvent
			if decoder.Decode(&event) != nil {
				return
			}
			select {
			case p.events <- event:
			case <-ctx.Done():
				return
			}
		}
	}()
	return p
}
func expectEvent(t *testing.T, p fixtureProcess, kind string) fixtureEvent {
	t.Helper()
	select {
	case event, ok := <-p.events:
		if !ok || event.Kind != kind {
			t.Fatalf("expected fixture %q event, got %q", kind, event.Kind)
		}
		return event
	case <-time.After(4 * time.Second):
		t.Fatalf("could not observe fixture %q event", kind)
	}
	return fixtureEvent{}
}

func TestIndependentPeerBinariesExchangeAndReportLostLink(t *testing.T) {
	pathA, pathB := os.Getenv("PARTYICE_FIXTURE_A"), os.Getenv("PARTYICE_FIXTURE_B")
	if pathA == "" || pathB == "" {
		t.Skip("requires explicit independent fixture binaries")
	}
	pathA, errA := filepath.Abs(pathA)
	pathB, errB := filepath.Abs(pathB)
	if errA != nil || errB != nil || pathA == pathB {
		t.Fatal("expected two different binaries")
	}
	a, b := startFixtureProcess(t, pathA, "0"), startFixtureProcess(t, pathB, "1")
	infoA, infoB := expectEvent(t, a, "signal"), expectEvent(t, b, "signal")
	if a.input.Encode(infoB) != nil || b.input.Encode(infoA) != nil {
		t.Fatal("fixture signal exchange failed")
	}
	expectEvent(t, a, "connected")
	expectEvent(t, b, "connected")
	if a.input.Encode(fixtureEvent{Kind: "send", Data: "fixture-a"}) != nil ||
		expectEvent(t, b, "received").Data != "fixture-a" {
		t.Fatal("fixture A to B UDP delivery failed")
	}
	if b.input.Encode(fixtureEvent{Kind: "send", Data: "fixture-b"}) != nil ||
		expectEvent(t, a, "received").Data != "fixture-b" {
		t.Fatal("fixture B to A UDP delivery failed")
	}
	// No application traffic for longer than the disconnect timeout. ICE
	// connectivity traffic alone should keep both processes consent-live.
	select {
	case event := <-a.events:
		t.Fatalf("unexpected fixture event during healthy idle: %q", event.Kind)
	case <-time.After(1100 * time.Millisecond):
	}
	if err := b.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	expectEvent(t, a, "lost")
	_ = a.input.Encode(fixtureEvent{Kind: "stop"})
	t.Log("two independent binaries exchanged UDP, stayed live through idle, then reported and gated loss")
}
