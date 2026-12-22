package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestScopedNativeAuditControlAndRouteIsolation(t *testing.T) {
	h := harness(t)
	req := map[string]any{"member_ids": []uint32{1, 2}, "duration_seconds": 10}
	unauthenticated, err := h.client.Get(h.http.URL + scopedNativeAuditRoute)
	if err != nil {
		t.Fatal(err)
	}
	unauthenticated.Body.Close()
	if unauthenticated.StatusCode != http.StatusUnauthorized {
		t.Fatal("diagnostic endpoint must require control authentication")
	}
	if code, _ := h.control(http.MethodPost, scopedNativeAuditRoute, req); code != 409 {
		t.Fatalf("absent route status = %d", code)
	}
	a, b, c := h.grant(31), h.grant(32), h.grant(33)
	h.bind(a, 31, 101, 201, 14)
	h.bind(b, 32, 102, 202, 14)
	h.bind(c, 33, 103, 203, 14)
	if code, _ := h.routes([]Member{{a.Member, 56, 71, true}, {b.Member, 56, 71, true}, {c.Member, 56, 71, true}}, nil); code != 200 {
		t.Fatalf("route status = %d", code)
	}
	req["member_ids"] = []uint32{a.Member, b.Member}
	if code, raw := h.control(http.MethodPost, scopedNativeAuditRoute, req); code != 200 {
		t.Fatalf("start status = %d: %s", code, raw)
	}
	if code, _ := h.control(http.MethodPost, scopedNativeAuditRoute, req); code != 409 {
		t.Fatalf("concurrent start status = %d", code)
	}
	lease := h.s.scopedAudit.current.Load()
	midway := time.Now()
	one := make([]byte, 290)
	one[1] = 0x68
	write := func(src, dst uint32, scope, epoch uint64, kind uint8, at time.Time) {
		h.s.scopedAudit.observe(Packet{H: Header{Source: src, Target: dst, Scope: scope, Epoch: epoch, Kind: kind},
			At: at, Data: fixtureReliableRecord(1, one)})
	}
	write(a.Member, b.Member, 56, 71, 1, midway)
	write(b.Member, a.Member, 56, 71, 1, midway)
	write(c.Member, a.Member, 56, 71, 1, midway)
	write(a.Member, c.Member, 56, 71, 1, midway)
	write(a.Member, b.Member, 57, 71, 1, midway)
	write(a.Member, b.Member, 56, 72, 1, midway)
	write(a.Member, b.Member, 56, 71, 2, midway)
	write(a.Member, b.Member, 56, 71, 1, lease.until)
	code, raw := h.control(http.MethodGet, scopedNativeAuditRoute, nil)
	var status struct {
		First  map[string]uint64 `json:"first_to_second"`
		Second map[string]uint64 `json:"second_to_first"`
	}
	if code != 200 || json.Unmarshal(raw, &status) != nil ||
		status.First["datagrams"] != 1 || status.Second["datagrams"] != 1 ||
		status.First["record_large_app_0068_records"] != 1 || status.Second["record_large_app_0068_records"] != 1 {
		t.Fatalf("unexpected scope counters status=%d datagrams=%d/%d", code, status.First["datagrams"], status.Second["datagrams"])
	}
	lease.finish()
	if got := lease.report(lease.until); got["active"] != false || lease.live[0] != nil {
		t.Fatal("completed audit must drop its per-packet state")
	}
}
