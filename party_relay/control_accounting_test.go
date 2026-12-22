package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type controlTotals struct {
	Calls, Request, Reply, Same int
}

type replyCounter struct {
	http.ResponseWriter
	body bytes.Buffer
}

func TestLegacyEdgeStateDecodesCompressedResponse(t *testing.T) {
	svc := newService(bytes.Repeat([]byte{0x31}, 32), 16)
	state, err := json.Marshal(map[string]any{
		"boot": "sample-test-boot", "route_view": uint64(31), "active": true,
		"lease_ms": 750, "udp_endpoint": "127.0.0.1:14444",
		"peers": []map[string]any{
			{"member_id": 2, "character_id": 11, "native_key": 21, "virtual_ip": "198.18.1.2", "virtual_port": 31000, "scope": 41, "epoch": 51},
			{"member_id": 3, "character_id": 12, "native_key": 22, "virtual_ip": "198.18.1.3", "virtual_port": 31000, "scope": 41, "epoch": 51},
		},
		"transport": map[string]any{"scope": 41, "epoch": 51, "revision": 61, "mode": "udp", "failed": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		svc.writeEdgeState(w, r, state)
	}))
	defer host.Close()
	res, err := host.Client().Get(host.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil || !res.Uncompressed || !bytes.Equal(raw, state) {
		t.Fatalf("existing Go client did not get the original state: %v", err)
	}
	plain, wire := svc.edgeStateBytes.Load(), svc.edgeStateWire.Load()
	if plain != uint64(len(raw)) || wire >= plain {
		t.Fatalf("unexpected compressed body size: %d -> %d", plain, wire)
	}
	t.Logf("legacy_state_body_bytes %d -> %d", plain, wire)
}

func (w *replyCounter) Write(p []byte) (int, error) {
	w.body.Write(p)
	return w.ResponseWriter.Write(p)
}

func TestPartyControlAccounting(t *testing.T) {
	key := bytes.Repeat([]byte{0x31}, 32)
	svc := newService(key, 16)
	var mu sync.Mutex
	totals := map[string]controlTotals{}
	last := map[string][]byte{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if !strings.HasPrefix(path, "/v1/edge/") {
			svc.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("request body: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		counter := &replyCounter{ResponseWriter: w}
		svc.ServeHTTP(counter, r)
		var deltas []byte
		switch path {
		case "/v1/edge/state":
			deltas = counter.body.Bytes()
		case "/v1/edge/report":
			var report nativeReport
			if err := json.Unmarshal(body, &report); err != nil {
				t.Errorf("report: %v", err)
			}
			report.Verified = nil
			deltas, _ = json.Marshal(report)
		}
		mu.Lock()
		defer mu.Unlock()
		row := totals[path]
		row.Calls++
		row.Request += len(body)
		row.Reply += counter.body.Len()
		id := path + "/" + r.Header.Get("X-Relay-Member")
		if len(deltas) != 0 {
			if bytes.Equal(last[id], deltas) {
				row.Same++
			}
			last[id] = bytes.Clone(deltas)
		}
		totals[path] = row
	}))
	h := &serviceHarness{t: t, s: svc, http: server, key: key, client: server.Client()}
	t.Cleanup(func() { svc.close(); server.Close() })
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.attachUDP(conn, conn.LocalAddr().String()); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	a, b := h.grant(1), h.grant(2)
	h.bind(a, 1, 101, 71, 10)
	h.bind(b, 2, 102, 72, 10)
	publishIdleProbeFixture(t, h, []uint32{}, []Member{})
	ea, _ := productTestEdge(t, h, a, 101)
	eb, _ := productTestEdge(t, h, b, 102)
	waitUDP(t, 3, func() bool {
		ea.mu.RLock()
		defer ea.mu.RUnlock()
		eb.mu.RLock()
		defer eb.mu.RUnlock()
		return ea.remote.idleProbe && eb.remote.idleProbe
	})
	reset := func() {
		mu.Lock()
		defer mu.Unlock()
		totals = map[string]controlTotals{}
	}
	show := func(label string) {
		mu.Lock()
		defer mu.Unlock()
		result, _ := json.Marshal(totals)
		t.Logf("%s %s", label, result)
	}
	reset()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(time.Second) {
		publishIdleProbeFixture(t, h, []uint32{}, []Member{})
	}
	show("idle_8s")
	reset()
	publishIdleProbeFixture(t, h, []uint32{a.Member, b.Member}, []Member{})
	waitUDP(t, 4, func() bool { return ea.udpDestination(false) != nil && eb.udpDestination(false) != nil })
	routes := []Member{{ID: a.Member, Scope: 101, Epoch: 1, Active: true}, {ID: b.Member, Scope: 101, Epoch: 1, Active: true}}
	keep := func() {
		if code, _ := h.routesWithBudget(routes, nil, true); code != 200 {
			t.Fatal("party route publication failed")
		}
	}
	keep()
	confirm := func(edge *edgeClient, key uint32) {
		edge.mu.Lock()
		edge.native.Peers = []nativePeer{{Key: key, Confirmed: true}}
		edge.mu.Unlock()
	}
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		confirm(ea, 72)
		confirm(eb, 71)
		keep()
	}
	show("establishment")
	reset()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		keep()
	}
	show("stable_10s_no_game_datagrams")
	lastProbe := map[uint32]time.Time{}
	observed := map[uint32][]int64{}
	for end := time.Now().Add(22 * time.Second); time.Now().Before(end); {
		keep()
		for ticks := 0; ticks < 5; ticks++ {
			for _, member := range []uint32{a.Member, b.Member} {
				u := svc.registry.lookup(member).udp
				u.mu.Lock()
				at := u.probes[udpLargeProbeSize]
				u.mu.Unlock()
				if at.After(lastProbe[member]) {
					if !lastProbe[member].IsZero() {
						observed[member] = append(observed[member], at.UnixMilli())
					}
					lastProbe[member] = at
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	aTimes, bTimes := observed[a.Member], observed[b.Member]
	if len(aTimes) < 2 || len(bTimes) < 2 {
		t.Fatalf("too few steady 8 KiB samples: %v", observed)
	}
	for _, times := range [][]int64{aTimes, bTimes} {
		for i := 1; i < len(times); i++ {
			if delta := times[i] - times[i-1]; delta < 9500 || delta > 10500 {
				t.Fatalf("unexpected steady 8 KiB interval: %d ms", delta)
			}
		}
	}
	for _, first := range aTimes {
		for _, second := range bTimes {
			if delta := first - second; delta > -1500 && delta < 1500 {
				t.Fatalf("8 KiB probes were too close: %d ms", delta)
			}
		}
	}
	t.Logf("steady_8KiB_probe_times_ms %v", observed)
}
