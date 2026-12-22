//go:build windows && nativeeventprocess && localackdiag

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func armQProcessDiagnostic(t *testing.T, e *edgeClient, n *edgeRoute) func() edgeACKSummary {
	t.Helper()
	d := t.TempDir()
	t.Setenv("TEMP", d)
	t.Setenv("TMP", d)
	c := &localACKController{}
	t.Cleanup(c.stop)
	e.mu.Lock()
	e.cfg.Relay = "https://localhost/"
	e.remote.Transport = pathView{Scope: n.Route.Scope, Epoch: n.Route.Epoch, Mode: "udp", Revision: 1}
	e.mu.Unlock()
	digest := sha256.Sum256([]byte(e.cfg.Relay))
	plan := &localACKPlan{Boot: e.cfg.Grant.Boot, Pair: [2]uint32{1, 2}, RelayURLHash: hex.EncodeToString(digest[:]), StartUnixMS: time.Now().Add(30 * time.Millisecond).UnixMilli(), DurationMS: 480, AutoSlots: true}
	reply := c.arm(e, filepath.Join(d, "party-relay-ready.json"), localACKExchangeFields{LocalNativeACK: plan})
	if reply.LocalNativeACKArmed == nil || !*reply.LocalNativeACKArmed {
		t.Fatal("local controller refused test window")
	}
	time.Sleep(time.Until(time.UnixMilli(plan.StartUnixMS)) + time.Millisecond)
	return func() edgeACKSummary {
		path := filepath.Join(d, "native-ack-window-"+strconv.FormatInt(plan.StartUnixMS, 10)+".json")
		waitUDP(t, 2, func() bool { _, err := os.Stat(path); return err == nil })
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("missing local report")
		}
		var report localACKWindowReport
		if err = json.Unmarshal(raw, &report); err != nil || !report.Complete || report.ViewInvalidatedMS != nil {
			t.Fatal("invalid local report")
		}
		counts, err := json.Marshal(report.LocalIO.Consumer)
		if err != nil {
			t.Fatal("consumer JSON")
		}
		t.Logf("complete opt-in report, anonymous counts %s", counts)
		return report.LocalIO
	}
}
