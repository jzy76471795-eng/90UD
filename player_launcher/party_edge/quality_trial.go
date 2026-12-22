package main

import (
	partywss "90us.local/direct-party-wss"
	"crypto/rand"
	"net"
	"time"
)

// Only a negotiated shadow socket may exchange these frames. They cannot
// count as a path proof, game receipt or renewal. Each direction is capped.
const (
	sampleAsk    byte = 3
	sampleEcho   byte = 4
	sampleCount       = 4
	sampleGap         = 25 * time.Millisecond
	sampleWindow      = 340 * time.Millisecond
)

type trialSamples struct {
	tags                   [sampleCount][16]byte
	sent                   [sampleCount]time.Time
	rtt                    [sampleCount]time.Duration
	used, replies, answers int
	done                   bool
}

func newTrialSamples() (*trialSamples, error) {
	q := new(trialSamples)
	for i := range q.tags {
		if _, err := rand.Read(q.tags[i][:]); err != nil {
			return nil, err
		}
	}
	return q, nil
}
func (q *trialSamples) next(p partyUDPChallenge, c net.Conn, now time.Time) (bool, error) {
	if q.used == sampleCount && q.answers == sampleCount || q.used > 0 && now.Sub(q.sent[0]) >= sampleWindow {
		q.done = true
		return true, nil
	}
	if q.used < sampleCount && (q.used == 0 || now.Sub(q.sent[q.used-1]) >= sampleGap) {
		frame := p.frame(sampleAsk, q.tags[q.used])
		if err := writePartyUDP(c, now.Add(probeStep), frame[:]); err != nil {
			return false, err
		}
		q.sent[q.used] = now
		q.used++
	}
	return false, nil
}
func (q *trialSamples) accept(p partyUDPChallenge, c net.Conn, b []byte, now time.Time) error {
	k, tag := p.checkPair(b, sampleAsk, sampleEcho)
	if k == sampleAsk && q.replies < sampleCount {
		q.replies++
		reply := p.frame(sampleEcho, tag)
		return writePartyUDP(c, now.Add(probeStep), reply[:])
	}
	if k == sampleEcho && !q.done {
		for i := 0; i < q.used; i++ {
			if q.tags[i] == tag && q.rtt[i] == 0 && !now.Before(q.sent[i]) {
				q.rtt[i] = max(time.Microsecond, now.Sub(q.sent[i]))
				q.answers++
				break
			}
		}
	}
	return nil
}

// An unanswered sample is a missed probe deadline, not proven game loss.
// Use a deadband to avoid preferring TCP on minor differences. Only a live
// WSS with enough recent pongs can veto the voluntary upgrade.
func (q *trialSamples) preferUDP(w partywss.Heartbeat, now time.Time) bool {
	if w.Samples < 4 || w.Late != 0 || now.Before(w.Last) || now.Sub(w.Last) > 1800*time.Millisecond {
		return true
	}
	wss := w.RTT + 2*w.Jitter
	if q.used != sampleCount {
		return true
	}
	udp, ok := q.routingCost()
	return ok && udp <= wss+max(35*time.Millisecond, wss/4)
}
func (b *peerQualityBook) compareTrial(peer uint32, q *trialSamples, w partywss.Heartbeat, at time.Time) bool {
	if q.preferUDP(w, at) {
		return true
	}
	b.put(peer, at, func(h *peerHistory) { h.holdUntil = at.Add(35 * time.Second) })
	return false
}
