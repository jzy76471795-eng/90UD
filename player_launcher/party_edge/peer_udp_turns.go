package main

// Each committed pair has its own writer. The native FIFO and mandatory
// proof FIFO each get the next turn after servicing the other, if both
// have work. Optional cache feedback only uses an otherwise idle turn.
// No sleeps, extra buffering, cross-peer locks or native packet reordering.
type peerUDPTurns struct{ preferProof bool }

func (t peerUDPTurns) selectable(data <-chan Packet, proof <-chan [probeFrameSize]byte, optional <-chan udpAckRequest) (<-chan Packet, <-chan [probeFrameSize]byte, <-chan udpAckRequest) {
	// Only this goroutine reads these queues. When one is non-empty it
	// cannot lose the selected item between this check and the select.
	haveData, haveProof := len(data) > 0, len(proof) > 0
	if haveData || haveProof {
		optional = nil
	}
	if haveData && haveProof {
		if t.preferProof {
			data = nil
		} else {
			proof = nil
		}
	}
	return data, proof, optional
}
