package main

import "testing"

func TestCompactPilotStateRetainsOnlyCurrentInstalledKey(t *testing.T) {
	installed := pilotReply{Mode: "direct", Attempt: "attempt-a", Revision: 8, Key: "existing-key"}
	request := pilotRequest{Action: "probe", KnownAttempt: "attempt-a", Revision: 8}
	reply := pilotReply{Mode: "direct", Attempt: "attempt-a", Revision: 8, MaterialsUnchanged: true}
	if !samePilotActiveState(installed, reply, request) || !samePilotActiveState(installed, installed, pilotRequest{Action: "probe"}) {
		t.Fatal("current compact or legacy response was rejected")
	}
	stale := reply
	stale.Revision--
	wrongAttempt := reply
	wrongAttempt.Attempt = "attempt-b"
	wrongCarrier := reply
	wrongCarrier.Mode = "relay_udp"
	withUnexpectedKey := reply
	withUnexpectedKey.Key = "replaced-key"
	for _, invalid := range []pilotReply{stale, wrongAttempt, wrongCarrier, withUnexpectedKey} {
		if samePilotActiveState(installed, invalid, request) {
			t.Fatal("compact signal accepted credentials outside their installed attempt")
		}
	}
	if samePilotActiveState(installed, reply, pilotRequest{Action: "probe"}) {
		t.Fatal("unsolicited compact reply was accepted")
	}
}
