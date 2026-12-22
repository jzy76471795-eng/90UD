package main

import (
	"bytes"
	"encoding/json"
	"github.com/gorilla/websocket"
	"testing"
)

func TestMediaTrafficSignedPage(t *testing.T) {
	h := harness(t)
	one, two := h.grant(1), h.grant(2)
	h.bind(one, 1, 101, 11, 1)
	h.bind(two, 2, 102, 12, 1)
	a, b := h.edge(one), h.edge(two)
	roster := []Member{{ID: one.Member, Scope: 81, Epoch: 7, Active: true}, {ID: two.Member, Scope: 81, Epoch: 7, Active: true}}
	if code, _ := h.routes(roster, nil); code != 200 {
		t.Fatal(code)
	}
	payload := bytes.Repeat([]byte{99}, 8192)
	frames := a.send(t, two.Member, 81, 7, payload)
	if !bytes.Equal(b.receive(t), payload) {
		t.Fatal("game changed")
	}
	probes, err := a.up.encodeKind(one.Member, one.Member, ^uint64(0), 1, payload, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range probes {
		if err = a.c.WriteMessage(websocket.BinaryMessage, f); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(a.receive(t), payload) {
		t.Fatal("probe changed")
	}
	size := func(fs [][]byte) byteSnapshot {
		var n uint64
		for _, f := range fs {
			n += uint64(len(f))
		}
		return byteSnapshot{n, n}
	}
	await(t, func() bool { return h.s.registry.authority.traffic.total.wssProbe.snapshot() == size(probes) })
	if code, _ := h.routes(roster, nil); code != 200 {
		t.Fatal(code)
	}
	path := "/v1/control/status"
	code, raw := h.control("POST", path, map[string]any{"member_ids": []uint32{}, "traffic_v1": 0})
	var got struct {
		Teams   []teamSample
		Media   map[string]byteSnapshot
		Version int
	}
	if code != 200 || len(raw) > 65536 || json.Unmarshal(raw, &got) != nil || len(got.Teams) != 1 || got.Version != 1 {
		t.Fatal("invalid response")
	}
	for _, field := range []string{"member_id", "account", "binding", "address", "scope", "epoch", "secret", "token", "sessions"} {
		if bytes.Contains(raw, []byte(field)) {
			t.Fatal("unexpected field", field)
		}
	}
	for _, m := range []map[string]byteSnapshot{got.Teams[0].Media, got.Media} {
		if m["wss_game"] != size(frames) || m["wss_probe"] != size(probes) || m["wss_probe_8192_subset"] != size(probes) || m["udp_game"] != (byteSnapshot{}) {
			t.Fatal(m)
		}
	}
	if got.Teams[0].Pairs["legacy_relay"] != 1 {
		t.Fatal("pair")
	}
	if code, _ = h.control("POST", path, map[string]any{"member_ids": []uint32{one.Member}, "traffic_v1": 0}); code != 400 {
		t.Fatal("mixed request")
	}
	if code, raw = h.control("POST", path, map[string]any{"member_ids": []uint32{}}); code != 200 || bytes.Contains(raw, []byte("traffic_v1")) {
		t.Fatal("legacy page changed")
	}
	if code, raw = h.control("GET", path, nil); code != 200 || !bytes.Contains(raw, []byte("party_media_traffic_v1")) {
		t.Fatal("missing capability")
	}
}

func TestMediaTrafficRosterAndCursor(t *testing.T) {
	h := harness(t)
	m := &h.s.registry.authority.traffic
	members := map[uint32]Member{}
	for id := uint32(1); id <= 38; id++ {
		members[id] = Member{ID: id, Scope: uint64((id + 1) / 2), Epoch: 1, Active: true}
	}
	m.install(members)
	first := h.s.trafficPage(0)
	after := first["after"].(uint64)
	last := h.s.trafficPage(after)
	raw, _ := json.Marshal(first)
	if len(first["teams"].([]teamSample)) != 16 || len(last["teams"].([]teamSample)) != 3 || last["after"].(uint64) != 0 || len(raw) >= 65536 {
		t.Fatal("cursor")
	}
	old := m.active.Load().byMember[1]
	frame := Header{Kind: 1, Source: 1, Target: 2, Scope: 1, Epoch: 1}
	m.frame(frame, true, false, 120, false)
	m.frame(frame, false, true, 87, true)
	frame.Target = 3
	m.frame(frame, true, false, 777, false)
	if old.media.udpGame.snapshot().In != 120 || old.media.referencedWSS.snapshot().Out != 87 || m.total.udpGame.snapshot().In != 897 {
		t.Fatal("attribution")
	}
	delete(members, 3)
	m.install(members)
	if m.active.Load().byMember[1] != old {
		t.Fatal("unrelated change")
	}
	delete(members, 2)
	m.install(members)
	if m.active.Load().byMember[1].number == old.number || m.active.Load().byMember[1].media.udpGame.snapshot().In != 0 {
		t.Fatal("stale party counters")
	}
}
