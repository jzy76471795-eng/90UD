package main

import (
	"bytes"
	"crypto/sha256"
	"net"
	"testing"
	"time"
)

func TestStandbyLargeProbeUsesSkippedTickToRetry(t *testing.T) {
	start := time.Now()
	var proof standbyLargeProof
	if !proof.due(start, time.Time{}, true, true) {
		t.Fatal("the first full-size proof was suppressed")
	}
	proof.observe(start, start.Add(40*time.Millisecond))
	if proof.due(start.Add(500*time.Millisecond), start, true, true) {
		t.Fatal("the redundant probe was not deferred")
	}
	delayed := start.Add(750 * time.Millisecond)
	if !proof.due(delayed, start, false, true) {
		t.Fatal("the delayed original-size probe was not scheduled")
	}
	if proof.due(delayed.Add(100*time.Millisecond), delayed, false, false) {
		t.Fatal("retry fired before the protected probe grace")
	}
	retry := delayed.Add(250 * time.Millisecond)
	if !proof.due(retry, delayed, false, false) {
		t.Fatal("failed to retry the lost proof as standby ended")
	}
	if proof.due(retry.Add(250*time.Millisecond), retry, false, false) ||
		!proof.due(retry.Add(500*time.Millisecond), retry, true, false) {
		t.Fatal("retry should leave the normal probe rate intact")
	}
}

func TestStandbyLargeProbeRestoresBaselineWhenEligibilityChanges(t *testing.T) {
	start := time.Now()
	var proof standbyLargeProof
	proof.observe(start, start.Add(40*time.Millisecond))
	if proof.due(start.Add(500*time.Millisecond), start, true, true) {
		t.Fatal("steady standby started with a redundant probe")
	}
	if !proof.due(start.Add(560*time.Millisecond), start, false, false) {
		t.Fatal("ending standby failed to restore the deferred probe")
	}
	proof.observe(start.Add(time.Second), start.Add(time.Second+140*time.Millisecond))
	if !proof.due(start.Add(1500*time.Millisecond), start.Add(time.Second), true, true) {
		t.Fatal("slow echo altered the normal cadence")
	}
}

func TestStandbyLargeProbeEchoMustMatchEndpointGeneration(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	retired := &net.UDPConn{}
	e := edgeClient{
		cfg: edgeStartup{Grant: sessionGrant{Member: 1}}, managedStandbyLarge: true,
		udp:      &edgeUDP{conn: conn, generation: "fresh", verified: map[int]time.Time{}},
		down:     newCodec(make([]byte, 32), "standby-proof", 7, 1, 1200, &Budget{limit: 512 * 1024}),
		verified: map[int]time.Time{}, pending: map[[32]byte]probeSent{},
	}
	server := newCodec(make([]byte, 32), "standby-proof", 7, 1, 1200, &Budget{limit: 512 * 1024})
	echo := func(marker byte, generation string, sentConn, inputConn *net.UDPConn) {
		body := bytes.Repeat([]byte{marker}, udpLargeProbeSize)
		e.pending[sha256.Sum256(body)] = probeSent{Size: len(body), UDP: true, At: time.Now(),
			standbyGeneration: generation, standbyConn: sentConn}
		frames, err := server.encodeTransport(1, 1, ^uint64(0), 1, body, 2, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range frames {
			if err := e.acceptFrameFrom(frame, true, inputConn); err != nil {
				t.Fatal(err)
			}
		}
	}
	echo(1, "retired", conn, conn)
	echo(2, "fresh", retired, conn)
	echo(3, "fresh", conn, retired)
	if !e.udp.standbyLarge.acknowledgedAt.IsZero() {
		t.Fatal("a retired generation or socket enabled adaptive pacing")
	}
	echo(4, "fresh", conn, conn)
	if e.udp.standbyLarge.acknowledgedAt.IsZero() {
		t.Fatal("the authenticated echo for the current endpoint was ignored")
	}
}
