package main

import "testing"

func TestFlagsEncoding(t *testing.T) {
	for _, tc := range []struct {
		mode string
		bits uint8
	}{{"direct", 43}, {"direct_wss", 55}} {
		r := directSignalReply{Mode: tc.mode, Revision: 7, ValidForMS: 1500}
		v := &service{peerOnly: true}
		a := &relaySession{peerOnly: true, peerMedia: true, peerCompact: true, peerReference: true, peerUDPReference: true, peerTrial: true}
		v.advertisePeerMedia(&r, a, a, true)
		r.packMediaBits()
		if r.MediaBits != tc.bits || r.PeerMedia != "" || r.PeerBatch || r.PeerCompact || r.PeerUDPReference || r.PeerReference || r.TrialQuality || r.ValidForMS != 1500 || r.Revision != 7 {
			t.Fatal("wrong flags")
		}
	}
}
