// Package partyice creates one bounded IPv4 ICE attempt for an authorized peer.
package partyice

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
)

const MaxCandidates = 8
const MaxSignalBytes = 4096

var ErrInvalidSignal = errors.New("invalid direct ICE signaling batch")
var ErrUnexpectedPeer = errors.New("direct ICE signaling does not match this authorized attempt")

// Candidate contains only information required for UDP ICE pairing.
// An srflx related address is intentionally omitted.
type Candidate struct {
	Endpoint   netip.AddrPort `json:"endpoint"`
	Reflexive  bool           `json:"reflexive"`
	Priority   uint32         `json:"priority"`
	Foundation string         `json:"foundation"`
}

// Signal must be exchanged through the application's authenticated signaling
// channel. ICE credentials are ephemeral secrets and belong only to this pair.
type Signal struct {
	Attempt    string      `json:"attempt"`
	From       uint32      `json:"from"`
	To         uint32      `json:"to"`
	Ufrag      string      `json:"ufrag"`
	Password   string      `json:"password"`
	Candidates []Candidate `json:"candidates"`
}

func token(s string, low, high int) bool {
	if len(s) < low || len(s) > high {
		return false
	}
	for _, char := range s {
		if !(char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' ||
			char >= '0' && char <= '9' || char == '+' || char == '/') {
			return false
		}
	}
	return true
}

// Validate checks the public wire schema. Connect separately verifies the
// attempt, authorized member IDs and permitted addresses.
func (s Signal) Validate() error {
	var attempt [16]byte
	decoded, err := hex.DecodeString(s.Attempt)
	if err != nil || len(decoded) != len(attempt) || hex.EncodeToString(decoded) != s.Attempt {
		return ErrInvalidSignal
	}
	copy(attempt[:], decoded)
	if attempt == ([16]byte{}) || s.From == 0 || s.To == 0 || s.From == s.To ||
		!token(s.Ufrag, 4, 256) || !token(s.Password, 22, 256) ||
		len(s.Candidates) == 0 || len(s.Candidates) > MaxCandidates {
		return ErrInvalidSignal
	}
	seen := make(map[netip.AddrPort]struct{}, len(s.Candidates))
	for _, c := range s.Candidates {
		ip := c.Endpoint.Addr()
		if !ip.Is4() || ip.IsUnspecified() || ip.IsMulticast() || c.Endpoint.Port() == 0 ||
			c.Priority == 0 || c.Priority > 0x7fffffff || !token(c.Foundation, 1, 32) {
			return ErrInvalidSignal
		}
		if _, dup := seen[c.Endpoint]; dup {
			return ErrInvalidSignal
		}
		seen[c.Endpoint] = struct{}{}
	}
	return nil
}

func DecodeSignal(reader io.Reader) (Signal, error) {
	var signal Signal
	raw, err := io.ReadAll(io.LimitReader(reader, MaxSignalBytes+1))
	if err != nil || len(raw) > MaxSignalBytes {
		return signal, ErrInvalidSignal
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&signal) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF || signal.Validate() != nil {
		return Signal{}, ErrInvalidSignal
	}
	return signal, nil
}
