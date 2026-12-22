package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

type gameNativeRecord struct {
	kind         byte
	seq          uint32
	part         byte
	parts        byte
	full, offset int
	bytes        int
	body         []byte
}

func scanNativeRecords(data []byte) ([]gameNativeRecord, bool) {
	if len(data) == 0 {
		return nil, false
	}
	records := make([]gameNativeRecord, 0, 4)
	for len(data) != 0 {
		r := gameNativeRecord{kind: data[0]}
		switch r.kind {
		case nativeAck:
			if len(data) < 8 || data[1] > 9 {
				return nil, false
			}
			r.bytes = 8 + int(data[6])/8
		case nativeReliable, nativeDirect:
			if len(data) < 9 || data[7] > 9 {
				return nil, false
			}
			bodySize := int(binary.LittleEndian.Uint16(data[5:7]))
			if bodySize == 0 || bodySize > len(data)-9 {
				return nil, false
			}
			r.seq = binary.LittleEndian.Uint32(data[1:5])
			r.bytes = 9 + bodySize
			r.body = data[9:r.bytes]
		case nativeFragment:
			if len(data) < 15 || data[7] > 9 || data[9] == 0 || data[10] >= data[9] {
				return nil, false
			}
			full := int(binary.LittleEndian.Uint16(data[5:7]))
			off := int(binary.LittleEndian.Uint16(data[11:13]))
			part := int(binary.LittleEndian.Uint16(data[13:15]))
			if part == 0 || part > len(data)-15 || off+part > full {
				return nil, false
			}
			r.seq = binary.LittleEndian.Uint32(data[1:5])
			r.part = data[10]
			r.parts = data[9]
			r.full = full
			r.offset = off
			r.bytes = 15 + part
			r.body = data[11:r.bytes]
		default:
			return nil, false
		}
		if r.bytes > len(data) {
			return nil, false
		}
		records = append(records, r)
		data = data[r.bytes:]
	}
	return records, true
}

type nativeRecordRoute struct {
	source, target uint32
	scope, epoch   uint64
	kind           byte
}
type sequenceObservationKey struct {
	route nativeRecordRoute
	seq   uint32
	part  byte
}
type bodyObservationKey struct {
	route  nativeRecordRoute
	digest [sha256.Size]byte
}
type recordObservation struct {
	at     time.Time
	digest [sha256.Size]byte
}
type lastNewBody struct {
	at  time.Time
	seq uint32
}
type applicationBodyKey struct {
	route  nativeRecordRoute
	opcode uint16
	flag   byte
	digest [sha256.Size]byte
}

type nativeRecordRepeatStats struct {
	applicationPayloads map[applicationBodyKey]lastNewBody
	fragments           map[sequenceObservationKey]*nativePartialApplication
	repeatsBySequence   map[sequenceObservationKey]recordObservation
	latestBodies        map[bodyObservationKey]lastNewBody
	applicationBodies   map[bodyObservationKey]lastNewBody
	first, latest       time.Time
	totals              map[string]uint64
}

const nativeRecordRepeatWindow = 30 * time.Second
const nativeRecordRepeatCapacity = 16384

func (a *nativeRecordRepeatStats) observe(p Packet) {
	if a.totals == nil {
		a.totals = map[string]uint64{}
		a.repeatsBySequence = map[sequenceObservationKey]recordObservation{}
		a.latestBodies = map[bodyObservationKey]lastNewBody{}
		a.fragments = map[sequenceObservationKey]*nativePartialApplication{}
		a.applicationBodies = map[bodyObservationKey]lastNewBody{}
		a.applicationPayloads = map[applicationBodyKey]lastNewBody{}
		a.first = p.At
	}
	a.latest = p.At
	label := "record_small_"
	if len(p.Data) > 256 {
		label = "record_large_"
	}
	a.totals[label+"datagrams"]++
	a.totals[label+"all_bytes"] += uint64(len(p.Data))
	records, ok := scanNativeRecords(p.Data)
	if !ok {
		a.totals[label+"unparsed_bytes"] += uint64(len(p.Data))
		return
	}
	for _, r := range records {
		switch r.kind {
		case nativeAck:
			a.totals[label+"ack_bytes"] += uint64(r.bytes)
			continue
		case nativeReliable:
			a.totals[label+"reliable_bytes"] += uint64(r.bytes)
			if n, ok := nativeChildren(r.body); ok {
				a.totals[label+"reliable_scanned_children"] += n
				a.totals[label+"reliable_valid_childlist_bytes"] += uint64(len(r.body))
			}
		case nativeDirect:
			a.totals[label+"direct_bytes"] += uint64(r.bytes)
		case nativeFragment:
			a.totals[label+"fragment_bytes"] += uint64(r.bytes)
		}
		if len(a.repeatsBySequence) >= nativeRecordRepeatCapacity || len(a.latestBodies) >= nativeRecordRepeatCapacity {
			cutoff := p.At.Add(-nativeRecordRepeatWindow)
			for k, v := range a.repeatsBySequence {
				if v.at.Before(cutoff) {
					delete(a.repeatsBySequence, k)
				}
			}
			for k, v := range a.latestBodies {
				if v.at.Before(cutoff) {
					delete(a.latestBodies, k)
				}
			}
			if len(a.repeatsBySequence) >= nativeRecordRepeatCapacity || len(a.latestBodies) >= nativeRecordRepeatCapacity {
				clear(a.repeatsBySequence)
				clear(a.latestBodies)
				a.totals["record_window_capacity_reset"]++
			}
		}
		route := nativeRecordRoute{p.H.Source, p.H.Target, p.H.Scope, p.H.Epoch, r.kind}
		seq := sequenceObservationKey{route, r.seq, r.part}
		hash := sha256.Sum256(r.body)
		bytesNow := uint64(r.bytes)
		if prev, seen := a.repeatsBySequence[seq]; seen && p.At.Sub(prev.at) <= nativeRecordRepeatWindow {
			if prev.digest == hash {
				a.totals[label+"same_sequence_same_body_bytes"] += bytesNow
				if r.kind == nativeReliable || r.kind == nativeFragment {
					a.totals[label+"same_reliable_sequence_same_body_bytes"] += bytesNow
				}
			} else {
				a.totals[label+"same_sequence_changed_body_bytes"] += bytesNow
			}
			a.repeatsBySequence[seq] = recordObservation{p.At, hash}
			continue
		}
		if r.kind == nativeReliable {
			a.observeReliableApplicationChildren(label, route, r, p.At)
		}
		a.repeatsBySequence[seq] = recordObservation{p.At, hash}
		if r.kind == nativeDirect {
			a.observeApplicationChild(label, route, r.seq, r.body, p.At)
		}
		if r.kind == nativeFragment {
			a.totals[label+"new_fragment_bytes"] += bytesNow
			a.observeFragmentApplication(label, route, r, p.At)
			continue // Equal fragment slices do not establish equality of complete messages.
		}
		bkey := bodyObservationKey{route, hash}
		if prev, seen := a.latestBodies[bkey]; seen && prev.seq != r.seq && p.At.Sub(prev.at) <= nativeRecordRepeatWindow {
			a.totals[label+"new_sequence_same_body_bytes"] += bytesNow
			if p.At.Sub(prev.at) <= 250*time.Millisecond {
				a.totals[label+"new_sequence_same_body_under_250ms_bytes"] += bytesNow
			}
		} else {
			a.totals[label+"first_body_occurrence_bytes"] += bytesNow
		}
		a.latestBodies[bkey] = lastNewBody{p.At, r.seq}
	}
}

func applicationChildRecords(data []byte) ([][]byte, bool) {
	children := make([][]byte, 0, 4)
	for len(data) != 0 {
		if len(data) < 2 {
			return nil, false
		}
		n := int(binary.LittleEndian.Uint16(data[0:2]))
		if n < 3 || n > len(data)-2 {
			return nil, false
		}
		children = append(children, data[2:2+n])
		data = data[2+n:]
	}
	return children, len(children) != 0
}

func (a *nativeRecordRepeatStats) observeReliableApplicationChildren(label string, route nativeRecordRoute, r gameNativeRecord, now time.Time) {
	children, ok := applicationChildRecords(r.body)
	if !ok {
		return
	}
	for _, child := range children {
		a.observeApplicationChild(label, route, r.seq, child, now)
	}
}

func (a *nativeRecordRepeatStats) observeApplicationChild(label string, route nativeRecordRoute, seq uint32, child []byte, now time.Time) {
	if len(child) < 7 {
		a.totals[label+"application_header_invalid_bytes"] += uint64(len(child))
		return
	}
	if len(a.applicationBodies) >= nativeRecordRepeatCapacity {
		cutoff := now.Add(-nativeRecordRepeatWindow)
		for key, value := range a.applicationBodies {
			if value.at.Before(cutoff) {
				delete(a.applicationBodies, key)
			}
		}
		if len(a.applicationBodies) >= nativeRecordRepeatCapacity {
			clear(a.applicationBodies)
			a.totals["application_window_capacity_reset"]++
		}
	}
	code := binary.LittleEndian.Uint16(child[1:3])
	opcodeLabel := fmt.Sprintf("%sapp_%04x_", label, code)
	if len(a.totals) > 2048 {
		if _, include := a.totals[opcodeLabel+"records"]; !include {
			opcodeLabel = label + "app_other_"
		}
	}
	bytes := uint64(len(child))
	a.totals[opcodeLabel+"records"]++
	a.totals[opcodeLabel+"bytes"] += bytes
	a.totals[label+"application_child_bytes"] += bytes
	key := bodyObservationKey{route, sha256.Sum256(child)}
	if previous, seen := a.applicationBodies[key]; seen && previous.seq != seq && now.Sub(previous.at) <= nativeRecordRepeatWindow {
		a.totals[opcodeLabel+"identical_in_new_sequence_bytes"] += bytes
		a.totals[label+"application_child_identical_in_new_sequence_bytes"] += bytes
	}
	a.applicationBodies[key] = lastNewBody{now, seq}
	if len(a.applicationPayloads) >= nativeRecordRepeatCapacity {
		cutoff := now.Add(-nativeRecordRepeatWindow)
		for k, value := range a.applicationPayloads {
			if value.at.Before(cutoff) {
				delete(a.applicationPayloads, k)
			}
		}
		if len(a.applicationPayloads) >= nativeRecordRepeatCapacity {
			clear(a.applicationPayloads)
			a.totals["application_payload_window_capacity_reset"]++
		}
	}
	payload := child[7:]
	a.totals[opcodeLabel+"payload_bytes"] += uint64(len(payload))
	a.totals[label+"application_body_payload_bytes"] += uint64(len(payload))
	payloadKey := applicationBodyKey{route, code, child[0], sha256.Sum256(payload)}
	if previous, seen := a.applicationPayloads[payloadKey]; seen && previous.seq != seq && now.Sub(previous.at) <= nativeRecordRepeatWindow {
		a.totals[opcodeLabel+"identical_payload_new_sequence_bytes"] += uint64(len(payload))
		a.totals[label+"application_identical_payload_new_sequence_bytes"] += uint64(len(payload))
	}
	a.applicationPayloads[payloadKey] = lastNewBody{now, seq}
}

type nativePartialApplication struct {
	at      time.Time
	full    int
	label   string
	parts   [][]byte
	offsets []int
}

func (a *nativeRecordRepeatStats) observeFragmentApplication(label string, route nativeRecordRoute, r gameNativeRecord, now time.Time) {
	if len(a.fragments) >= 128 {
		for key, f := range a.fragments {
			if now.Sub(f.at) > nativeRecordRepeatWindow {
				delete(a.fragments, key)
			}
		}
		if len(a.fragments) >= 128 {
			clear(a.fragments)
			a.totals["fragment_window_capacity_reset"]++
		}
	}
	key := sequenceObservationKey{route: route, seq: r.seq}
	f := a.fragments[key]
	if f == nil || now.Sub(f.at) > nativeRecordRepeatWindow || f.full != r.full || len(f.parts) != int(r.parts) {
		f = &nativePartialApplication{at: now, full: r.full, label: label, parts: make([][]byte, r.parts), offsets: make([]int, r.parts)}
		a.fragments[key] = f
	}
	if label == "record_large_" {
		f.label = label
	}
	f.parts[r.part] = append([]byte(nil), r.body[4:]...)
	f.offsets[r.part] = r.offset
	covered := 0
	for n, part := range f.parts {
		if part == nil {
			return
		}
		if f.offsets[n] != covered {
			delete(a.fragments, key)
			return
		}
		covered += len(part)
	}
	delete(a.fragments, key)
	if covered != f.full {
		return
	}
	child := make([]byte, 0, covered)
	for _, part := range f.parts {
		child = append(child, part...)
	}
	a.totals[f.label+"application_complete_fragment_bytes"] += uint64(covered)
	a.observeApplicationChild(f.label, route, r.seq, child, now)
}

func replayNativeRecordAudit(input io.Reader, output io.Writer) error {
	var a nativeRecordRepeatStats
	scan := bufio.NewScanner(input)
	scan.Buffer(make([]byte, 1024), 160000)
	var observed int
	for scan.Scan() {
		var row struct {
			At             time.Time
			Source, Target uint32
			Body           string
		}
		if err := json.Unmarshal(scan.Bytes(), &row); err != nil {
			return fmt.Errorf("invalid event at row %d", observed+1)
		}
		body, err := hex.DecodeString(row.Body)
		if err != nil || row.Source == 0 || row.Target == 0 || row.Source == row.Target || row.At.IsZero() {
			return fmt.Errorf("invalid packet at row %d", observed+1)
		}
		if !a.latest.IsZero() && row.At.Before(a.latest) {
			return fmt.Errorf("nonchronological events at row %d", observed+1)
		}
		a.observe(Packet{H: Header{Source: row.Source, Target: row.Target, Scope: 1, Epoch: 1}, Data: body, At: row.At})
		observed++
	}
	if err := scan.Err(); err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(struct {
		Packets    int
		DurationMS int64
		Counts     map[string]uint64
	}{observed, a.latest.Sub(a.first).Milliseconds(), a.totals})
}
