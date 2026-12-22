package main

import (
	"flag"
	"net/http"
)

const signalNameHeader = "X-Relay-Direct-Keys"
const signalNameProfile = "steady-v1"

var signalNames = flag.Bool("compact-signal-names", false, "use short JSON keys for unchanged direct UDP replies when both sides agree")

func signalNameAgreed(h http.Header) bool {
	return len(h.Values(signalNameHeader)) == 1 && h.Get(signalNameHeader) == signalNameProfile
}

type steadyNames struct {
	Peer               uint32 `json:"p"`
	Scope              uint64 `json:"s"`
	Epoch              uint64 `json:"e"`
	Revision           uint64 `json:"r"`
	Mode               string `json:"d"`
	ValidForMS         int64  `json:"v"`
	MaterialsUnchanged bool   `json:"u"`
	Attempt            string `json:"a"`
	Receipt            string `json:"c,omitempty"`
	MediaBits          uint8  `json:"m,omitempty"`
	PairWire           string `json:"w,omitempty"`
	Chosen6            bool   `json:"i,omitempty"`
}
