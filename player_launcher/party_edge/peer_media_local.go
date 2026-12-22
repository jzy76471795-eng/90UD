package main

import (
	"encoding/json"
	"hash/maphash"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Local opt-in only. The key is a distinct non-zero-sized allocation for
// each edgeRoute. It holds no reference to that route or its credentials.
type peerMediaLink struct {
	waiters atomic.Pointer[b5Waiters]
	marker  byte
	id      uint64
}
type qaState struct {
	Link, Curve, Room, Team uint64
	Mask                    uint16
}
type qaSpan struct {
	State        qaState
	First, Last  int32
	Phase        uint8
	Bytes, Count uint64
}

func (d *mediaDirection) qaSample(ms int32, phase uint8, size int, state qaState) {
	runs := d.counts.QARuns
	if len(runs) > 0 {
		tail := &runs[len(runs)-1]
		if tail.State == state && tail.Phase == phase && ms >= tail.Last {
			tail.Last = ms
			tail.Bytes += uint64(size)
			tail.Count++
			return
		}
	}
	if len(runs) >= 256 {
		d.counts.QAMissed += uint64(size)
		return
	}
	d.counts.QARuns = append(runs, qaSpan{state, ms, ms, phase, uint64(size), 1})
}

// All aliases are per worker counters. Caller holds the edge lock. No native identifiers or payload.
func (e *edgeClient) qaRead(n *edgeRoute, now time.Time) qaState {
	if e.localMedia == nil || n == nil || n.mediaLink == nil {
		return qaState{}
	}
	s := qaState{Link: n.mediaLink.id, Curve: n.qaCurve, Team: n.qaTeam, Room: n.qaRoom}
	r := n.partyWire
	for i, ok := range []bool{e.cfg.peerOnly, r.peerMedia, r.peerCompact, r.peerReference, r.peerUDPReference, e.ackBatch, e.fightPair, n.ackWindow != nil && n.ackWindow.live(r, now), n.ackWindow != nil && n.ackWindow.allowsFight(r, now), n.roomV2 != nil} {
		if ok {
			s.Mask |= 1 << i
		}
	}
	return s
}
func (e *edgeClient) qaInstall(n *edgeRoute, decision partyWireRoute) {
	if e.localMedia == nil || n.mediaLink == nil {
		return
	}
	n.mediaLink.b5Install(n.partyWire, decision)
	if n.mediaLink.id == 0 {
		e.qaNext++
		n.mediaLink.id = e.qaNext
	}
	if n.partyWire.revision != decision.revision {
		n.qaCurve++
	}
	if n.qaTeam == 0 || n.qaLastTeam != n.Route.Epoch {
		n.qaLastTeam = n.Route.Epoch
		n.qaTeam++
	}
}

const (
	peerMediaDuration = 30 * time.Second
	peerMediaWindows  = 4
	peerMediaMaxLinks = 12
	peerMediaLargeMin = 512
)

type peerMediaCounts struct {
	QARuns      []qaSpan
	QAMissed    uint64
	Sync        syncCountsS         `json:"native_sync_observations"`
	Encoded     peerEncodedCounts   `json:"transport"`
	Seconds     map[int]*peerSecond `json:"seconds,omitempty"`
	Datagrams   uint64              `json:"datagrams"`
	Bytes       uint64              `json:"bytes"`
	Exact8      uint64              `json:"exact_8_count"`
	Small       uint64              `json:"at_most_64_count"`
	SmallBytes  uint64              `json:"at_most_64_bytes"`
	Large       uint64              `json:"at_least_512_count"`
	LargeBytes  uint64              `json:"at_least_512_bytes"`
	Exact8192   uint64              `json:"exact_8192_count"`
	Repeated    uint64              `json:"large_repeat_count"`
	RepeatBytes uint64              `json:"large_repeat_bytes"`
	Peak        uint64              `json:"max_bytes_in_one_second_bin"`
}
type peerMediaReportPair struct {
	Slot                         int `json:"window_slot"`
	UDPOut, UDPIn, WSSOut, WSSIn peerMediaCounts
}

// Local aggregate first failed check. No sequence numbers or contents.
const (
	gateOff = iota
	gateSource
	gateAlone
	gateShape
	gateLease
	gateEmpty
	gateTimingOrRoute
	gateNotNeighbours
	gateWriteFailed
	gatePaired
	gateCount
)

type fightGateV struct {
	Off           uint64
	Source        uint64
	Alone         uint64
	Shape         uint64
	Lease         uint64
	Empty         uint64
	TimingOrRoute uint64
	NotNeighbours uint64
	WriteFailed   uint64
	Paired        uint64
}

func (a *peerMediaAudit) countGateV(i int) {
	if a != nil {
		if a.firstGateMS[i].Load() == 0 {
			a.firstGateMS[i].CompareAndSwap(0, time.Now().UnixMilli())
		}
		a.gates[i].Add(1)
	}
}
func (a *peerMediaAudit) takeGatesV() fightGateV {
	return fightGateV{
		Off:           a.gates[gateOff].Swap(0),
		Source:        a.gates[gateSource].Swap(0),
		Alone:         a.gates[gateAlone].Swap(0),
		Shape:         a.gates[gateShape].Swap(0),
		Lease:         a.gates[gateLease].Swap(0),
		Empty:         a.gates[gateEmpty].Swap(0),
		TimingOrRoute: a.gates[gateTimingOrRoute].Swap(0),
		NotNeighbours: a.gates[gateNotNeighbours].Swap(0),
		WriteFailed:   a.gates[gateWriteFailed].Swap(0),
		Paired:        a.gates[gatePaired].Swap(0),
	}
}

// Lifetime first observation per branch, not the time of the most recent frame.
func (a *peerMediaAudit) firstGateTimes() (r [gateCount]int64) {
	for i := range r {
		r[i] = a.firstGateMS[i].Load()
	}
	return
}

type peerMediaReport struct {
	Deferred        uint64                       `json:"contended_deferred,omitempty"`
	MissedNative    uint64                       `json:"contended_native_events,omitempty"`
	MissedTransport uint64                       `json:"contended_transport_events,omitempty"`
	BundleB5        map[string]map[string]uint64 `json:"bundle_reasons,omitempty"`
	FirstGate       [gateCount]int64             `json:"first_gate_ms"`
	WindowIndex     int                          `json:"worker_window"`

	Gates         fightGateV            `json:"udp_fight_gate_v"`
	StartMS       int64                 `json:"started_unix_ms"`
	TransportRule string                `json:"transport_rule"`
	ExtraFrames   uint64                `json:"unattributed_transport_events"`
	WindowMS      int64                 `json:"window_ms"`
	Complete      bool                  `json:"complete"`
	Scope         string                `json:"scope"`
	RepeatRule    string                `json:"large_repeat_rule"`
	Overflow      uint64                `json:"unattributed_datagrams"`
	Pairs         []peerMediaReportPair `json:"pairs"`
}
type mediaSample struct {
	hash uint64
	ms   int32
	size int
}
type mediaDirection struct {
	counts     peerMediaCounts
	current    uint64
	bucket     int
	next       int
	recent     [32]mediaSample
	medium     [32]mediaSample
	mediumNext int
}

func (d *mediaDirection) add(ms int32, data []byte, seed maphash.Seed) {
	n := uint64(len(data))
	c := &d.counts
	c.Sync.observe(data)
	c.Datagrams++
	c.Bytes += n
	if bucket := int(ms / 1000); bucket != d.bucket {
		d.bucket = bucket
		d.current = 0
	}
	d.current += n
	c.Peak = max(c.Peak, d.current)
	if n == 8 {
		c.Exact8++
	}
	if n <= 64 {
		c.Small++
		c.SmallBytes += n
	}
	if n == 8192 {
		c.Exact8192++
	}
	if n < peerMediaLargeMin {
		return
	}
	c.Large++
	c.LargeBytes += n
	// A process-local keyed fingerprint is only a duplicate estimate.
	// No payload or fingerprint is written to the report or used in routing.
	h := maphash.Bytes(seed, data)
	for i := range d.recent {
		row := &d.recent[i]
		if row.size == len(data) && row.hash == h && ms >= row.ms && ms-row.ms <= 2000 {
			c.Repeated++
			c.RepeatBytes += n
			break
		}
	}
	d.recent[d.next] = mediaSample{h, ms, len(data)}
	d.next = (d.next + 1) % len(d.recent)
}

type mediaLane struct {
	key  *peerMediaLink
	dirs [4]mediaDirection
}
type peerMediaAudit struct {
	lostNative, lostTransport atomic.Uint64
	queueMu                   sync.RWMutex
	backlog                   atomic.Pointer[chan b5Metric]
	deferred                  atomic.Uint64
	stopped                   bool
	bundleB5                  b5Audit
	firstGateMS               [gateCount]atomic.Int64
	gates                     [gateCount]atomic.Uint64
	mu                        sync.Mutex
	dir                       string
	start                     time.Time
	timer                     *time.Timer
	seed                      maphash.Seed
	windows                   int
	lanes                     []mediaLane
	overflow                  uint64
	extraFrames               uint64
	closed                    bool
	writes                    sync.WaitGroup
}

// Save no route or credentials. A temporary copy protects native input
// from caller reuse. Only the local opt-in audit allocates this bounded FIFO.
type b5Metric struct {
	key     *peerMediaLink
	mode    partyWireMode
	out     bool
	body    []byte
	phase   uint8
	age     time.Duration
	state   qaState
	traffic peerTraffic
}

func (a *peerMediaAudit) buffered() chan b5Metric {
	if p := a.backlog.Load(); p != nil {
		return *p
	}
	return nil
}
func (a *peerMediaAudit) lockSample() bool {
	return len(a.buffered()) == 0 && a.mu.TryLock()
}
func (a *peerMediaAudit) deferSample(m b5Metric) bool {
	if !a.queueMu.TryRLock() {
		return false
	}
	defer a.queueMu.RUnlock()
	if a.stopped {
		return false
	}
	q := a.buffered()
	if q == nil {
		c := make(chan b5Metric, 32)
		if a.backlog.CompareAndSwap(nil, &c) {
			q = c
		} else {
			q = a.buffered()
		}
	}
	if len(q) == cap(q) {
		return false
	}
	if m.body != nil {
		m.body = append([]byte(nil), m.body...)
	}
	select {
	case q <- m:
		a.deferred.Add(1)
		// One consumer per queued item. Consume in channel order under the
		// audit lock. Neither the sender nor the receiver waits for this lock.
		go func() { a.mu.Lock(); defer a.mu.Unlock(); a.flushOneLocked() }()
		return true
	default:
		return false
	}
}
func (a *peerMediaAudit) flushOneLocked() {
	select {
	case m := <-a.buffered():
		if m.body != nil {
			a.nativeLocked(m.key, m.mode, m.out, m.body, m.phase, m.age, m.state)
			clear(m.body)
		} else {
			a.transportLocked(m.key, m.mode, m.out, m.traffic)
		}
	default:
	}
}
func openPeerMedia(readyPath string) *peerMediaAudit {
	if os.Getenv("NINETYUS_PEER_DIAGNOSTIC") != "1" || !filepath.IsAbs(readyPath) || !strings.EqualFold(filepath.Base(readyPath), "party-relay-ready.json") {
		return nil
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(readyPath))
	if err != nil {
		return nil
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil || !strings.EqualFold(dir, tmp) {
		return nil
	}
	return &peerMediaAudit{dir: dir, lanes: make([]mediaLane, 0, peerMediaMaxLinks)}
}
func (a *peerMediaAudit) observe(k *peerMediaLink, mode partyWireMode, out bool, body []byte) {
	a.observeNative(k, mode, out, body, 0, 0)
}
func (a *peerMediaAudit) observeNative(k *peerMediaLink, mode partyWireMode, out bool, body []byte, phase uint8, age time.Duration) {
	a.qaNative(k, mode, out, body, phase, age, qaState{})
}
func (a *peerMediaAudit) qaNative(k *peerMediaLink, mode partyWireMode, out bool, body []byte, phase uint8, age time.Duration, state qaState) {
	if a == nil || k == nil || len(body) == 0 || len(body) > maxNative || (mode != partyWireDirectUDP && mode != partyWireDirectWSS) {
		return
	}
	if !a.lockSample() {
		if !a.deferSample(b5Metric{key: k, mode: mode, out: out, body: body, phase: phase, age: age, state: state}) {
			a.lostNative.Add(1)
		}
		return
	}
	defer a.mu.Unlock()
	a.nativeLocked(k, mode, out, body, phase, age, state)
}
func (a *peerMediaAudit) nativeLocked(k *peerMediaLink, mode partyWireMode, out bool, body []byte, phase uint8, age time.Duration, state qaState) {
	d, ms := a.directionLocked(k, mode, out, true)
	if d == nil {
		return
	}
	if state.Link != 0 {
		d.qaSample(ms, phase, len(body), state)
	}
	old := d.counts.Repeated
	d.add(ms, body, a.seed)
	b := d.second(ms)
	b.NativeBytes += uint64(len(body))
	b.NativeCount++
	if len(body) > 256 {
		b.Over256Bytes += uint64(len(body))
		b.Over256Count++
		repeated := d.counts.Repeated > old
		if len(body) < peerMediaLargeMin {
			h := maphash.Bytes(a.seed, body)
			for _, candidate := range d.medium {
				if candidate.size == len(body) && candidate.hash == h && ms >= candidate.ms && ms-candidate.ms <= 2000 {
					repeated = true
					break
				}
			}
			d.medium[d.mediumNext] = mediaSample{h, ms, len(body)}
			d.mediumNext = (d.mediumNext + 1) % len(d.medium)
		}
		if repeated {
			b.Over256Repeats++
			b.Over256RepeatBytes += uint64(len(body))
		}
	}
	if len(body) == 8 {
		b.Tiny++
	}
	// Keep the same validated native record boundaries as the optional
	// reliability audit. A standalone ACK is only an I/O observation.
	if standaloneNativeACK(body) {
		b.StandaloneACK++
		if out && age > 0 {
			b.MaxACKQueueUS = max(b.MaxACKQueueUS, age.Microseconds())
		}
	}
	if len(body) >= peerMediaLargeMin {
		b.Large++
		b.Repeated += d.counts.Repeated - old
	}
	if out && age > 0 {
		b.MaxQueueUS = max(b.MaxQueueUS, age.Microseconds())
		d.counts.Encoded.MaxHeadUS = max(d.counts.Encoded.MaxHeadUS, age.Microseconds())
	}
	b.Permissions[phase] += uint64(len(body))
}
func (a *peerMediaAudit) directionLocked(k *peerMediaLink, mode partyWireMode, out, native bool) (*mediaDirection, int32) {
	if a.closed {
		return nil, 0
	}
	now := time.Now()
	if !a.start.IsZero() && now.Sub(a.start) >= peerMediaDuration {
		a.finishLocked(now)
	}
	limit := peerMediaWindows
	if a.windows >= limit {
		return nil, 0
	}
	if a.start.IsZero() {
		a.start = now
		a.seed = maphash.MakeSeed()
		a.timer = time.AfterFunc(peerMediaDuration, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.start == now {
				a.finishLocked(time.Now())
			}
		})
	}
	slot := 0
	for slot < len(a.lanes) && a.lanes[slot].key != k {
		slot++
	}
	if slot == len(a.lanes) {
		if len(a.lanes) >= peerMediaMaxLinks {
			if native {
				a.overflow++
			} else {
				a.extraFrames++
			}
			return nil, 0
		}
		a.lanes = append(a.lanes, mediaLane{key: k})
	}
	direction := 0
	if mode == partyWireDirectWSS {
		direction += 2
	}
	if !out {
		direction++
	}
	return &a.lanes[slot].dirs[direction], int32(now.Sub(a.start).Milliseconds())
}
func (a *peerMediaAudit) finishLocked(now time.Time) {
	if a.start.IsZero() {
		return
	}
	elapsed := min(now.Sub(a.start), peerMediaDuration)
	r := peerMediaReport{Deferred: a.deferred.Swap(0), MissedNative: a.lostNative.Swap(0), MissedTransport: a.lostTransport.Swap(0), BundleB5: a.takeB5(), FirstGate: a.firstGateTimes(), WindowIndex: a.windows + 1, Gates: a.takeGatesV(), WindowMS: elapsed.Milliseconds(), Complete: elapsed == peerMediaDuration,
		StartMS: a.start.UnixMilli(), ExtraFrames: a.extraFrames,
		Scope:         "successful native payloads, local, 1 s bins from start. permission bytes: unknown, town, clear, combat. size 8 does not establish ACK consumption",
		TransportRule: "UDP authenticated datagrams incl optional feedback. WSS application messages only. Excludes proof, handoff, IP, TCP, WebSocket and TLS overhead. Transport includes full UDP writes before failures. Prefix counters are a subset. Native successes, queue offers and observed writer ages are separate. Contention counters mark incomplete samples.",
		RepeatRule:    "estimated identical payload within 2 s and 32 entries per size band (257-511, >=512 B), same link, direction and transport", Overflow: a.overflow}
	for i := range a.lanes {
		d := &a.lanes[i].dirs
		u := a.lanes[i].key.b5Pending(partyWireDirectUDP)
		s := a.lanes[i].key.b5Pending(partyWireDirectWSS)
		d[0].counts.Encoded.Waiting = &u
		d[2].counts.Encoded.Waiting = &s
		r.Pairs = append(r.Pairs, peerMediaReportPair{i + 1, d[0].counts, d[1].counts, d[2].counts, d[3].counts})
	}
	a.timer.Stop()
	a.timer = nil
	clear(a.lanes)
	a.lanes = a.lanes[:0]
	a.start = time.Time{}
	a.seed = maphash.Seed{}
	a.overflow = 0
	a.extraFrames = 0
	a.windows++
	a.writes.Add(1)
	go func() { defer a.writes.Done(); r.write(a.dir) }()
}
func (a *peerMediaAudit) close() {
	if a == nil {
		return
	}
	a.queueMu.Lock()
	a.stopped = true
	a.queueMu.Unlock()
	a.mu.Lock()
	for len(a.buffered()) > 0 {
		a.flushOneLocked()
	}
	a.closed = true
	a.finishLocked(time.Now())
	a.mu.Unlock()
	a.writes.Wait()
}
func (r peerMediaReport) write(directory string) {
	file, err := os.CreateTemp(directory, ".peer-media-*")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	encodeErr := json.NewEncoder(file).Encode(r)
	closeErr := file.Close()
	if encodeErr == nil && closeErr == nil {
		name := strings.TrimPrefix(filepath.Base(file.Name()), ".") + ".json"
		_ = os.Link(file.Name(), filepath.Join(directory, name))
	}
}
