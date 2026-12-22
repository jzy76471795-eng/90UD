package main

import (
	"context"
	"errors"

	partywss "90us.local/direct-party-wss"
)

// runPartyWSS bridges an authenticated peer WSS connection into the same
// game-facing route as UDP. Media frames require explicit negotiation on this revision.
func (e *edgeClient) runPartyWSS(ctx context.Context, conn *partywss.Conn, decision partyWireRoute, out <-chan Packet) error {
	if decision.mode != partyWireDirectWSS || decision.peerReference && (!e.peerReference || !e.cfg.peerOnly || !decision.peerCompact || !decision.peerMedia || decision.revision == 0) {
		return errors.New("invalid peer WSS carrier")
	}
	ctx, cancel := context.WithCancel(ctx)
	readerResult := make(chan error, 1)
	readerDone := make(chan struct{})
	defer func() {
		cancel()
		if ctx.Value(retainStreamKey{}) != true {
			conn.Close()
		}
		<-readerDone
	}()
	peer := decision.node.Route
	header := Header{Kind: 1, Source: peer.Member, Target: e.cfg.Grant.Member, Scope: peer.Scope, Epoch: peer.Epoch}
	go func() {
		defer close(readerDone)
		rx := newPeerReferences(decision)
		for {
			packet, marker, err := conn.ReceiveOrdered(ctx)
			wireSize, ref := 0, false
			if err == nil && e.localMedia != nil {
				if marker == "" {
					wireSize = len(packet)
					ref = rx != nil && len(packet) == peerReferenceSize && compactTagged(packet) && packet[len(compactTag)] == peerReferenceToken
				} else if marker[0] == 'M' {
					wireSize = len(marker)
				}
			}
			if err == nil && rx != nil {
				packet, marker, err = rx.receive(packet, marker)
			}
			if err == nil && wireSize > 0 {
				e.localMedia.transport(decision, false, peerTraffic{bytes: wireSize, frames: 1, reference: ref,
					eligible: rx != nil && (referenceEligible(packet) || len(marker) >= peerReferenceMin && len(marker) < maxNative)})
			}
			if err == nil && marker != "" && marker[0] == 'M' {
				if err = e.receivePeerMedia(decision, header, []byte(marker)); err != nil {
					readerResult <- err
					return
				}
				continue
			}
			if err == nil && marker != "" {
				job, ok := ctx.Value(upgradeKey{}).(*upgradeJob)
				if !ok {
					readerResult <- errors.New("unexpected peer marker")
					return
				}
				select {
				case job.marker <- marker:
					continue
				default:
					readerResult <- errors.New("excess peer markers")
					return
				}
			}
			if err == nil {
				if decision.peerCompact && compactTagged(packet) {
					err = e.receivePeerMedia(decision, header, packet)
				} else {
					err = e.receivePartyWire(decision, header, packet)
				}
			}
			if err != nil {
				readerResult <- err
				return
			}
		}
	}()
	tx := newPeerReferences(decision)
	emit := func(data []byte, text bool) error {
		if text {
			return conn.SendMedia(data)
		}
		return conn.Send(data)
	}
	var q peerLookahead
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-readerResult:
			return err
		case <-conn.Done():
			return conn.Err()
		case packet, ok := <-q.source(out):
			if !ok {
				return errors.New("party WSS sender closed")
			}
			if packet.Data == nil {
				job, ok := ctx.Value(upgradeKey{}).(*upgradeJob)
				if !ok || conn.SendHandoff("F"+job.attempt) != nil {
					return errors.New("peer finish marker failed")
				}
				close(job.sent)
				continue
			}
			if err := e.writePeerMedia(decision, packet, out, &q, func(body []byte, framed bool) error {
				text := framed
				if decision.peerCompact && compactTagged(body) {
					if !framed {
						body = escapeCompact(body)
					}
					text = !framed
				}
				if e.localMedia == nil {
					return tx.send(body, text, emit)
				}
				eligible := tx != nil && referenceEligible(body)
				return tx.send(body, text, func(wire []byte, asText bool) error {
					if err := emit(wire, asText); err != nil {
						return err
					}
					e.localMedia.transport(decision, true, peerTraffic{bytes: len(wire), frames: 1, eligible: eligible,
						reference: eligible && len(wire) == peerReferenceSize && !asText})
					return nil
				})
			}); err != nil {
				return err
			}
		}
	}
}
