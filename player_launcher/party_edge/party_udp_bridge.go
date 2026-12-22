package main

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	partypayload "90us.local/direct-party-payload"
)

// runPartyUDP carries an already committed peer route over an ICE datagram
// connection. Both endpoints must have installed their receive path first.
func (e *edgeClient) runPartyUDP(ctx context.Context, socket net.Conn, decision partyWireRoute, out <-chan Packet, codec *partypayload.Pair, mtu int) error {
	return e.runPartyUDPControlled(ctx, socket, decision, out, codec, mtu, nil)
}

func (e *edgeClient) runPartyUDPControlled(ctx context.Context, socket net.Conn, decision partyWireRoute, out <-chan Packet, codec *partypayload.Pair, mtu int, consent *partyUDPConsent) error {
	if decision.mode != partyWireDirectUDP || decision.peerUDPReference && (!e.peerUDPReference || !e.cfg.peerOnly || !decision.peerCompact || !decision.peerMedia || decision.revision == 0) {
		return errors.New("invalid peer UDP carrier")
	}
	defer codec.Close()
	feedback := newUDPFeedback(decision)
	var tx udpReferenceTX
	readerResult := make(chan error, 1)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		readerResult <- e.readPartyUDP(socket, decision, codec, mtu, consent, feedback)
	}()
	defer func() {
		_ = socket.Close()
		<-readerDone
	}()
	var requests <-chan [probeFrameSize]byte
	if consent != nil {
		requests = consent.out
	}
	var q peerLookahead
	var turns peerUDPTurns
	for {
		data, proof, optional := turns.selectable(q.source(out), requests, feedback.send)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ack := <-optional:
			// Never delay a queued native packet or marker for optional feedback.
			if len(q.source(out)) != 0 || len(requests) != 0 {
				feedback.skip(ack.udpRefID)
				continue
			}
			if err := e.sendUDPFeedback(socket, decision, codec, &tx, feedback, ack); err != nil {
				return err
			}
		case frame := <-proof:
			turns.preferProof = false
			now := time.Now()
			e.mu.RLock()
			n := e.nodes[decision.node.Route.Member]
			valid := decision.matchesLocked(e, n, now)
			e.mu.RUnlock()
			if !valid {
				continue
			}
			if err := writePartyUDP(socket, now.Add(100*time.Millisecond), frame[:]); err != nil {
				return err
			}
		case err := <-readerResult:
			return err
		case packet, ok := <-data:
			turns.preferProof = true
			if !ok {
				return errors.New("party UDP sender closed")
			}
			err := e.writePeerMedia(decision, packet, out, &q, func(native []byte, framed bool) error {
				var measured peerTraffic
				emit := func(frames [][]byte) error {
					deadline := time.Now().Add(100 * time.Millisecond)
					if e.localMedia == nil {
						return writePartyUDP(socket, deadline, frames...)
					}
					err := writePartyUDPMeasured(socket, deadline, &measured, frames...)
					if err != nil {
						measured.writeError = true
						measured.incomplete = measured.frames < len(frames)
						e.localMedia.transport(decision, true, measured)
					}
					return err
				}
				if decision.peerUDPReference {
					if err := tx.write(codec, decision.revision, native, framed, feedback, emit); err != nil {
						return err
					}
					if e.localMedia != nil {
						measured.reference = tx.lastReference
						measured.eligible = udpRefEligible(len(native))
						e.localMedia.transport(decision, true, measured)
					}
					return nil
				}
				var frames [][]byte
				var err error
				if decision.peerCompact {
					frames, err = codec.EncodeCompact(native, framed)
				} else if framed {
					frames, err = codec.EncodeMedia(native)
				} else {
					frames, err = codec.Encode(native)
				}
				if err != nil {
					return err
				}
				if err := emit(frames); err != nil {
					return err
				}
				if e.localMedia != nil {
					e.localMedia.transport(decision, true, measured)
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
}

// Pion applies a write deadline to the selected UDP socket, including its
// own STUN checks and responses. Bound this batch only. Leaving the deadline
// armed while idle can make a healthy ICE pair lose consent after five seconds.
// The proof and active phases each have a single writer and never overlap.
func writePartyUDP(socket net.Conn, deadline time.Time, frames ...[]byte) error {
	return writePartyUDPMeasured(socket, deadline, nil, frames...)
}

// Count only complete writes. A partial or uncertain return is kept
// outside transport totals. Deadline cleanup may fail after all writes.
func writePartyUDPMeasured(socket net.Conn, deadline time.Time, m *peerTraffic, frames ...[]byte) (err error) {
	if err = socket.SetWriteDeadline(deadline); err != nil {
		return err
	}
	defer func() {
		clearErr := socket.SetWriteDeadline(time.Time{})
		if clearErr != nil && m != nil {
			m.clearError = true
		}
		if err == nil {
			err = clearErr
		}
	}()
	for _, frame := range frames {
		n, writeErr := socket.Write(frame)
		if m != nil {
			if writeErr == nil && n == len(frame) {
				m.bytes += n
				m.frames++
			} else if n > 0 {
				m.uncertain += n
			}
		}
		if writeErr != nil {
			return writeErr
		}
		if n != len(frame) {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (e *edgeClient) readPartyUDP(socket net.Conn, decision partyWireRoute, codec *partypayload.Pair, mtu int, consent *partyUDPConsent, feedback udpRefFeedback) error {
	var rx udpReferenceRX
	peer := decision.node.Route
	header := Header{Kind: 1, Source: peer.Member, Target: e.cfg.Grant.Member, Scope: peer.Scope, Epoch: peer.Epoch}
	buffer := make([]byte, mtu+1)
	for {
		n, err := socket.Read(buffer)
		if err != nil {
			return err
		}
		if consent != nil && consent.consume(buffer[:n]) {
			continue
		}
		var payload []byte
		var framed, literal bool
		var id uint64
		if decision.peerUDPReference {
			payload, framed, id, err = codec.DecodeCompactID(buffer[:n], time.Now())
			if err == nil && payload != nil {
				payload, framed, literal, err = rx.unpack(id, decision.revision, payload, framed, feedback)
			}
		} else if decision.peerCompact {
			payload, framed, err = codec.DecodeCompact(buffer[:n], time.Now())
		} else if decision.peerMedia {
			payload, framed, err = codec.DecodeMedia(buffer[:n], time.Now())
		} else {
			payload, err = codec.Decode(buffer[:n], time.Now())
		}
		if err != nil {
			e.rejected.Add(1)
			continue
		}
		if e.localMedia != nil {
			e.localMedia.transport(decision, false, peerTraffic{bytes: n, frames: 1,
				reference: decision.peerUDPReference && !literal && payload != nil,
				eligible:  decision.peerUDPReference && udpRefEligible(len(payload)),
				feedback:  decision.peerUDPReference && !literal && id != 0 && payload == nil})
		}
		if framed {
			if err := e.receivePeerMedia(decision, header, payload); err != nil {
				if err == errWire {
					e.rejected.Add(1)
					continue
				}
				return err
			}
		} else if payload != nil {
			if err := e.receivePartyWire(decision, header, payload); err != nil {
				return err
			}
		}
		if literal && payload != nil {
			rx.observe(id, payload, framed, time.Now(), feedback)
		}
	}
}
