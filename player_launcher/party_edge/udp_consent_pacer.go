package main

import "time"

// This state belongs to one refresh loop for one committed revision.
// A probe can preserve the streak but cannot qualify a new route.
type udpConsentPacer uint8

func (p *udpConsentPacer) observe(action string, eligible bool, elapsed time.Duration) {
	if !eligible || elapsed < 0 || elapsed >= 150*time.Millisecond {
		*p = 0
	} else if action == "consent" && *p < 2 {
		*p++
	}
}

func (c *partyUDPConsent) pollHold(now, nextConsent, until time.Time) time.Duration {
	// 400ms regular tick, 600ms consent cooldown. Keep the original
	// second tick (800ms), leaving the full emergency window.
	if !now.Before(nextConsent) {
		return 0
	}
	target := nextConsent.Add(200 * time.Millisecond)
	hold := target.Sub(now)
	if hold > 410*time.Millisecond || until.Sub(target) <= time.Second {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.confirmed || c.peerReceipt == ([probeReceiptSize]byte{}) || c.peerReceipt == c.lastUsed ||
		c.peerSeen.IsZero() || now.Before(c.peerSeen) || target.Sub(c.peerSeen) > 850*time.Millisecond {
		return 0
	}
	// Wake shortly after the consent cooldown. Never defer a valid
	// consent just to fill another tick. Keep the original safety bounds above.
	shorter := nextConsent.Add(50 * time.Millisecond).Sub(now)
	return min(hold, shorter)
}
