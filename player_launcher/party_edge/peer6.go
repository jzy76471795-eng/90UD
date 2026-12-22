package main

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"time"
)

type allow6Key struct{}

const peer6Header = "X-Relay-Player-IPv6"

type peer6Offer struct {
	Local, Peer  netip.AddrPort
	Key, Receipt string
}

func global6(ip netip.Addr) bool {
	return ip.Is6() && !ip.Is4In6() && ip.Zone() == "" && netip.MustParsePrefix("2000::/3").Contains(ip) &&
		!netip.MustParsePrefix("2001:db8::/32").Contains(ip) && !netip.MustParsePrefix("2001::/23").Contains(ip) &&
		!netip.MustParsePrefix("2002::/16").Contains(ip) && !netip.MustParsePrefix("3fff::/20").Contains(ip)
}

func own6() netip.Addr {
	addresses, _ := net.InterfaceAddrs()
	for _, a := range addresses {
		ip, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		addr, ok := netip.AddrFromSlice(ip.IP)
		if ok && global6(addr) {
			return addr
		}
	}
	return netip.Addr{}
}
func (o *peer6Offer) ok(local netip.Addr) bool {
	return o != nil && o.Local.Addr() == local && global6(local) && global6(o.Peer.Addr()) && o.Local.Addr() != o.Peer.Addr() && o.Local.Port() >= 49152 && o.Peer.Port() >= 49152
}

// Only a connected UDP6 socket is used, bound to the address we offered.
// No payload is accepted on the preflight channel. A second, fresh set of
// route keys and the normal two-party install exchange remain mandatory.
func (e *edgeClient) try6(ctx context.Context, f pilotFence, start pilotReply, attempt [16]byte, prepared *preparedIPv4, dual *dualHistory) (net.Conn, pilotReply, error) {
	o := start.Check6
	if !e.cfg.peerOnly || !e.autoPeer || !o.ok(e.cfg.local6) || start.WAN != nil || start.LAN != nil || start.Mode != "probing" {
		return nil, pilotReply{}, errPilotPrior
	}
	proof := partyUDPChallenge{attempt: attempt, revision: start.Revision, local: e.cfg.Grant.Member, peer: f.node.Route.Member}
	if !pilotMaterial(o.Key, proof.key[:]) || !pilotMaterial(o.Receipt, proof.ownReceipt[:]) {
		return nil, pilotReply{}, errPilotPrior
	}
	prep := e.beginIPv4(ctx, f, start, attempt)
	if prep != nil {
		defer prep.cancel()
	}
	socket, err := e.dial6(f, o)
	keep := false
	defer func() {
		if socket != nil && !keep {
			socket.Close()
		}
	}()
	var ranking *rankIPv4
	var measures *trialSamples
	var order dualOrder
	lanRank := start.Prepare4 == lanPreparation
	if lanRank && !e.validLANRank(start) {
		return nil, pilotReply{}, errPilotPrior
	}
	if e.rankDual && start.Rank != nil && (prep != nil || lanRank) && err == nil {
		measures, _ = newTrialSamples()
		if measures != nil {
			dual.network = dualNetwork(start, net.InterfaceAddrs)
			order = e.quality.dualOrderFor(f.node.Route.Member, dual.network, time.Now())
			ranking = e.measureIPv4(ctx, f, start, attempt, prep, order.wait4)
			defer func() { ranking.finish(); ranking.reserved.close() }()
		}
	}
	answer := "decline"
	var stop context.CancelFunc
	var done chan struct{}
	if err == nil {
		var pre context.Context
		pre, stop = context.WithTimeout(ctx, 1550*time.Millisecond)
		done = make(chan struct{})
		ready := make(chan [16]byte, 1)
		go func() {
			defer close(done)
			if waitDualLaunch(pre, order.wait6) {
				_ = proof.proveWith(pre, socket, ready, measures)
			}
		}()
		defer func() { stop(); <-done }()
		select {
		case remote := <-ready:
			answer = hex.EncodeToString(remote[:])
		case <-done:
		case <-pre.Done():
		}
	}
	var grade *rankResult
	if ranking != nil && answer != "decline" {
		grade = ranking.grade(ctx, measures)
	}
	status, err := e.pilotWait(ctx, f, pilotRequest{Action: "probe", Revision: start.Revision, Grade: grade, Check6: answer}, func(r pilotReply) bool {
		return r.Revision == start.Revision && r.Attempt == start.Attempt && r.Mode == "probing" && r.Check6 == nil
	})
	if err != nil {
		return nil, pilotReply{}, err
	}
	if !status.Chosen6 {
		if lanRank {
			// ICE must re-bind this precise port. Drain the preflight reader
			// before taking the selected route into normal ICE validation.
			if ranking != nil {
				ranking.finish()
			}
			if status.LAN == nil || status.WAN != nil || status.LAN.Local != start.Rank.Local || status.LAN.Peer != start.Rank.Peer {
				return nil, pilotReply{}, errPilotPrior
			}
		} else if ranking != nil && start.Prepare4 != localPreparation {
			ranking.finish()
			if status.WAN != nil && ranking.reserved.challenge == status.WAN.Challenge {
				*prepared = ranking.reserved
				ranking.reserved = preparedIPv4{}
			}
		} else if prep != nil {
			*prepared = prep.take(ctx, status)
		}
		return nil, status, nil
	}
	if socket == nil || answer == "decline" || status.WAN != nil || status.LAN != nil || status.ICE != nil || status.Key == "" || status.Receipt == "" || status.Key == o.Key {
		return nil, pilotReply{}, errors.New("invalid dual stack decision")
	}
	keep = true
	dual.chosen6 = true
	return socket, status, nil
}
