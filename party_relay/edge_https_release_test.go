package main

import (
	"bytes"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestProductionHTTP2ProfilePreservesHTTP1AndOneUseGrant(t *testing.T) {
	certificate, roots, err := laboratoryTLS()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{0x31}, 32)
	service := newService(key, 16)
	server := newRelayHTTPServer(service, certificate)
	finished := make(chan error, 1)
	go func() { finished <- server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() {
		service.close()
		_ = server.Close()
		if err := <-finished; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("unexpected listener exit: %v", err)
		}
	})
	base := "https://" + listener.Addr().String()
	client := func(h2 bool) *http.Client {
		config := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}
		if h2 {
			config.NextProtos = []string{"h2", "http/1.1"}
		}
		transport := &http.Transport{TLSClientConfig: config, Protocols: edgeHTTPSProtocols(h2)}
		t.Cleanup(transport.CloseIdleConnections)
		return &http.Client{Transport: transport, Timeout: 2 * time.Second}
	}
	h1, h2 := client(false), client(true)
	dialer := websocket.Dialer{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}},
		Subprotocols:    []string{"90us-rlv2-v1"},
	}
	h := &serviceHarness{t: t, s: service, http: &httptest.Server{URL: base}, key: key, client: h1, dial: dialer}
	modern := h.grant(1)
	legacy := h.grant(2)

	assertRequest := func(client *http.Client, r *http.Request, wantProtocol, wantStatus int) {
		t.Helper()
		result, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer result.Body.Close()
		if _, err := io.Copy(io.Discard, result.Body); err != nil {
			t.Fatal(err)
		}
		if result.ProtoMajor != wantProtocol || result.StatusCode != wantStatus {
			t.Fatalf("%s returned HTTP/%d status %d; want HTTP/%d status %d",
				r.URL.Path, result.ProtoMajor, result.StatusCode, wantProtocol, wantStatus)
		}
	}
	request := func(path string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	control := func(g sessionGrant) *http.Request {
		secret, err := hex.DecodeString(g.Secret)
		if err != nil {
			t.Fatal(err)
		}
		r := request("/v1/edge/state")
		r.Header.Set("X-Relay-Member", fmt.Sprint(g.Member))
		r.Header.Set("X-Relay-Session", fmt.Sprint(g.Session))
		signRequest(r, nil, derive(secret, "product/edge-http"), "edge-v1")
		return r
	}

	for _, path := range []string{"/v1/clock", "/v1/control/status", "/v1/control/diagnostics/native-payload"} {
		assertRequest(h2, request(path), 2, http.StatusMisdirectedRequest)
	}
	assertRequest(h1, request("/v1/clock"), 1, http.StatusOK)
	upgradeOverH2 := request("/v1/edge")
	upgradeOverH2.Header.Set("Authorization", "Bearer "+modern.Token)
	upgradeOverH2.Header.Set("Sec-WebSocket-Protocol", "90us-rlv2-v1")
	upgradeOverH2.Header.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
	assertRequest(h2, upgradeOverH2, 2, http.StatusMisdirectedRequest)

	legacyEdge := h.edge(legacy)
	defer legacyEdge.c.Close()
	assertRequest(h2, control(legacy), 2, http.StatusMisdirectedRequest)
	assertRequest(h1, control(legacy), 1, http.StatusOK)

	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+modern.Token)
	headers.Set(edgeHTTPSProfileHeader, edgeHTTPSHTTP2Profile)
	wsURL := strings.Replace(base, "https:", "wss:", 1) + "/v1/edge"
	connection, upgrade, err := dialer.Dial(wsURL, headers)
	if err != nil {
		t.Fatal("wrong-protocol rejection consumed the one-use grant", err)
	}
	defer connection.Close()
	if upgrade.Header.Get(edgeHTTPSProfileHeader) != edgeHTTPSHTTP2Profile ||
		connection.UnderlyingConn().(*tls.Conn).ConnectionState().NegotiatedProtocol != "http/1.1" {
		t.Fatal("new profile must be negotiated on the legacy WebSocket connection")
	}
	reuse, response, err := dialer.Dial(wsURL, headers)
	if err == nil {
		reuse.Close()
		t.Fatal("one-use grant was redeemed again")
	}
	if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatal("one-use grant replay returned an unexpected response")
	}
	response.Body.Close()

	signed := control(modern)
	assertRequest(h2, signed, 2, http.StatusOK)
	assertRequest(h2, signed.Clone(signed.Context()), 2, http.StatusUnauthorized)
	assertRequest(h2, request("/v1/edge/state"), 2, http.StatusUnauthorized)
	assertRequest(h1, control(modern), 1, http.StatusOK)
	t.Log("production ALPN, H1-only operations, mixed opt-in, signed H2 state and nonce rejection passed")
}
