package main

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"partyice"
	"time"
)

type publicPilotKey struct{}

const publicHeader = "X-Relay-Public-UDP"
const publicProfile = "verified-v1"

var errPublicProof = errors.New("unavailable signed public UDP mapping")

func (e *edgeClient) mapSocket(ctx context.Context, f pilotFence, start pilotReply) (*net.UDPConn, string, error) {
	var nonce [16]byte
	if !e.directWAN || start.WAN == nil || !pilotMaterial(start.WAN.Challenge, nonce[:]) {
		return nil, "", errPublicProof
	}
	e.mu.RLock()
	endpoint := e.remote.UDP
	valid := f.currentLocked(e, time.Now())
	e.mu.RUnlock()
	if !valid {
		return nil, "", errPublicProof
	}
	server, err := net.ResolveUDPAddr("udp4", endpoint)
	if err != nil || server.Port == 0 || server.IP.IsUnspecified() || server.IP.IsMulticast() {
		return nil, "", errPublicProof
	}
	local, ok := e.conn.NetConn().LocalAddr().(*net.TCPAddr)
	if !ok || local.IP.To4() == nil {
		return nil, "", errPublicProof
	}
	var socket *net.UDPConn
	if reuseMappingEnabled {
		socket = e.takeMapping(f, local.IP.To4())
	}
	if socket == nil {
		socket, err = net.ListenUDP("udp4", &net.UDPAddr{IP: local.IP.To4()})
	}
	if err != nil {
		return nil, "", errPublicProof
	}
	active := &relaySession{grant: e.cfg.Grant, secret: e.secret}
	frame := challengeFrame(active, 3, start.WAN.Challenge, "")
	var buf [udpChallengeSize + 1]byte
	for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
		until := time.Now().Add(240 * time.Millisecond)
		if deadline, ok := ctx.Deadline(); ok && deadline.Before(until) {
			until = deadline
		}
		if socket.SetDeadline(until) != nil {
			break
		}
		if n, err := socket.WriteToUDP(frame, server); err != nil || n != len(frame) {
			break
		}
		for time.Now().Before(until) && ctx.Err() == nil {
			n, from, err := socket.ReadFromUDP(buf[:])
			if err != nil {
				break
			}
			if !sameUDP(server, from) || !validChallenge(active, buf[:n], 4) || hex.EncodeToString(buf[20:36]) != start.WAN.Challenge {
				continue
			}
			if socket.SetDeadline(time.Time{}) == nil {
				return socket, hex.EncodeToString(buf[44:60]), nil
			}
			break
		}
	}
	socket.Close()
	return nil, "", errPublicProof
}
func (e *edgeClient) publicICE(ctx context.Context, f pilotFence, start pilotReply, c partyice.Config, prepared *preparedIPv4) (partyice.Config, error) {
	socket, proof := prepared.takeSocket(start)
	if socket == nil {
		var err error
		socket, proof, err = e.mapSocket(ctx, f, start)
		if err != nil {
			return c, err
		}
	}
	reply, err := e.pilotWait(ctx, f, pilotRequest{Action: "probe", Revision: start.Revision, MapReceipt: proof}, func(r pilotReply) bool {
		return r.Mode == "probing" && r.Attempt == start.Attempt && r.Revision == start.Revision && r.WAN != nil && r.WAN.Challenge == start.WAN.Challenge && r.WAN.Pair != nil && e.validMapping(*r.WAN.Pair)
	})
	if err != nil {
		socket.Close()
		return c, errPublicProof
	}
	c.Mode = partyice.Public
	c.MappedSocket = socket
	c.MappedPair = *reply.WAN.Pair
	c.VerifiedHairpin = c.MappedPair.ValidHairpin()
	peer := c.MappedPair.Peer.Addr()
	c.AllowRemoteIP = func(addr netip.Addr) bool { return addr == peer }
	return c, nil
}

const hairpinHeader = "X-Relay-Verified-Hairpin"
const hairpinProfile = "public-pair-v1"

func (e *edgeClient) validMapping(pair partyice.PublicPair) bool {
	return pair.Valid() || e.verifiedHairpin && e.cfg.peerOnly && e.peerRecovery && e.directWAN && e.autoPeer && !e.directLAN && pair.ValidHairpin()
}
