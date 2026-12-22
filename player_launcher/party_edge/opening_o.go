package main

import (
	partywss "90us.local/direct-party-wss"
	"context"
	"encoding/hex"
	"flag"
	"partyice"
	"time"
)

const openingHeader = "X-Relay-Opening-WSS"

var openingScore = flag.Bool("opening-wss-score", false, "compare mutually authorized temporary WSS against initial UDP before first installation")

type openingOffer struct {
	Attempt  string            `json:"attempt"`
	Internet *partyice.PeerTCP `json:"internet,omitempty"`
	Pin      string            `json:"pin,omitempty"`
	Endpoint string            `json:"endpoint,omitempty"`
	Key      string            `json:"key,omitempty"`
}
type openingRace struct {
	cancel   context.CancelFunc
	measured bool
	grade    chan partywss.Heartbeat
}

func (r *openingRace) close() { r.cancel() }
func (r *openingRace) useUDP(ctx context.Context, q *trialSamples) bool {
	wait := 75 * time.Millisecond
	if cost, ok := q.routingCost(); !ok || cost > 35*time.Millisecond {
		wait = 160 * time.Millisecond
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case h := <-r.grade:
		r.measured = h.Samples >= 4 && h.Late == 0 && time.Since(h.Last) <= 1800*time.Millisecond
		return q.preferUDP(h, time.Now())
	case <-ctx.Done():
		return true
	case <-timer.C:
		return true
	}
}
func (e *edgeClient) startOpening(parent context.Context, f pilotFence, start pilotReply) *openingRace {
	o := start.Opening
	var trial [16]byte
	if o == nil || start.LAN != nil || start.Mode != "probing" || start.Attempt == o.Attempt || !pilotMaterial(o.Attempt, trial[:]) || !e.validInternet(pilotReply{Internet: o.Internet}, f.node.Route.Member) || start.WAN != nil && o.Internet == nil {
		return nil
	}
	ctx, stop := context.WithTimeout(parent, 1400*time.Millisecond)
	r := &openingRace{cancel: stop, grade: make(chan partywss.Heartbeat, 1)}
	go func() { defer stop(); r.grade <- e.measureOpening(ctx, f, start) }()
	return r
}
func (e *edgeClient) measureOpening(ctx context.Context, f pilotFence, start pilotReply) partywss.Heartbeat {
	empty := partywss.Heartbeat{}
	original := start.Opening
	local, peer := e.cfg.Grant.Member, f.node.Route.Member
	listen := local < peer
	identity, pin, err := partywss.NewIdentity()
	if err != nil {
		return empty
	}
	cfg := partywss.Config{Identity: identity, Route: partywss.Route{Local: local, Peer: peer, Scope: start.Scope, Epoch: start.Epoch, Revision: start.Revision}}
	bind := "127.0.0.1:0"
	if tcp := original.Internet; tcp != nil {
		listen = local == tcp.Listener
		if listen {
			bind = tcp.Endpoint.String()
			cfg.Network = partywss.NetworkApproval{ListenIP: tcp.Endpoint.Addr(), AcceptFrom: tcp.ClientIP}
		} else {
			cfg.Network = partywss.NetworkApproval{DialPeer: tcp.Endpoint}
		}
	}
	offer := &pilotWSSOffer{Attempt: original.Attempt, Pin: hex.EncodeToString(pin[:])}
	var listener *partywss.Listener
	var conn *partywss.Conn
	for n := 0; n < 9; n++ {
		if n > 0 {
			select {
			case <-ctx.Done():
				return empty
			case <-time.After(25 * time.Millisecond):
			}
		}
		reply, err := e.pilotCall(ctx, f, pilotRequest{Action: "probe", Revision: start.Revision, Score: offer})
		o := reply.Opening
		if err != nil || reply.Mode != "probing" || reply.Revision != start.Revision || reply.Attempt != start.Attempt || o == nil || o.Attempt != original.Attempt || !sameInternet(o.Internet, original.Internet) {
			return empty
		}
		if o.Pin == "" || o.Key == "" {
			continue
		}
		var secret [32]byte
		var other partywss.Pin
		if !pilotMaterial(o.Key, secret[:]) || !pilotMaterial(o.Pin, other[:]) || other == pin {
			return empty
		}
		if listener != nil && (cfg.PairSecret != secret || cfg.PeerPin != other) {
			return empty
		}
		cfg.PairSecret, cfg.PeerPin = secret, other
		if listen {
			if o.Endpoint != "" {
				return empty
			}
			if listener == nil {
				listener, err = partywss.Listen(cfg, bind)
				if err != nil {
					return empty
				}
				defer listener.Close()
				offer.Endpoint = listener.URL()[len("wss://") : len(listener.URL())-len("/direct-party-v1")]
				if o.Internet != nil && offer.Endpoint != bind {
					return empty
				}
				continue
			}
			conn, err = listener.Accept(ctx)
		} else {
			if o.Endpoint == "" {
				continue
			}
			if o.Internet != nil {
				if o.Endpoint != o.Internet.Endpoint.String() {
					return empty
				}
			} else if _, ok := pilotWSSEndpoint(o.Endpoint); !ok {
				return empty
			}
			conn, err = partywss.Dial(ctx, cfg, "wss://"+o.Endpoint+"/direct-party-v1")
		}
		if err != nil || conn == nil {
			return empty
		}
		defer conn.Close()
		h := conn.OpeningSamples(ctx)
		select {
		case <-ctx.Done():
		case <-conn.Done():
		case <-time.After(18 * time.Millisecond):
		}
		return h
	}
	return empty
}
