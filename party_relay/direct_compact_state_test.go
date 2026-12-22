package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

type directCompactFixture struct {
	h      *serviceHarness
	client *http.Client
	actors []directFixtureActor
	view   uint64
}

func makeDirectCompactFixture(t *testing.T, attachCounter *compactTLSCount) directCompactFixture {
	t.Helper()
	h, h2 := directTLSFixture(t)
	if attachCounter != nil {
		dialer := &net.Dialer{Timeout: time.Second}
		h2.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &compactCountConn{Conn: conn, count: attachCounter}, nil
		}
	}
	actors, view := directFixtureParty(t, h)
	return directCompactFixture{h, h2, actors, view}
}

func (f directCompactFixture) probe(t *testing.T, from, to int, q directSignalRequest, optIn bool, status int) (directSignalReply, uint64, uint64) {
	t.Helper()
	local, peer := f.actors[from], f.actors[to]
	q.Scope, q.Epoch, q.View, q.Context, q.Peer = wssFixtureScope, wssFixtureEpoch, f.view, local.ctx, peer.grant.Member
	r := directSignedRequest(t, f.h.http.URL, directSignalPath, local.grant, q)
	if optIn {
		r.Header.Set(directStateHeader, directStateProfile)
	}
	response, err := f.client.Do(r)
	if err != nil {
		t.Fatal("direct state HTTPS request failed")
	}
	defer response.Body.Close()
	if response.ProtoMajor != 2 || response.StatusCode != status {
		t.Fatalf("direct state returned HTTP/%d %d, want HTTP/2 %d", response.ProtoMajor, response.StatusCode, status)
	}
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal("direct state response read failed")
	}
	if status != http.StatusOK {
		return directSignalReply{}, uint64(r.ContentLength), uint64(len(raw))
	}
	if response.Header.Get("Cache-Control") != "no-store" ||
		(response.Header.Get(directStateHeader) == directStateProfile) != optIn {
		t.Fatal("compact signaling capability was not negotiated on this HTTPS reply")
	}
	var reply directSignalReply
	if json.Unmarshal(raw, &reply) != nil {
		t.Fatal("direct state reply invalid")
	}
	return reply, uint64(r.ContentLength), uint64(len(raw))
}

func (f directCompactFixture) active(t *testing.T) directSignalReply {
	t.Helper()
	return exerciseSignedPeerICE(t, f.actors, func(side int, q directSignalRequest) directSignalReply {
		out, _, _ := f.probe(t, side, 1-side, q, side == 0, http.StatusOK)
		if out.MaterialsUnchanged {
			t.Fatal("direct ICE setup was incorrectly compacted")
		}
		return out
	})
}

func TestDirectCompactStatePreservesLegacyAndMatchesExactActiveAttempt(t *testing.T) {
	f := makeDirectCompactFixture(t, nil)
	active := f.active(t)
	time.Sleep(2 * time.Millisecond)
	base := directSignalRequest{Action: "probe"}
	full, _, _ := f.probe(t, 0, 1, base, true, http.StatusOK)
	exact := directSignalRequest{Action: "probe", Revision: full.Revision, KnownAttempt: full.Attempt}
	compact, _, _ := f.probe(t, 0, 1, exact, true, http.StatusOK)
	if full.Revision != active.Revision || full.Attempt == "" || full.ICE == nil || full.Key == "" || full.Receipt == "" ||
		full.MaterialsUnchanged || !compact.MaterialsUnchanged || compact.ICE != nil || compact.Key != "" {
		t.Fatal("unexpected full or compact materials for the current route")
	}
	if compact.Peer != full.Peer || compact.Scope != full.Scope || compact.Epoch != full.Epoch ||
		compact.Mode != "direct" || compact.PairWire != full.PairWire || compact.Attempt != full.Attempt ||
		compact.Revision != full.Revision || compact.Receipt != full.Receipt || compact.ValidForMS <= 0 {
		t.Fatal("compact reply dropped or altered a live authority or consent field")
	}

	old, _, _ := f.probe(t, 1, 0, base, false, http.StatusOK)
	if old.ICE == nil || old.Key != full.Key || old.Attempt != full.Attempt || old.MaterialsUnchanged {
		t.Fatal("ordinary 1.5.30 probe did not receive its existing setup fields")
	}
	stale := exact
	stale.Revision++
	wrongAttempt := exact
	wrongAttempt.KnownAttempt = randomHex(16)
	for _, q := range []directSignalRequest{stale, wrongAttempt} {
		res, _, _ := f.probe(t, 0, 1, q, true, http.StatusOK)
		if res.ICE == nil || res.Key != full.Key || res.Attempt != full.Attempt ||
			res.Revision != full.Revision || res.MaterialsUnchanged {
			t.Fatal("a cache miss did not recover full, current material")
		}
	}
	f.probe(t, 1, 0, exact, false, http.StatusBadRequest)
	upload := exact
	upload.ICE = full.ICE
	f.probe(t, 1, 0, upload, true, http.StatusBadRequest)
	f.probe(t, 1, 0, directSignalRequest{
		Action: "consent", Revision: compact.Revision, Receipt: compact.Receipt,
	}, false, http.StatusOK)
	relay, _, _ := f.probe(t, 1, 0, directSignalRequest{Action: "fallback", Revision: active.Revision}, false, http.StatusOK)
	changed, _, _ := f.probe(t, 0, 1, exact, true, http.StatusOK)
	if changed.Mode != "relay" || changed.Revision != relay.Revision ||
		changed.Revision <= exact.Revision || changed.Attempt != "" || changed.MaterialsUnchanged {
		t.Fatal("a retired direct attempt was compacted or reused after fallback")
	}
}

type compactTLSCount struct{ rx, tx atomic.Uint64 }

type compactCountConn struct {
	net.Conn
	count *compactTLSCount
}

func (c *compactCountConn) Read(buf []byte) (int, error) {
	n, err := c.Conn.Read(buf)
	c.count.rx.Add(uint64(n))
	return n, err
}

func (c *compactCountConn) Write(buf []byte) (int, error) {
	n, err := c.Conn.Write(buf)
	c.count.tx.Add(uint64(n))
	return n, err
}

func TestDirectCompactStateReducesExistingHTTP2TLSBytes(t *testing.T) {
	counter := &compactTLSCount{}
	f := makeDirectCompactFixture(t, counter)
	f.active(t)

	probe := directSignalRequest{Action: "probe"}
	var hint [2]directSignalRequest
	for side := range hint {
		full, _, _ := f.probe(t, side, 1-side, probe, true, http.StatusOK)
		hint[side] = directSignalRequest{Action: "probe", Revision: full.Revision, KnownAttempt: full.Attempt}
		f.probe(t, side, 1-side, probe, false, http.StatusOK)
		f.probe(t, side, 1-side, hint[side], true, http.StatusOK)
	}
	type totals struct{ request, response, sent, received uint64 }
	var legacy, compact totals
	add := func(side int, q directSignalRequest, activeProfile bool, sum *totals) {
		beforeRead, beforeWrite := counter.rx.Load(), counter.tx.Load()
		result, reqBytes, replyBytes := f.probe(t, side, 1-side, q, activeProfile, http.StatusOK)
		if result.MaterialsUnchanged != activeProfile {
			t.Fatal("measured request did not receive the intended response profile")
		}
		sum.request += reqBytes
		sum.response += replyBytes
		sum.received += counter.rx.Load() - beforeRead
		sum.sent += counter.tx.Load() - beforeWrite
	}
	const rounds = 4
	for round := 0; round < rounds; round++ {
		side := round % 2
		add(side, probe, false, &legacy)
		add(side, hint[side], true, &compact)
	}
	if compact.response >= legacy.response || compact.sent+compact.received >= legacy.sent+legacy.received {
		t.Fatal("compact state did not reduce measured bidirectional traffic")
	}
	t.Logf("matched_probes_per_profile=%d legacy_json_request=%d legacy_json_response=%d compact_json_request=%d compact_json_response=%d",
		rounds, legacy.request, legacy.response, compact.request, compact.response)
	t.Logf("legacy_TLS_client_sent=%d legacy_TLS_client_received=%d compact_TLS_client_sent=%d compact_TLS_client_received=%d",
		legacy.sent, legacy.received, compact.sent, compact.received)
}
