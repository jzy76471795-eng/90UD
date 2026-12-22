package main

import (
	"encoding/binary"
	"encoding/hex"
	"net"
	"net/netip"
	"partyice"
	"sync"
	"time"
)

const publicHeader = "X-Relay-Public-UDP"
const publicProfile = "verified-v1"

func publicIngress(ip netip.Addr) bool {
	return partyice.ValidPublicEndpoint(netip.AddrPortFrom(ip, 1024))
}

// Each connection has at most one live discovery per teammate. This table
// never changes the installed endpoint, UDP selection or the fallback route.
type mappingTable struct {
	mu    sync.Mutex
	slots [3]*publicMapping
}
type publicMapping struct {
	challenge, receipt string
	until              time.Time
	address            netip.AddrPort
	replies            int
}

func (m *mappingTable) issue(now, until time.Time) *publicMapping {
	if !now.Before(until) {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, row := range m.slots {
		if row == nil || !now.Before(row.until) {
			row = &publicMapping{challenge: randomHex(16), receipt: randomHex(16), until: until}
			m.slots[i] = row
			return row
		}
	}
	return nil
}
func (m *mappingTable) echo(key string, from netip.AddrPort, now time.Time) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.slots {
		if row != nil && now.Before(row.until) && directReceiptMatches(row.challenge, key) &&
			row.replies < 3 && (!row.address.IsValid() || row.address == from) {
			row.address = from
			row.replies++
			return row.receipt
		}
	}
	return ""
}
func (m *mappingTable) confirm(row *publicMapping, value string, now time.Time) netip.AddrPort {
	m.mu.Lock()
	defer m.mu.Unlock()
	if row != nil && now.Before(row.until) && row.replies > 0 && directReceiptMatches(row.receipt, value) {
		for _, slot := range m.slots {
			if slot == row {
				return row.address
			}
		}
	}
	return netip.AddrPort{}
}
func (v *service) publicEcho(b []byte, from *net.UDPAddr, now time.Time) []byte {
	if from == nil || len(b) != udpChallengeSize || !partyice.ValidPublicEndpoint(from.AddrPort()) {
		return nil
	}
	reg := v.registry
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	s := reg.byID[binary.BigEndian.Uint32(b[8:])]
	if s == nil || !s.directWAN || !s.connected.Load() || s.closed.Load() ||
		s.directIngress != from.AddrPort().Addr() || !validChallenge(s, b, 3) {
		return nil
	}
	for _, v := range b[44:60] {
		if v != 0 {
			return nil
		}
	}
	key := hex.EncodeToString(b[20:36])
	receipt := s.wanMaps.echo(key, from.AddrPort(), now)
	if receipt == "" {
		return nil
	}
	return challengeFrame(s, 4, key, receipt)
}
func incompatibleLoopback(a, b *relaySession) bool {
	return a != nil && b != nil && a.directSource.IsLoopback() && b.directSource.IsLoopback() &&
		publicIngress(a.directIngress) && publicIngress(b.directIngress) && a.directIngress != b.directIngress && !wantPublic(a, b)
}

func wantPublic(a, b *relaySession) bool {
	return a != nil && b != nil && a.directWAN && b.directWAN && a.directIngress != b.directIngress
}

type publicAttempt struct {
	hairpin bool
	records [2]*publicMapping
	proven  [2]netip.AddrPort
}

func (p *publicAttempt) authorize(q directSignalRequest, s *relaySession, side int, now, expires time.Time) (*partyice.PublicOffer, bool) {
	if !now.Before(expires) || !s.directWAN || !publicIngress(s.directIngress) {
		return nil, false
	}
	entry := p.records[side]
	for _, row := range p.records {
		if row != nil && !now.Before(row.until) {
			return nil, false
		}
	}
	if entry == nil {
		if q.MapReceipt != "" || q.ICE != nil {
			return nil, false
		}
		entry = s.wanMaps.issue(now, expires)
		if entry == nil {
			return nil, false
		}
		p.records[side] = entry
	}
	if q.MapReceipt != "" {
		addr := s.wanMaps.confirm(entry, q.MapReceipt, now)
		if !addr.IsValid() || addr.Addr() != s.directIngress {
			return nil, false
		}
		p.proven[side] = addr
	}
	offer := &partyice.PublicOffer{Challenge: entry.challenge}
	pair := partyice.PublicPair{Local: p.proven[side], Peer: p.proven[1-side]}
	if !p.hairpin && pair.Valid() || p.hairpin && pair.ValidHairpin() {
		offer.Pair = &pair
	}
	if q.ICE != nil {
		if offer.Pair == nil || len(q.ICE.Candidates) != 1 || q.ICE.Candidates[0].Endpoint != pair.Local || !q.ICE.Candidates[0].Reflexive {
			return nil, false
		}
	}
	return offer, true
}

const hairpinHeader = "X-Relay-Verified-Hairpin"
const hairpinProfile = "public-pair-v1"
