//go:build windows && localackdiag

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type localACKExchangeFields struct {
	LocalNativeACK      *localACKPlan `json:"local_native_ack,omitempty"`
	LocalNativeACKArmed *bool         `json:"local_native_ack_armed,omitempty"`
}

type localACKPlan struct {
	Boot          string    `json:"boot"`
	Pair          [2]uint32 `json:"pair"`
	RelayURLHash  string    `json:"relay_url_sha256"`
	StartUnixMS   int64     `json:"start_unix_ms"`
	DurationMS    int64     `json:"duration_ms"`
	AutoSlots     bool      `json:"auto_slots"`
	OutgoingSlots [2]byte   `json:"outgoing_slots"`
	IncomingSlots [2]byte   `json:"incoming_slots"`
}

const localACKMaxWindows = 4

type localACKController struct {
	mu                     sync.Mutex
	active                 *localACKWindow
	closed                 bool
	peer                   uint32
	windows                int
	lastStartMS, lastEndMS int64
}

type localACKWindow struct {
	once        sync.Once
	controller  *localACKController
	edge        *edgeClient
	audit       *edgeACKDiagnostic
	destination string
}

type localACKWindowReport struct {
	StartUnixMS       int64               `json:"start_unix_ms"`
	DurationMS        int64               `json:"duration_ms"`
	Complete          bool                `json:"complete"`
	LocalIO           edgeACKSummary      `json:"local_io"`
	Selection         []ackSelectionEvent `json:"selection"`
	SelectionOverflow uint64              `json:"selection_overflow"`
	StateRPC          []ackStateRPCEvent  `json:"state_rpc"`
	StateRPCOverflow  uint64              `json:"state_rpc_overflow"`
	ViewInvalidatedMS *int64              `json:"view_invalidated_ms,omitempty"`
}

func (c *localACKController) arm(e *edgeClient, readyPath string, fields localACKExchangeFields) localACKExchangeFields {
	if fields.LocalNativeACK == nil {
		return localACKExchangeFields{}
	}
	armed := c.armPlan(e, readyPath, fields.LocalNativeACK)
	return localACKExchangeFields{LocalNativeACKArmed: &armed}
}

func (c *localACKController) armPlan(e *edgeClient, readyPath string, plan *localACKPlan) bool {
	if plan == nil || !e.cfg.ParentIPC || plan.Boot == "" || plan.Boot != e.cfg.Grant.Boot ||
		plan.Pair[0] == 0 || plan.Pair[1] == 0 || plan.Pair[0] == plan.Pair[1] ||
		plan.DurationMS < 250 || plan.DurationMS > ackDiagnosticMaxDuration.Milliseconds() {
		return false
	}
	for _, row := range [2][2]byte{plan.OutgoingSlots, plan.IncomingSlots} {
		if row[0] > 9 || row[1] > 9 {
			return false
		}
	}
	peer := plan.Pair[1]
	if e.cfg.Grant.Member != plan.Pair[0] {
		if e.cfg.Grant.Member != peer {
			return false
		}
		peer = plan.Pair[0]
	}
	endpoint, err := url.Parse(e.cfg.Relay)
	digest := sha256.Sum256([]byte(e.cfg.Relay))
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" ||
		plan.RelayURLHash != hex.EncodeToString(digest[:]) {
		return false
	}
	if !filepath.IsAbs(readyPath) || !strings.EqualFold(filepath.Base(readyPath), "party-relay-ready.json") {
		return false
	}
	directory, err := filepath.EvalSymlinks(filepath.Dir(readyPath))
	if err != nil {
		return false
	}
	expectedDirectory, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil || !strings.EqualFold(directory, expectedDirectory) {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.active != nil || c.windows >= localACKMaxWindows ||
		plan.StartUnixMS <= c.lastStartMS || plan.StartUnixMS < c.lastEndMS ||
		(c.windows > 0 && c.peer != peer) {
		return false
	}
	now := time.Now()
	delay := time.UnixMilli(plan.StartUnixMS).Sub(now)
	if delay < 0 || delay > 5*time.Second {
		return false
	}
	e.mu.RLock()
	node := e.nodes[peer]
	path, view := e.remote.Transport, e.remote.Version
	current := node != nil && len(e.nodes) == 1 && e.remote.Active && !path.Failed && path.Scope != 0 &&
		path.Scope == node.Route.Scope && path.Epoch == node.Route.Epoch && e.native.Installed == e.published &&
		e.published != 0 && e.published == view && !e.pathFailed && time.Now().Before(e.deadline)
	socket := e.native.Socket
	e.mu.RUnlock()
	if !current {
		return false
	}
	audit := &edgeACKDiagnostic{node: node, path: path, view: view, nativeSocket: socket,
		start: now.Add(delay), until: now.Add(delay + time.Duration(plan.DurationMS)*time.Millisecond),
		slots:     [2]ackDiagnosticSlots{{plan.OutgoingSlots[0], plan.OutgoingSlots[1]}, {plan.IncomingSlots[0], plan.IncomingSlots[1]}},
		autoSlots: plan.AutoSlots}
	if _, err := rand.Read(audit.key[:]); err != nil {
		return false
	}
	if !e.ackDiagnostic.CompareAndSwap(nil, audit) {
		return false
	}
	filename := "native-ack-window-" + strconv.FormatInt(plan.StartUnixMS, 10) + ".json"
	window := &localACKWindow{controller: c, edge: e, audit: audit, destination: filepath.Join(directory, filename)}
	c.active = window
	c.peer = peer
	c.windows++
	c.lastStartMS = plan.StartUnixMS
	c.lastEndMS = plan.StartUnixMS + plan.DurationMS
	time.AfterFunc(time.Until(audit.until), func() { window.finish(true) })
	return true
}

func (c *localACKController) stop() {
	c.mu.Lock()
	c.closed = true
	window := c.active
	c.mu.Unlock()
	if window != nil {
		window.finish(false)
	}
}

func (w *localACKWindow) finish(complete bool) {
	w.once.Do(func() {
		defer func() {
			w.controller.mu.Lock()
			w.controller.active = nil
			w.controller.mu.Unlock()
		}()
		w.edge.ackDiagnostic.CompareAndSwap(w.audit, nil)
		report := localACKWindowReport{StartUnixMS: w.audit.start.UnixMilli(),
			DurationMS: w.audit.until.Sub(w.audit.start).Milliseconds(), Complete: complete,
			LocalIO: w.audit.finish()}
		w.audit.mu.Lock()
		report.Selection = w.audit.selection
		w.audit.selection = nil
		report.SelectionOverflow = w.audit.selectionOverflow
		report.StateRPC = w.audit.stateRPC
		w.audit.stateRPC = nil
		report.StateRPCOverflow = w.audit.stateRPCOverflow
		report.ViewInvalidatedMS = w.audit.viewInvalidatedMS
		w.audit.mu.Unlock()
		// Publish a complete file without replacing any previous scratch result.
		temp, err := os.CreateTemp(filepath.Dir(w.destination), ".native-ack-window-")
		if err != nil {
			return
		}
		defer os.Remove(temp.Name())
		encodeErr := json.NewEncoder(temp).Encode(report)
		closeErr := temp.Close()
		if encodeErr == nil && closeErr == nil {
			_ = os.Link(temp.Name(), w.destination)
		}
	})
}
