//go:build !windows || !localackdiag

package main

import (
	"bufio"
	"encoding/json"
	"strings"
	"testing"
)

func TestOrdinaryParentExchangeCannotArmLocalDiagnostics(t *testing.T) {
	var request parentExchange
	withDiagnostic := "{\"sequence\":1,\"native_frame\":\"AA==\",\"local_native_ack\":{}}\n"
	if err := readPrivateLine(bufio.NewReader(strings.NewReader(withDiagnostic)), &request); err == nil {
		t.Fatal("ordinary launcher protocol unexpectedly accepts local diagnostic arming")
	}
	reply, err := json.Marshal(parentExchange{Sequence: 1, Frame: "AA=="})
	if err != nil || string(reply) != `{"sequence":1,"native_frame":"AA=="}` {
		t.Fatalf("ordinary parent reply shape changed: %s", reply)
	}
}
