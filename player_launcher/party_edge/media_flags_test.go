package main

import "testing"

func TestFlagsDecode(t *testing.T) {
	e := edgeClient{peerMedia: true, mediaBits: true, peerCompact: true, peerUDPReference: true, peerReference: true}
	e.cfg.peerOnly = true
	for _, mode := range []string{"direct", "direct_wss"} {
		for i := 1; i < 256; i++ {
			r := pilotReply{MediaBits: uint8(i), Mode: mode}
			want := i < 64 && i&1 != 0 && (i&12 == 0 || i&2 != 0) && ((mode == "direct" && i&20 == 0) || (mode == "direct_wss" && i&8 == 0))
			if (e.unpackMediaBits(&r) && e.validPeerMedia(r)) != want {
				t.Fatalf("flag %d for %s", i, mode)
			}
		}
	}
	if e.unpackMediaBits(&pilotReply{MediaBits: 1, PeerCompact: true}) {
		t.Fatal("ambiguous")
	}
	e.mediaBits = false
	if e.unpackMediaBits(&pilotReply{MediaBits: 1}) {
		t.Fatal("unnegotiated")
	}
}
