package main

import (
	"net/netip"
	"partyice"
	"testing"
	"time"
)

func TestHairpinMapLegacyAndOptIn(t *testing.T) {
	e := edgeClient{}
	e.cfg.peerOnly = true
	e.directWAN, e.autoPeer, e.peerRecovery = true, true, true
	ip := netip.AddrFrom4([4]byte{9, 9, 9, 9})
	pair := partyice.PublicPair{Local: netip.AddrPortFrom(ip, 42001), Peer: netip.AddrPortFrom(ip, 42002)}
	if e.validMapping(pair) {
		t.Fatal("unnegotiated common exit")
	}
	e.verifiedHairpin = true
	if !e.validMapping(pair) {
		t.Fatal("negotiated common exit")
	}
	e.directLAN = true
	if e.validMapping(pair) {
		t.Fatal("exact LAN conflict")
	}
	e.directLAN = false
	e.autoPeer = false
	if e.validMapping(pair) {
		t.Fatal("auto not opted in")
	}
}
func checkBundleStats(t *testing.T, src, dst *edgeClient, dir int) {
	t.Helper()
	for _, pair := range []struct {
		e                       *edgeClient
		idx                     int
		count, bytes, tiny, max uint64
	}{{src, dir, 10, 3609 + 1757 + 2289 + 3049, 3, 0}, {dst, dir + 1, 10, 3609 + 1757 + 2289 + 3049, 3, 0}, {dst, dir, 8, 11777 + 1757 + 2289 + 3049, 0, 1}, {src, dir + 1, 8, 11777 + 1757 + 2289 + 3049, 0, 1}} {
		until := time.Now().Add(50 * time.Millisecond)
		for {
			a := pair.e.localMedia
			a.mu.Lock()
			var counts peerMediaCounts
			if len(a.lanes) == 1 {
				counts = a.lanes[0].dirs[pair.idx].counts
			}
			a.mu.Unlock()
			if counts.Datagrams == pair.count && counts.Bytes == pair.bytes && counts.Exact8 == pair.tiny && counts.Exact8192 == pair.max && counts.Repeated == 1 {
				break
			}
			if time.Now().After(until) {
				t.Fatalf("accounting dir=%d got=%+v", pair.idx, counts)
			}
			time.Sleep(time.Millisecond)
		}
	}
}
