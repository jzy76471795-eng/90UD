package main

import (
	"context"
	"encoding/hex"
	"net"
	"net/netip"
	"partyice"
	"time"
)

type rankOffer struct {
	Key, Receipt string
	Local, Peer  netip.AddrPort
}
type rankResult struct {
	Echo   string
	V4, V6 uint16
}

// A mapped socket is retained for ICE after the measurement. Never accept
// an address from a client field or from the first unsolicited packet.
type rankSocket struct {
	*net.UDPConn
	peer netip.AddrPort
}

func (c rankSocket) Write(b []byte) (int, error) { return c.WriteToUDPAddrPort(b, c.peer) }
func (c rankSocket) Read(b []byte) (int, error) {
	for {
		n, peer, err := c.ReadFromUDPAddrPort(b)
		if err != nil || peer == c.peer {
			return n, err
		}
	}
}
func (q *trialSamples) rank() uint16 {
	cost, ok := q.routingCost()
	if !ok {
		return 0
	}
	return uint16(min(2000, 1+cost.Milliseconds()))
}

// The same four samples drive both dual-stack ranking and optional
// WSS->UDP upgrades. Consecutive timeouts count more than isolated ones.
func (q *trialSamples) routingCost() (time.Duration, bool) {
	result, ok := q.routeComponents()
	if !ok {
		return 0, false
	}
	return result.mean + result.jitterPenalty + time.Duration(result.unanswered)*45*time.Millisecond + result.instability, true
}

// Expose the local measurements independently for offline verification.
// Never transmit these details or score an unmeasured route as zero.
type routeComponents struct {
	mean, jitter, jitterPenalty, instability time.Duration
	unanswered, longestRun                   int
}

func (q *trialSamples) routeComponents() (routeComponents, bool) {
	if q == nil || q.answers < 2 || q.used != sampleCount {
		return routeComponents{}, false
	}
	var sum, jitter, prev, best, worst time.Duration
	valid, run, longest := 0, 0, 0
	for _, v := range q.rtt {
		if v <= 0 {
			run++
			longest = max(longest, run)
			continue
		}
		if valid == 0 || v < best {
			best = v
		}
		worst = max(worst, v)
		valid++
		run = 0
		sum += v
		if prev != 0 {
			jitter += max(v-prev, prev-v)
		}
		prev = v
	}
	if valid != q.answers {
		return routeComponents{}, false
	}
	stability := min(20*time.Millisecond, (worst-best)/4) + time.Duration(max(0, longest-1))*20*time.Millisecond
	return routeComponents{mean: sum / time.Duration(valid), jitter: jitter / time.Duration(valid-1), jitterPenalty: 2 * jitter / time.Duration(valid-1),
		instability: stability, unanswered: q.used - valid, longestRun: longest}, true
}

type rankIPv4 struct {
	ready    chan rankResult
	done     chan struct{}
	cancel   context.CancelFunc
	reserved preparedIPv4
}

func (e *edgeClient) measureIPv4(parent context.Context, f pilotFence, start pilotReply, attempt [16]byte, prep *pendingIPv4, delay time.Duration) *rankIPv4 {
	ctx, cancel := context.WithTimeout(parent, 1550*time.Millisecond)
	launch := time.Now().Add(delay)
	x := &rankIPv4{ready: make(chan rankResult, 1), done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(x.done)
		o := start.Rank
		if o == nil || (prep == nil && start.Prepare4 != lanPreparation) || !e.rankDual || start.Prepare4 == "" || start.Check6 == nil {
			return
		}
		proof := partyUDPChallenge{attempt: attempt, revision: start.Revision, local: e.cfg.Grant.Member, peer: f.node.Route.Member}
		if !pilotMaterial(o.Key, proof.key[:]) || !pilotMaterial(o.Receipt, proof.ownReceipt[:]) || o.Key == start.Check6.Key {
			return
		}
		var c net.Conn
		if start.Prepare4 == lanPreparation {
			if !e.validLANRank(start) {
				return
			}
			sock, err := net.DialUDP("udp4", net.UDPAddrFromAddrPort(o.Local), net.UDPAddrFromAddrPort(o.Peer))
			if err != nil {
				return
			}
			defer sock.Close()
			c = sock
		} else if start.Prepare4 == localPreparation {
			if o.Local.Addr() != pilotWSSLoopback || o.Peer.Addr() != pilotWSSLoopback || o.Local.Port() < 49152 || o.Peer.Port() < 49152 || o.Local.Port() != start.Check6.Local.Port() || o.Peer.Port() != start.Check6.Peer.Port() || o.Local == o.Peer {
				return
			}
			sock, err := net.DialUDP("udp4", net.UDPAddrFromAddrPort(o.Local), net.UDPAddrFromAddrPort(o.Peer))
			if err != nil {
				return
			}
			defer sock.Close()
			c = sock
		} else {
			if !e.directWAN {
				return
			}
			select {
			case x.reserved = <-prep.ready:
			case <-ctx.Done():
				return
			case <-prep.done:
				return
			}
			p := &x.reserved
			if p.socket == nil || p.proof == "" || p.challenge != start.Prepare4 {
				return
			}
			wait, stop := context.WithTimeout(ctx, 500*time.Millisecond)
			defer stop()
			r, err := e.pilotWait(wait, f, pilotRequest{Action: "probe", Revision: start.Revision, RankMap: p.proof}, func(r pilotReply) bool {
				return r.Mode == "probing" && r.Attempt == start.Attempt && r.Revision == start.Revision && r.Check6 != nil && r.Prepare4 == p.challenge && r.Rank != nil && r.Rank.Key == o.Key && r.Rank.Receipt == o.Receipt && e.validMapping(partyice.PublicPair{Local: r.Rank.Local, Peer: r.Rank.Peer})
			})
			if err != nil {
				return
			}
			c = rankSocket{p.socket, r.Rank.Peer}
		}
		samples, err := newTrialSamples()
		if err != nil {
			return
		}
		if !waitDualLaunch(ctx, time.Until(launch)) {
			return
		}
		recv := make(chan [16]byte, 1)
		done := make(chan struct{})
		go func() { defer close(done); _ = proof.proveWith(ctx, c, recv, samples) }()
		x.publishMeasurement(ctx, recv, done, samples)
		<-done
	}()
	return x
}
func (x *rankIPv4) publishMeasurement(ctx context.Context, recv <-chan [16]byte, done <-chan struct{}, samples *trialSamples) {
	select {
	case token := <-recv:
		// A live measurement worker keeps serving challenges after it
		// publishes the receipt. If it has already failed or timed out,
		// do not manufacture a new comparison from the queued receipt.
		select {
		case <-done:
			return
		default:
		}
		if ctx.Err() != nil {
			return
		}
		x.ready <- rankResult{Echo: hex.EncodeToString(token[:]), V4: samples.rank()}
	case <-ctx.Done():
	case <-done:
	}
}

func (x *rankIPv4) finish() { x.cancel(); <-x.done }
func (x *rankIPv4) grade(ctx context.Context, q *trialSamples) *rankResult {
	if x == nil || q == nil {
		return nil
	}
	v6 := q.rank()
	if v6 == 0 || ctx.Err() != nil {
		return nil
	}
	timeout := time.NewTimer(500 * time.Millisecond)
	defer timeout.Stop()
	var r rankResult
	select {
	case r = <-x.ready:
	case <-x.done:
		// The worker can publish a complete measurement and then exit
		// before the slower IPv6 path finishes. A closed done channel
		// must not randomly discard an already buffered result.
		select {
		case r = <-x.ready:
		default:
			return nil
		}
	case <-ctx.Done():
		return nil
	case <-timeout.C:
		return nil
	}
	if r.V4 == 0 || ctx.Err() != nil {
		return nil
	}
	r.V6 = v6
	return &r
}

func (e *edgeClient) validLANRank(start pilotReply) bool {
	if !e.cfg.peerOnly || !e.autoPeer || !e.rankDual || !e.rankLAN || !e.lan6Retry || e.directLAN || start.Rank == nil ||
		start.Prepare4 != lanPreparation || start.LAN != nil || start.WAN != nil || start.Chosen6 || !start.Check6.ok(e.cfg.local6) ||
		start.Rank.Local.Addr() != e.directLANIP {
		return false
	}
	pair := partyice.LANPair{Local: start.Rank.Local, Peer: start.Rank.Peer}
	prefixes, err := net.InterfaceAddrs()
	return err == nil && sameLocalNetwork(pair, prefixes)
}
