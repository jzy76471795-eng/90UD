package main

import (
	"io"
	"net/http"
	"testing"
	"time"
)

func TestMReportAcknowledgement(t *testing.T) {
	f := newOnlyFixture(t, true, peerOnlyProfile, peerOnlyProfile)
	a := f.actors[0]
	s := f.s.registry.lookup(a.grant.Member)
	send := func(context uint32, headers int, want bool) {
		t.Helper()
		report := nativeReport{Actor: a.actor, Socket: 19, Port: 32000, Context: context, Installed: f.view}
		req := directSignedRequest(t, f.http.URL, "/v1/edge/report", a.grant, report)
		for i := 0; i < headers; i++ {
			req.Header.Add(reportKeepHeader, reportKeepProfile)
		}
		s.httpsLease.mu.Lock()
		old := s.httpsLease.until
		s.httpsLease.mu.Unlock()
		res, err := f.h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, res.Body)
		s.httpsLease.mu.Lock()
		updated := s.httpsLease.until
		s.httpsLease.mu.Unlock()
		if res.StatusCode != http.StatusOK || (res.Header.Get(reportKeepHeader) == reportKeepProfile) != want || updated.After(old) != want || updated.After(time.Now().Add(independentControlWindow)) {
			t.Fatalf("unexpected report keep result: %d", res.StatusCode)
		}
	}
	send(a.ctx, 0, false)
	send(a.ctx, 2, false)
	send(0, 1, false)
	time.Sleep(10 * time.Millisecond)
	send(a.ctx, 1, true)
}
