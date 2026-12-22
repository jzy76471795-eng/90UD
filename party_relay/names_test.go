package main

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNamesProjection(t *testing.T) {
	q := directSignalRequest{Peer: 2, Scope: 55, Epoch: 4, Revision: 8, Action: "probe", KnownAttempt: strings.Repeat("a", 32)}
	r := directSignalReply{Peer: q.Peer, Scope: q.Scope, Epoch: q.Epoch, Revision: q.Revision, Attempt: q.KnownAttempt, Mode: "direct", MaterialsUnchanged: true, ValidForMS: 2810, MediaBits: 31, Receipt: strings.Repeat("b", 32)}
	compact, ok := r.shortenSignal(q)
	if !ok || compact.expandSignal() != r {
		t.Fatal("roundtrip")
	}
	orig, _ := json.Marshal(r)
	short, _ := json.Marshal(compact)
	t.Logf("sim original=%d reduced=%d", len(orig), len(short))
	if len(short) >= len(orig) {
		t.Fatal("size")
	}
	for _, action := range []string{"probe", "consent"} {
		q.Action = action
		for i := 0; i < 256; i++ {
			x := r
			x.MediaBits = uint8(i)
			x.ValidForMS = int64(i + 1)
			x.Chosen6 = i%2 == 0
			c, ok := x.shortenSignal(q)
			if !ok || c.expandSignal() != x {
				t.Fatal("loss")
			}
		}
	}
	for _, change := range []func(*directSignalReply){
		func(v *directSignalReply) { v.ICE = &directICESignal{} },
		func(v *directSignalReply) { v.Mode = "direct_wss" },
		func(v *directSignalReply) { v.MaterialsUnchanged = false },
		func(v *directSignalReply) { v.Key = "synthetic" },
		func(v *directSignalReply) { v.Revision++ },
		func(v *directSignalReply) { v.FightPair = true },
		func(v *directSignalReply) { v.RoomPack = 1 },
		func(v *directSignalReply) { v.ACKWindow = 1 },
		func(v *directSignalReply) { v.RetryAllowed = true },
		func(v *directSignalReply) { v.RoomSource = true },
		func(v *directSignalReply) { v.Attempt = "" }, func(v *directSignalReply) { v.Peer++ },
	} {
		v := r
		change(&v)
		if _, ok := v.shortenSignal(q); ok {
			t.Fatal("nonsteady")
		}
	}
	for _, change := range []func(*directSignalRequest){
		func(x *directSignalRequest) { x.RoomPhase = 1 }, func(x *directSignalRequest) { x.TrialOf = 1 },
		func(x *directSignalRequest) { x.Action = "installed" }, func(x *directSignalRequest) { x.Epoch++ },
		func(x *directSignalRequest) { x.KnownAttempt = "" }, func(x *directSignalRequest) { x.Scope++ },
	} {
		x := q
		change(&x)
		if _, ok := r.shortenSignal(x); ok {
			t.Fatal("request boundary")
		}
	}
	if !*signalNames {
		t.Fatal("missing release default")
	}
	defer func() { *signalNames = true }()
	*signalNames = false
	req := &http.Request{Header: make(http.Header), ProtoMajor: 2, TLS: &tls.ConnectionState{NegotiatedProtocol: "h2"}}
	req.Header.Set(signalNameHeader, signalNameProfile)
	if writeSteadyReply(httptest.NewRecorder(), req, q, r) {
		t.Fatal("off")
	}
	*signalNames = true
	if !writeSteadyReply(httptest.NewRecorder(), req, q, r) {
		t.Fatal("on")
	}
	req.Header.Add(signalNameHeader, signalNameProfile)
	if writeSteadyReply(httptest.NewRecorder(), req, q, r) {
		t.Fatal("repeated")
	}
	req.Header.Del(signalNameHeader)
	if writeSteadyReply(httptest.NewRecorder(), req, q, r) {
		t.Fatal("absent")
	}
}
