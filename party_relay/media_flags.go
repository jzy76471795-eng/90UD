package main

// Fold only the reply for this negotiated connection. No cache, no change
// to consent, validity, revision or the authority of any individual field.
func (r *directSignalReply) packMediaBits() {
	if r.PeerMedia != peerMediaProfile || r.Mode != "direct" && r.Mode != "direct_wss" {
		return
	}
	r.MediaBits = 1
	if r.PeerCompact {
		r.MediaBits |= 2
	}
	if r.PeerReference {
		r.MediaBits |= 4
	}
	if r.PeerUDPReference {
		r.MediaBits |= 8
	}
	if r.TrialQuality {
		r.MediaBits |= 16
	}
	if r.PeerBatch {
		r.MediaBits |= 32
	}
	r.PeerMedia = ""
	r.PeerCompact = false
	r.PeerReference = false
	r.PeerUDPReference = false
	r.TrialQuality = false
	r.PeerBatch = false
}
