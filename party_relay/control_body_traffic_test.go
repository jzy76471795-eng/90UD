package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type shortControlBodyWriter struct{ http.ResponseWriter }

func (shortControlBodyWriter) Write([]byte) (int, error) { return 2, io.ErrShortWrite }

func TestControlBodyTrafficBoundedClassification(t *testing.T) {
	var traffic controlBodyTraffic
	paths := map[string]string{
		"state":            "/v1/edge/state",
		"state_stream":     edgeStateStreamPath,
		"udp_renew":        udpGuardedRenewPath,
		"udp_setup":        "/v1/edge/udp/select",
		"keep":             independentControlKeepPath,
		"direct_signal":    directSignalPath,
		"report":           "/v1/edge/report",
		"internal_control": "/v1/control/status",
		"edge_other":       "/v1/edge/unknown-private-path",
		"other":            "/unknown-private-path",
	}
	for name, path := range paths {
		w := traffic.track(shortControlBodyWriter{httptest.NewRecorder()}, path, 4)
		if n, err := w.Write([]byte("abcdef")); n != 2 || err != io.ErrShortWrite {
			t.Fatal("partial write result changed")
		}
		if traffic.snapshot()[name] != (controlBodySnapshot{1, 4, 2}) {
			t.Fatalf("incorrect counter for %s", name)
		}
	}
	if len(traffic.snapshot()) != len(paths) {
		t.Fatal("arbitrary route text created more counters")
	}
}

func TestControlBodyTrafficHTTP2OpenStream(t *testing.T) {
	h, h2 := directTLSFixturePolicy(t, true, map[uint32]bool{1: true})
	grant := h.grant(1)
	h.bind(grant, 1, 101, 11, 1)
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+grant.Token)
	headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
	headers.Set(directSignalHeader, directSignalProfile)
	headers.Set(independentControlHeader, independentControlProfile)
	headers.Set(managedRelayWireHeader, managedRelayWireProfile)
	headers.Set(edgeStateStreamHeader, edgeStateStreamProfile)
	url := strings.Replace(h.http.URL, "https:", "wss:", 1) + "/v1/edge"
	conn, upgrade, err := h.dial.Dial(url, headers)
	if err != nil {
		t.Fatal("H1 upgrade failed")
	}
	defer conn.Close()
	if upgrade.Header.Get(edgeStateStreamHeader) != edgeStateStreamProfile {
		t.Fatal("stream capability not negotiated")
	}
	await(t, func() bool { return h.s.registry.lookup(grant.Member).connected.Load() })
	req := directSignedRequest(t, h.http.URL, edgeStateStreamPath, grant, nil)
	req.Header.Set(edgeStateStreamHeader, edgeStateStreamProfile)
	res, err := h2.Do(req)
	if err != nil {
		t.Fatal("signed H2 subscription failed")
	}
	defer res.Body.Close()
	if res.ProtoMajor != 2 || res.StatusCode != 200 {
		t.Fatal("unexpected stream response")
	}
	reader := bufio.NewReader(res.Body)
	var received uint64
	for range 2 {
		line, err := reader.ReadBytes('\n')
		if err != nil || !json.Valid(line) {
			t.Fatal("missing flushed H2 frame")
		}
		received += uint64(len(line))
		stats := h.s.controlTraffic.snapshot()
		if stats["state_stream"].Requests != 1 || stats["state_stream"].ResponseBytes < received ||
			stats["internal_control"].Requests != 2 || stats["other"].Requests != 0 {
			t.Fatal("live control counters missed data or included WebSocket traffic")
		}
	}
}

func TestControlBodyTrafficCountsEncodedStateOnly(t *testing.T) {
	s := newService(bytes.Repeat([]byte{0x31}, 32), 16)
	defer s.close()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/v1/edge/state", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	w := s.controlTraffic.track(recorder, request.URL.Path, 0)
	s.writeEdgeState(w, request, bytes.Repeat([]byte{0x41}, 1024))
	stats := s.controlTraffic.snapshot()["state"]
	if recorder.Header().Get("Content-Encoding") != "gzip" || stats.ResponseBytes != uint64(recorder.Body.Len()) ||
		stats.ResponseBytes >= 1024 || stats.RequestBytes != 0 {
		t.Fatal("compressed response double counted")
	}
}
