package main

import (
	"context"
	"hash/maphash"
	"net"
	"slices"
	"time"
)

// Local-only scheduling hint. No address, receipt, secret or socket is retained.
// Only change the launch order of already authorized, paired measurements.
type dualHistory struct {
	network uint64
	chosen6 bool
}

type dualOrder struct{ wait4, wait6 time.Duration }

var networkSeed = maphash.MakeSeed()

func dualNetwork(start pilotReply, interfaces func() ([]net.Addr, error)) uint64 {
	if start.Check6 == nil || start.Rank == nil || start.Prepare4 == "" {
		return 0
	}
	addrs, err := interfaces()
	if err != nil || len(addrs) == 0 {
		return 0
	}
	names := make([]string, 0, len(addrs))
	for _, a := range addrs {
		names = append(names, a.String())
	}
	slices.Sort(names)
	var h maphash.Hash
	h.SetSeed(networkSeed)
	for _, name := range names {
		h.WriteString(name)
		h.WriteByte(0)
	}
	h.WriteString(start.Check6.Local.Addr().String())
	h.WriteByte(0)
	h.WriteString(start.Check6.Peer.Addr().String())
	h.WriteByte(0)
	switch start.Prepare4 {
	case lanPreparation:
		h.WriteString(lanPreparation)
		h.WriteString(start.Rank.Local.String())
		h.WriteByte(0)
		h.WriteString(start.Rank.Peer.String())
	case localPreparation:
		h.WriteString(localPreparation)
	default:
		// The public mapping challenge changes on every negotiation.
		h.WriteString("mapped")
	}
	return h.Sum64()
}

func (b *peerQualityBook) dualOrderFor(peer uint32, network uint64, now time.Time) dualOrder {
	b.mu.Lock()
	defer b.mu.Unlock()
	h, ok := b.entries[peer]
	if !ok {
		return dualOrder{}
	}
	if network == 0 || h.dual.network != network {
		// Do not revive a previous preference after a network change.
		h.dual = dualHistory{}
		b.entries[peer] = h
		return dualOrder{}
	}
	if h.preferred != partyWireDirectUDP || now.Before(h.last) || now.Sub(h.last) > 15*time.Second ||
		!now.Before(h.goodUntil) || now.Before(h.holdUntil) || h.samples < 5 || h.misses >= 70 ||
		h.rtt <= 0 || h.rtt+2*h.jitter+time.Duration(h.misses)*time.Millisecond >= 170*time.Millisecond {
		return dualOrder{}
	}
	if h.dual.chosen6 {
		return dualOrder{wait4: sampleGap}
	}
	return dualOrder{wait6: sampleGap}
}

func waitDualLaunch(ctx context.Context, delay time.Duration) bool {
	if delay > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}
	}
	return ctx.Err() == nil
}
