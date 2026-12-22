package main

import "time"

const parallelUDPHeader = "X-Relay-Parallel-UDP"
const parallelUDPProfile = "prepare-v1"
const localPreparation = "loopback"

// Called exclusively during the existing paired IPv6 preflight, after signed
// party, actor and network checks. Only return the requester's own discovery
// challenge. No extra peer address, peer port, game key or ICE offer.
func (r *directSignalingPair) prepare4(v *service, s, peer *relaySession, side int, mapped bool, now, expires time.Time) string {
	if !v.peerOnly || !s.peerOnly || !peer.peerOnly || !s.autoPeer || !peer.autoPeer || !s.parallelUDP || !peer.parallelUDP ||
		s.directLAN || peer.directLAN || !global6(s.peer6) || !global6(peer.peer6) || s.peer6 == peer.peer6 || !now.Before(r.ip6.end) || !now.Before(expires) {
		return ""
	}
	prep := localPreparation
	event := "parallel_loopback_offered"
	if mapped {
		if !s.directWAN || !peer.directWAN || !wantPublic(s, peer) && !r.wan.hairpin {
			return ""
		}
		offer, ok := r.wan.authorize(directSignalRequest{Action: "probe"}, s, side, now, expires)
		if !ok {
			return ""
		}
		prep = offer.Challenge
		event = "parallel_mapping_offered"
	} else if !s.directSource.IsLoopback() || !peer.directSource.IsLoopback() || wantPublic(s, peer) {
		return ""
	}
	if !r.prepared4[side] {
		v.peerMetrics.add(event)
		r.prepared4[side] = true
	}
	return prep
}

// Release only the exact unneeded reservation, never another pair's slot.
// IPv4 fallback keeps its original socket challenge and deadline.
func (r *directSignalingPair) finishPreparation(v *service, s, peer *relaySession, side int, chosen6 bool) {
	if r.prepared4 == [2]bool{} {
		return
	}
	r.prepared4 = [2]bool{}
	if !chosen6 {
		v.peerMetrics.add("parallel_returned_to_ipv4")
		return
	}
	v.peerMetrics.add("parallel_ipv6_selected")
	for i, owner := range []*relaySession{s, peer} {
		index := side ^ i
		row := r.wan.records[index]
		if row == nil {
			continue
		}
		m := &owner.wanMaps
		m.mu.Lock()
		for j, slot := range m.slots {
			if slot == row {
				m.slots[j] = nil
			}
		}
		m.mu.Unlock()
		r.wan.records[index] = nil
	}
}
