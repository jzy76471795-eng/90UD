package main

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"
	"time"
)

func progressGame(opcode uint16, reliable bool) []byte {
	child := []byte{2, 0, 0, 0, 0, 0, 0, 1}
	binary.LittleEndian.PutUint16(child[1:], opcode)
	kind, body := byte(2), child
	if reliable {
		kind, body = 1, append([]byte{byte(len(child)), 0}, child...)
	}
	packet := make([]byte, 9+len(body))
	packet[0] = kind
	binary.LittleEndian.PutUint16(packet[5:], uint16(len(body)))
	copy(packet[9:], body)
	return packet
}

func TestNativeProgressRequiresFreshBilateralApplicationTraffic(t *testing.T) {
	start := time.Now()
	var evidence nativeProgress
	ack := make([]byte, 8)
	evidence.observe(ack, false, start)
	evidence.observe(progressGame(0x27, true), false, start)
	evidence.observe(progressGame(4, true), true, start)
	if _, ok := evidence.age(start); ok {
		t.Fatal("outbound gameplay plus inbound control is one way")
	}
	evidence.observe(append(ack, progressGame(4, false)...), false, start.Add(time.Second))
	if age, ok := evidence.age(start.Add(1500 * time.Millisecond)); !ok || age != 1500 {
		t.Fatalf("bilateral age = %d, %t", age, ok)
	}
	if _, ok := evidence.age(start.Add(2 * time.Second)); ok {
		t.Fatal("stale outgoing traffic cannot keep current native path alive")
	}
	evidence.observe(progressGame(4, true), true, start.Add(1500*time.Millisecond))
	if _, ok := evidence.age(start.Add(1600 * time.Millisecond)); !ok {
		t.Fatal("both directions are fresh again")
	}
	evidence.reset()
	if _, ok := evidence.age(start.Add(1600 * time.Millisecond)); ok {
		t.Fatal("reset route inherited traffic")
	}
}

func TestNativeProgressRejectsMalformedFraming(t *testing.T) {
	direct := progressGame(4, false)
	reliable := progressGame(4, true)
	reliable[9]++
	for _, raw := range [][]byte{direct[:len(direct)-1], append(direct, 3), reliable, progressGame(0, true)} {
		if nativeGameDatagram(raw) {
			t.Fatalf("unexpected qualifying payload of %d bytes", len(raw))
		}
	}
}

func TestNativeProgressReportUsesExactCurrentRouteAndInstalledVersion(t *testing.T) {
	e, ctx, failures := nativeEdgeFixture(t)
	e.cfg.ParentIPC = true
	if err := e.installRemote(ctx, peerView(3), failures); err != nil {
		t.Fatal(err)
	}
	native := e.native
	native.Installed = 3
	node := e.nodes[2]
	route := node.Route
	node.Progress.observe(progressGame(4, false), false, time.Now())
	node.Progress.observe(progressGame(4, true), true, time.Now())
	view := e.nativeExchange(native)
	if view.Progress == nil || view.Progress.Routes != 1 || len(view.Routes) != 1 || view.Routes[0] != route {
		t.Fatalf("unexpected authenticated progress route: %+v", view)
	}
	native.Installed = 2
	if view = e.nativeExchange(native); view.Progress != nil {
		t.Fatal("old installed route version inherited liveness")
	}
	native.Installed = 3
	e.mu.Lock()
	e.deadline = time.Now().Add(-time.Second)
	e.mu.Unlock()
	if view = e.nativeExchange(native); view.Progress != nil || len(view.Routes) != 0 {
		t.Fatal("expired route reported progress")
	}
	e.mu.Lock()
	e.deadline = time.Now().Add(time.Second)
	e.mu.Unlock()
	if view = e.nativeExchange(native); view.Progress != nil {
		t.Fatal("restored route reused pre-expiry traffic")
	}
	native.Context++
	if view = e.nativeExchange(native); view.Progress != nil || len(view.Routes) != 0 {
		t.Fatal("new context inherited old route observations")
	}
}

func TestNativeProgressParentExchangeKeepsNativeFrameAndOldJSONCompatible(t *testing.T) {
	game := gameIdentity{PID: 123, Created: 456}
	frame, err := ipcFrame(1, 2, snapshotBytes(game))
	if err != nil {
		t.Fatal(err)
	}
	route := peerView(7).Peers[0]
	route.Local = 30001
	exchange := parentExchange{Sequence: 9, Frame: base64.StdEncoding.EncodeToString(frame)}
	progress := &nativeProgressReport{Routes: 1, AgeMS: 125}
	with, err := parentReply(exchange, game, func(n nativeReport) localView {
		return localView{Context: n.Context, Version: 7, Until: 100, Required: true, Routes: []localRoute{route}, Progress: progress}
	})
	if err != nil || with.Progress != progress || with.Sequence != exchange.Sequence {
		t.Fatalf("new edge parent reply %+v, error %v", with, err)
	}
	without, err := parentReply(exchange, game, func(n nativeReport) localView {
		return localView{Context: n.Context, Version: 7, Until: 100, Required: true, Routes: []localRoute{route}}
	})
	if err != nil || without.Progress != nil || without.Frame != with.Frame {
		t.Fatalf("native frame changed %+v, error %v", without, err)
	}
	wire, err := json.Marshal(with)
	var oldReply struct {
		Sequence uint64 `json:"sequence"`
		Frame    string `json:"native_frame"`
	}
	if err != nil || json.Unmarshal(wire, &oldReply) != nil ||
		oldReply.Sequence != without.Sequence || oldReply.Frame != without.Frame {
		t.Fatal("previous launcher cannot read the newly extended response")
	}
}
