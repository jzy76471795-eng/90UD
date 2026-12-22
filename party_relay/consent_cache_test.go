package main

import (
	"strings"
	"testing"
	"time"
)

func TestConsentExactProof(t *testing.T) {
	f := newPeerMonitorFixture(t, true, true, "v1", "v1")
	a, b := f.actors[0], f.actors[1]
	wait := func() { time.Sleep(87 * time.Millisecond); f.refresh(t, a); f.refresh(t, b) }
	udp := exerciseSignedPeerICE(t, f.actors, func(i int, q directSignalRequest) directSignalReply {
		wait()
		return f.signal(t, f.actors[i], f.actors[1-i], q, 200)
	})
	wait()
	rp := f.signal(t, b, a, directSignalRequest{Action: "probe"}, 200)
	if len(rp.Receipt) != 32 {
		t.Fatal("missing consent")
	}
	q := directSignalRequest{Action: "consent", Receipt: rp.Receipt, Revision: udp.Revision, KnownAttempt: udp.Attempt}
	q.Peer, q.Scope, q.Epoch, q.View, q.Context = b.grant.Member, 81, 7, f.view, a.ctx
	send := func(req directSignalRequest, version string, code int) directSignalReply {
		wait()
		r := directSignedRequest(t, f.http.URL, directSignalPath, a.grant, req)
		r.Header.Set(directStateHeader, directStateProfile)
		if version != "" {
			r.Header.Set(cacheConsentHeader, version)
		}
		return directExpectResponse(t, f.h2, r, 2, code)
	}
	send(q, "", 400)
	bad := q
	bad.Receipt = strings.Repeat("z", 32)
	send(bad, cacheConsentV2, 400)
	r := send(q, cacheConsentV2, 200)
	if !r.MaterialsUnchanged || r.ICE != nil || r.Key != "" || r.Revision != udp.Revision || r.Attempt != udp.Attempt {
		t.Fatal("consent cache did not match active pair")
	}
	send(q, cacheConsentV2, 409)
	q.Action = "probe"
	q.Receipt = ""
	q.KnownAttempt = strings.Repeat("0", 32)
	if send(q, cacheConsentV2, 200).MaterialsUnchanged {
		t.Fatal("accepted stale reference")
	}
}
