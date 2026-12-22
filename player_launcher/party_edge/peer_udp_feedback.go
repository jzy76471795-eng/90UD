package main

import (
	partypayload "90us.local/direct-party-payload"
	"errors"
	"io"
	"net"
	"time"
)

const (
	udpFeedbackQueueAge   = 100 * time.Millisecond
	udpFeedbackWriteLimit = 12 * time.Millisecond
)

// Optional cache feedback must never evict gameplay, cross a handoff or
// prolong a stalled write. Recheck the lease after acquiring the read lock.
func (e *edgeClient) sendUDPFeedback(socket net.Conn, r partyWireRoute, codec *partypayload.Pair, tx *udpReferenceTX, fb udpRefFeedback, ack udpAckRequest) error {
	e.mu.RLock()
	defer e.mu.RUnlock()
	now := time.Now()
	if !r.peerUDPReference || r.mode != partyWireDirectUDP || r.node == nil || ack.queued.After(now) || now.Sub(ack.queued) >= udpFeedbackQueueAge || len(r.out) != 0 {
		fb.skip(ack.udpRefID)
		return nil
	}
	peer := r.node.Route
	n := e.nodes[peer.Member]
	if !r.matchesLocked(e, n, now) || n.handoff != nil || n.cutGate != nil || !e.permitsLocked(Header{Kind: 1, Source: e.cfg.Grant.Member, Target: peer.Member, Scope: peer.Scope, Epoch: peer.Epoch}) {
		fb.skip(ack.udpRefID)
		return nil
	}
	return tx.write(codec, r.revision, ack.encode(udpHaveToken, r.revision), true, fb, func(frames [][]byte) error {
		if len(frames) != 1 {
			return errWire
		}
		sent, err := writeUDPFeedbackResult(socket, now.Add(udpFeedbackWriteLimit), frames[0])
		if sent && e.localMedia != nil {
			e.localMedia.transport(r, true, peerTraffic{bytes: len(frames[0]), frames: 1, feedback: true})
		}
		return err
	})
}

// One feedback datagram. A missed acknowledgement only disables this
// optimization; unlike a failed native write, it need not end the route.
// A failure to reset the shared socket deadline is always terminal.
func writeUDPFeedback(socket net.Conn, deadline time.Time, p []byte) error {
	_, err := writeUDPFeedbackResult(socket, deadline, p)
	return err
}
func writeUDPFeedbackResult(socket net.Conn, deadline time.Time, p []byte) (bool, error) {
	if !deadline.After(time.Now()) {
		return false, nil
	}
	if err := socket.SetWriteDeadline(deadline); err != nil {
		return false, err
	}
	n, err := socket.Write(p)
	if clearErr := socket.SetWriteDeadline(time.Time{}); clearErr != nil {
		return err == nil && n == len(p), clearErr
	}
	if err != nil {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return false, nil
		}
		return false, err
	}
	if n != len(p) {
		return false, io.ErrShortWrite
	}
	return true, nil
}
