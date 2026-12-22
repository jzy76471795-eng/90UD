package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestNamesDecoder(t *testing.T) {
	req := pilotRequest{Peer: 2, Scope: 55, Epoch: 4, Revision: 8, Action: "probe", KnownAttempt: strings.Repeat("a", 32)}
	q := steadyNames{Peer: req.Peer, Scope: req.Scope, Epoch: req.Epoch, Revision: req.Revision, Attempt: req.KnownAttempt, Mode: "direct", MaterialsUnchanged: true, ValidForMS: 2810, MediaBits: 31, Receipt: strings.Repeat("b", 32)}
	good, _ := json.Marshal(q)
	h := make(http.Header)
	h.Set(signalNameHeader, signalNameProfile)
	h.Set(cacheConsentHeader, cacheConsentV2)
	h.Set(pilotCompactStateHeader, pilotCompactStateProfile)
	r := &http.Response{ProtoMajor: 2, TLS: &tls.ConnectionState{NegotiatedProtocol: "h2"}, Header: h}
	if *signalNames || allowSteadyNames(pilotSignalPath, true, req) {
		t.Fatal("default")
	}
	*signalNames = true
	defer func() { *signalNames = false }()
	if !allowSteadyNames(pilotSignalPath, true, req) || allowSteadyNames(shadowPath, true, req) || allowSteadyNames(pilotSignalPath, false, req) {
		t.Fatal("gate")
	}
	var got pilotReply
	raw, err := expandSteadyResponse(true, r, good, req, &got)
	if err != nil || strictJSON(raw, &got) != nil || got.Peer != req.Peer || got.ValidForMS != q.ValidForMS || got.MediaBits != q.MediaBits || got.Attempt != q.Attempt || got.Receipt != q.Receipt || !got.MaterialsUnchanged || got.Mode != "direct" {
		t.Fatal("reconstruct")
	}
	if _, err := expandSteadyResponse(false, r, good, req, &got); err == nil {
		t.Fatal("unrequested")
	}
	for _, wire := range [][]byte{append([]byte("{\"p\":9,"), good[1:]...), append([]byte("{\"x\":0,"), good[1:]...), bytes.Replace(good, []byte("\"v\":2810"), []byte("\"v\":null"), 1), bytes.Replace(good, []byte("\"s\":"), []byte("\"S\":"), 1), bytes.Replace(good, []byte("\"direct\""), []byte("\"direct_wss\""), 1), good[:len(good)-1], []byte("{}")} {
		if _, err := expandSteadyResponse(true, r, wire, req, &got); err == nil {
			t.Fatal("invalid encoding")
		}
	}
	for _, key := range []string{cacheConsentHeader, signalNameHeader, pilotCompactStateHeader} {
		h := r.Header.Clone()
		h.Add(key, h.Get(key))
		x := *r
		x.Header = h
		if _, err := expandSteadyResponse(true, &x, good, req, &got); err == nil {
			t.Fatal("duplicate")
		}
		h.Del(key)
		if _, err := expandSteadyResponse(true, &x, good, req, &got); err == nil {
			t.Fatal("missing")
		}
	}
	req.Revision++
	if _, err := expandSteadyResponse(true, r, good, req, &got); err == nil {
		t.Fatal("revision")
	}
}
