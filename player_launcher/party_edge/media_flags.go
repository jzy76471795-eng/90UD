package main

func (e *edgeClient) unpackMediaBits(r *pilotReply) bool {
	b := r.MediaBits
	if b == 0 {
		return true
	}
	if !e.mediaBits || b&1 == 0 || b&0xc0 != 0 || r.PeerMedia != "" || r.PeerCompact || r.PeerReference || r.PeerUDPReference || r.TrialQuality || r.PeerBatch {
		return false
	}
	if r.Mode != "direct_wss" && b&16 != 0 {
		return false
	}
	r.PeerMedia = peerMediaProfile
	r.PeerCompact = b&2 != 0
	r.PeerReference = b&4 != 0
	r.PeerUDPReference = b&8 != 0
	r.TrialQuality = b&16 != 0
	r.PeerBatch = b&32 != 0
	r.MediaBits = 0
	return true
}
