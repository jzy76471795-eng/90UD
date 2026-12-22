package main

import (
	"context"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

type partyUDPConsent struct {
	book        *peerQualityBook
	requested   time.Time
	mu          sync.Mutex
	proof       partyUDPChallenge
	peerReceipt [probeReceiptSize]byte
	peerSeen    time.Time
	lastUsed    [probeReceiptSize]byte
	confirmed   bool
	out         chan [probeFrameSize]byte
}

func newPartyUDPConsent(proof partyUDPChallenge) *partyUDPConsent {
	return &partyUDPConsent{proof: proof, out: make(chan [probeFrameSize]byte, 16)}
}

func (c *partyUDPConsent) enqueue(frame [probeFrameSize]byte) {
	select {
	case c.out <- frame:
	default:
		// Measurements are repeated. They cannot displace native data.
	}
}

func (c *partyUDPConsent) request(own [probeReceiptSize]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if own != c.proof.ownReceipt {
		if c.book != nil {
			now := time.Now()
			if !c.requested.IsZero() && !c.confirmed {
				c.book.echo(c.proof.peer, now, 0, true)
			}
			c.requested = now
		}
		c.confirmed = false
		c.proof.ownReceipt = own
	}
	if !c.confirmed {
		c.enqueue(c.proof.frame(probeChallenge, own))
	}
}

func (c *partyUDPConsent) consume(frame []byte) bool {
	if len(frame) != probeFrameSize || frame[0] != probeVersion {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kind, receipt := c.proof.check(frame)
	if receipt == ([probeReceiptSize]byte{}) {
		return true
	}
	switch kind {
	case probeChallenge:
		if receipt != c.proof.ownReceipt {
			if receipt != c.peerReceipt {
				c.peerReceipt = receipt
				c.peerSeen = time.Now()
			}
			c.enqueue(c.proof.frame(probeReply, receipt))
		}
	case probeReply:
		if c.proof.ownReceipt == receipt {
			if c.book != nil && !c.confirmed && !c.requested.IsZero() {
				now := time.Now()
				c.book.echo(c.proof.peer, now, now.Sub(c.requested), false)
			}
			c.confirmed = true
		}
	}
	return true
}

func (c *partyUDPConsent) freshReceipt() ([probeReceiptSize]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peerReceipt, c.confirmed && c.peerReceipt != ([probeReceiptSize]byte{}) && c.peerReceipt != c.lastUsed
}

func (c *partyUDPConsent) used(receipt [probeReceiptSize]byte) {
	c.mu.Lock()
	c.lastUsed = receipt
	c.mu.Unlock()
}

// The existing signed control lease is renewed only when the active pair
// exchanges the current server receipts over its actual authenticated UDP
// socket. Neither unrelated game data nor a stale receipt extends it.
func (e *edgeClient) refreshPilotUDP(ctx context.Context, f pilotFence, route partyWireRoute, active pilotReply, consent *partyUDPConsent) error {
	// On negotiated peer-only bindings, consent carries the authenticated
	// route and the next challenge. Submit it in place of a poll, so recovery
	// of a sibling link cannot starve this link behind two control requests.
	combined := e.peerRecovery && e.cfg.peerOnly
	period := f.cadence(200 * time.Millisecond)
	if combined && f.routes > 1 {
		period = 400 * time.Millisecond
	}
	timer := time.NewTimer(period)
	defer timer.Stop()
	next := time.Now().Add(period)
	nextConsent := time.Time{}
	var pace udpConsentPacer
	for ctx.Err() == nil {
		now := time.Now()
		if !now.Before(route.until) {
			return errors.New("direct UDP consent expired")
		}
		// A multi-peer poll during consent cooldown is redundant only when
		// the next authenticated exchange is already complete. Never postpone
		// a missing proof, a retry, or a usable consent. Cancellation from
		// the carrier or binding is still immediate.
		if consentPacingEnabled && combined && f.routes > 1 && pace >= 2 && now.Before(nextConsent) {
			e.mu.RLock()
			current := f.currentLocked(e, now) && route.matchesLocked(e, f.node, now)
			e.mu.RUnlock()
			if hold := consent.pollHold(now, nextConsent, route.until); current && hold > 0 {
				timer.Reset(hold)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-timer.C:
					next = time.Now().Add(period)
				}
				continue // recheck deadline and both receipts at send time
			}
		}
		request := pilotRequest{Action: "probe"}
		if e.pilotCompactState.Load() {
			request.Revision, request.KnownAttempt = active.Revision, active.Attempt
		}
		if combined {
			if receipt, ready := consent.freshReceipt(); ready && time.Now().After(nextConsent) {
				request = pilotRequest{Action: "consent", Revision: route.revision, Receipt: hex.EncodeToString(receipt[:])}
				if e.pilotCompactProof.Load() {
					request.KnownAttempt = active.Attempt
				}
				// Do not loop on a stale response. A new peer challenge will
				// be issued by the server, even if this control response is lost.
				consent.used(receipt)
				nextConsent = time.Now().Add(600 * time.Millisecond)
			}
		}
		started := time.Now()
		response, err := e.pilotCall(e.renewContext(ctx, route.until), f, request)
		if e.retiredAfterRenew(active, response, err) {
			return errRetiredFallback
		}
		if errors.Is(err, errPilotPrior) || errors.Is(err, errPeerTerminal) {
			return err
		}
		if err != nil {
			pace = 0
		} else {
			if response.PeerUDPReference != active.PeerUDPReference || response.PeerCompact != active.PeerCompact || response.PeerMedia != active.PeerMedia || response.Mode != "direct" || response.Revision != route.revision || !samePilotActiveState(active, response, request) {
				return errors.New("direct UDP route changed")
			}
			// Snapshot a completed two-way exchange before rotating our
			// challenge. A fresh challenge clears confirmed; checking after
			// that reset can starve a valid receipt on staggered group polls.
			receipt, ready := consent.freshReceipt()
			var own [probeReceiptSize]byte
			proved := pilotMaterial(response.Receipt, own[:])
			if proved {
				consent.request(own)
			}
			pace.observe(request.Action, proved && !response.PeerBatch, time.Since(started))
			if !combined && ready && time.Now().After(nextConsent) {
				nextConsent = time.Now().Add(800 * time.Millisecond)
				update, err := e.pilotCall(e.renewContext(ctx, route.until), f, pilotRequest{
					Action: "consent", Revision: route.revision, Receipt: hex.EncodeToString(receipt[:]),
				})
				if errors.Is(err, errPeerTerminal) || errors.Is(err, errPilotPrior) {
					return err
				}
				if err == nil && update.Mode == "direct" && update.Revision == route.revision && samePilotSecrets(active, update) {
					var own [probeReceiptSize]byte
					if pilotMaterial(update.Receipt, own[:]) {
						consent.request(own)
					}
					consent.used(receipt)
					if update.until.After(response.until) {
						response.until = update.until
					}
				}
			}
			e.refreshPeerBatch(route, response)
			if response.until.After(route.until) {
				refreshed := route
				refreshed.until = response.until
				if e.installPartyWire(refreshed) {
					route = refreshed
				}
			}
		}
		now = time.Now()
		delay := next.Sub(now)
		if e.cfg.peerOnly && f.routes > 1 && route.until.Sub(now) < time.Second {
			delay = min(delay, 180*time.Millisecond)
		}
		if delay < 0 {
			delay = 0
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			next = time.Now().Add(period)
		}
	}
	return ctx.Err()
}
