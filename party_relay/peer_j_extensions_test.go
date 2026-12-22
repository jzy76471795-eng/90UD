package main

import "testing"

func TestOrderedFeatures(t *testing.T) {
	v := &service{peerOnly: true}
	for flags := 0; flags < 16; flags++ {
		a := &relaySession{peerOnly: true, peerMedia: true, peerCompact: true, peerReference: true, peerTrial: true}
		b := &relaySession{peerOnly: true, peerMedia: flags&1 != 0, peerCompact: flags&2 != 0, peerReference: flags&4 != 0, peerTrial: flags&8 != 0}
		for _, m := range []string{"direct", "direct_wss", "probing_wss", "installing_wss", "unavailable"} {
			r := directSignalReply{Mode: m, ValidForMS: 1000}
			v.advertisePeerMedia(&r, a, b, false)
			if r.PeerReference != (m == "direct_wss" && flags&7 == 7) || r.TrialQuality != (m == "direct_wss" && flags&9 == 9) {
				t.Fatal("incorrect negotiated codec or trial profile")
			}
		}
	}
}
