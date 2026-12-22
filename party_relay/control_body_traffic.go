package main

import (
	"net/http"
	"strings"
	"sync/atomic"
)

// Only bounded application bodies are counted. TLS/HTTP headers, WebSocket
// frames and requests rejected before readBody are outside these counters.
type controlBodyTraffic struct {
	actions                                           [7]controlBodyBucket
	state, stream, report, renew, setup, keep, direct controlBodyBucket
	edgeOther, internal, other                        controlBodyBucket
}

type controlBodyBucket struct {
	requests, requestBytes, responseBytes atomic.Uint64
}

type controlBodySnapshot struct {
	Requests      uint64 `json:"requests"`
	RequestBytes  uint64 `json:"request_body_bytes"`
	ResponseBytes uint64 `json:"response_body_bytes"`
}

func (b *controlBodyBucket) snapshot() controlBodySnapshot {
	return controlBodySnapshot{b.requests.Load(), b.requestBytes.Load(), b.responseBytes.Load()}
}

func (c *controlBodyTraffic) snapshot() map[string]controlBodySnapshot {
	return map[string]controlBodySnapshot{
		"state":            c.state.snapshot(),
		"state_stream":     c.stream.snapshot(),
		"report":           c.report.snapshot(),
		"udp_renew":        c.renew.snapshot(),
		"udp_setup":        c.setup.snapshot(),
		"keep":             c.keep.snapshot(),
		"direct_signal":    c.direct.snapshot(),
		"edge_other":       c.edgeOther.snapshot(),
		"internal_control": c.internal.snapshot(),
		"other":            c.other.snapshot(),
	}
}

// Never retain path text, query strings, headers, session IDs or body data.
func (c *controlBodyTraffic) bucket(path string) *controlBodyBucket {
	switch path {
	case "/v1/edge/state":
		return &c.state
	case edgeStateStreamPath:
		return &c.stream
	case "/v1/edge/report":
		return &c.report
	case udpGuardedRenewPath:
		return &c.renew
	case "/v1/edge/udp/prepare", "/v1/edge/udp/confirm", "/v1/edge/udp/select":
		return &c.setup
	case independentControlKeepPath:
		return &c.keep
	case directSignalPath:
		return &c.direct
	}
	if strings.HasPrefix(path, "/v1/edge/") {
		return &c.edgeOther
	}
	if strings.HasPrefix(path, "/v1/control/") {
		return &c.internal
	}
	return &c.other
}

func (c *controlBodyTraffic) track(w http.ResponseWriter, path string, read int) http.ResponseWriter {
	bucket := c.bucket(path)
	bucket.requests.Add(1)
	bucket.requestBytes.Add(uint64(read))
	return &controlBodyWriter{ResponseWriter: w, bucket: bucket}
}

type controlBodyWriter struct {
	http.ResponseWriter
	bucket *controlBodyBucket
	action *controlBodyBucket
}

// ResponseController follows Unwrap for HTTP/2 deadlines and flushes.
func (w *controlBodyWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *controlBodyWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	// Update after each write so a long-running subscription is visible
	// while open. An interrupted write contributes only the accepted bytes.
	w.bucket.responseBytes.Add(uint64(n))
	if w.action != nil {
		w.action.responseBytes.Add(uint64(n))
	}
	return n, err
}
