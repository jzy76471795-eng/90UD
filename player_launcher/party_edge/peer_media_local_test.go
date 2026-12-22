package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"hash/maphash"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func localPeerFixture(t *testing.T) *peerMediaAudit {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"TMP", "TEMP", "TMPDIR"} {
		t.Setenv(name, dir)
	}
	ready := filepath.Join(dir, "party-relay-ready.json")
	t.Setenv("NINETYUS_PEER_DIAGNOSTIC", "")
	if openPeerMedia(ready) != nil {
		t.Fatal("enabled by default")
	}
	t.Setenv("NINETYUS_PEER_DIAGNOSTIC", "1")
	if openPeerMedia(filepath.Join(dir, "wrong.json")) != nil {
		t.Fatal("invalid destination")
	}
	a := openPeerMedia(ready)
	if a == nil {
		t.Fatal("cannot arm local summary")
	}
	t.Cleanup(a.close)
	return a
}

func TestPeerMediaCounters(t *testing.T) {
	var d mediaDirection
	seed := maphash.MakeSeed()
	data := make([]byte, 8192)
	d.add(0, data, seed)
	d.add(500, data, seed)
	d.add(600, data[:8], seed)
	d.add(2600, data, seed)
	d.add(2800, data[:511], seed)
	data[5] = 3
	d.add(2900, data, seed)
	if d.counts.Exact8 != 1 || d.counts.Exact8192 != 4 || d.counts.Large != 4 || d.counts.Repeated != 1 || d.counts.RepeatBytes != 8192 || d.counts.Peak != 16895 || d.counts.Bytes != 33287 {
		t.Fatal(d.counts)
	}
	d = mediaDirection{}
	for i := 0; i < 33; i++ {
		data[0] = byte(i)
		d.add(0, data, seed)
	}
	data[0] = 0
	d.add(1, data, seed)
	if d.counts.Repeated != 0 {
		t.Fatal("exceeded duplicate lookback")
	}
}
func TestPeerMediaOnlySuccessfulDirectGame(t *testing.T) {
	edge, ctx, failures := nativeEdgeFixture(t)
	a := localPeerFixture(t)
	edge.localMedia = a
	game, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	edge.native.Port = uint16(game.LocalAddr().(*net.UDPAddr).Port)
	if err = edge.installRemote(ctx, peerView(1), failures); err != nil {
		t.Fatal(err)
	}
	native := edge.native
	native.Installed = 1
	edge.nativeExchange(native)
	route := partyWireRoute{node: edge.nodes[2], revision: 1, mode: partyWireDirectUDP, until: time.Now().Add(time.Second), out: make(chan Packet, 1)}
	if !edge.installPartyWire(route) {
		t.Fatal("direct route")
	}
	body := bytes.Repeat([]byte("noexport"), 1024)
	packet := Packet{H: Header{Kind: 1, Source: 1, Target: 2, Scope: 9, Epoch: 1}, Data: body, At: time.Now()}
	if err = edge.sendPartyWire(route, packet, func([]byte) error { return errors.New("test") }); err == nil {
		t.Fatal("expected failure")
	}
	ok := func([]byte) error { return nil }
	if err = edge.sendPartyWire(route, packet, ok); err != nil {
		t.Fatal(err)
	}
	h := Header{Kind: 1, Source: 2, Target: 1, Scope: 9, Epoch: 1}
	if err = edge.receivePartyWire(route, h, body); err != nil {
		t.Fatal(err)
	}
	next := route
	next.mode = partyWireDirectWSS
	next.revision++
	if !edge.installPartyWire(next) {
		t.Fatal("new route")
	}
	if err = edge.sendPartyWire(route, packet, ok); err != nil {
		t.Fatal(err)
	}
	if err = edge.receivePartyWire(route, h, body); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = edge.sendPartyWire(next, packet, ok); err != nil {
			t.Fatal(err)
		}
	}
	a.observe(&peerMediaLink{}, partyWireRelayWSS, true, body)
	k := &peerMediaLink{}
	a.observe(k, partyWireDirectWSS, false, body[:8])
	a.close()
	files, err := filepath.Glob(filepath.Join(a.dir, "peer-media-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatal("missing local report")
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"noexport", "key", "digest", "hash", "account", "pid", "member_id", "endpoint", "session", "actor", "secret", "Scope", "attempt", "generation"} {
		if bytes.Contains(raw, []byte(token)) {
			t.Fatal("unexpected report material")
		}
	}
	var r peerMediaReport
	if json.Unmarshal(raw, &r) != nil || len(r.Pairs) != 2 || r.Complete {
		t.Fatal("report format")
	}
	p := r.Pairs[0]
	if p.UDPOut.Datagrams != 1 || p.UDPIn.Datagrams != 1 || p.WSSOut.Datagrams != 2 || p.WSSOut.Repeated != 1 || p.WSSIn.Datagrams != 0 || r.Pairs[1].WSSIn.Exact8 != 1 {
		t.Fatal("counts or pair isolation", p)
	}
}
func TestPeerMediaBounded(t *testing.T) {
	a := localPeerFixture(t)
	for round := 0; round < 6; round++ {
		for i := 0; i < peerMediaMaxLinks+3; i++ {
			a.observe(&peerMediaLink{}, partyWireDirectUDP, true, make([]byte, 8))
		}
		a.mu.Lock()
		a.finishLocked(a.start.Add(peerMediaDuration))
		a.mu.Unlock()
	}
	a.close()
	files, _ := filepath.Glob(filepath.Join(a.dir, "peer-media-*.json"))
	if len(files) != 4 {
		t.Fatal("report cap")
	}
	for _, p := range files {
		raw, _ := os.ReadFile(p)
		var r peerMediaReport
		if json.Unmarshal(raw, &r) != nil || !r.Complete || r.WindowMS != 30000 || len(r.Pairs) != 12 || r.Overflow != 3 {
			t.Fatal("window bounds")
		}
	}
}
func BenchmarkPeerMedia(b *testing.B) {
	for _, n := range []int{8, 512, 8192} {
		b.Run(map[int]string{8: "tiny", 512: "large", 8192: "full"}[n], func(b *testing.B) {
			a := &peerMediaAudit{lanes: make([]mediaLane, 0, peerMediaMaxLinks)}
			data := make([]byte, n)
			k := &peerMediaLink{}
			a.observe(k, partyWireDirectUDP, true, data)
			defer a.timer.Stop()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				data[0] = byte(i)
				a.observe(k, partyWireDirectUDP, true, data)
			}
		})
	}
}
