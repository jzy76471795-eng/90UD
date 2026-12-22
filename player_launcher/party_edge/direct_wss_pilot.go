package main

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"time"

	partywss "90us.local/direct-party-wss"
)

const (
	pilotWSSHeader     = "X-Relay-Direct-WSS"
	pilotWSSProfile    = "wss-v1"
	pilotLANWSSProfile = "wss-exact-lan-v1"
)

func pilotWSSCapability(lan bool) string {
	if lan {
		return pilotLANWSSProfile
	}
	return pilotWSSProfile
}

func samePilotLANBinding(a, b pilotReply) bool {
	return a.LAN == nil && b.LAN == nil || a.LAN != nil && b.LAN != nil && *a.LAN == *b.LAN
}

var pilotWSSLoopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})

type pilotWSSKey struct{}

type pilotWSSOffer struct {
	Attempt  string `json:"attempt"`
	Pin      string `json:"pin"`
	Endpoint string `json:"endpoint,omitempty"`
}

func (e *edgeClient) pilotWSSFallback(ctx context.Context, f pilotFence, last pilotReply) pilotReply {
	if last.canRequestFallback() {
		reply, err := e.pilotCall(ctx, f, pilotRequest{OpeningCompared: last.openingCompared, Action: "fallback", Revision: last.Revision})
		if errors.Is(err, errPeerTerminal) {
			return reply
		}
		if err == nil && reply.Mode == "probing_wss" {
			return reply
		}
	}
	wait, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	reply, _ := e.pilotWait(wait, f, pilotRequest{Action: "probe"}, func(r pilotReply) bool {
		return r.Mode == "probing_wss"
	})
	return reply
}

func samePilotWSSAttempt(initial, next pilotReply) bool {
	return sameInternet(initial.Internet, next.Internet) && samePilotLANBinding(initial, next) && initial.Attempt != "" && initial.Attempt == next.Attempt &&
		initial.WSSBindingRevision != 0 && initial.WSSBindingRevision == next.WSSBindingRevision
}

func pilotWSSEndpoint(endpoint string) (netip.AddrPort, bool) {
	addr, err := netip.ParseAddrPort(endpoint)
	return addr, err == nil && addr.Addr() == pilotWSSLoopback && addr.Port() != 0 && addr.String() == endpoint
}

// The other peer can decline after a listener was published, for example
// if its TCP source port is busy. Do not wait out the entire lease in
// Accept/Dial while the signed pair is already using a service relay.
func (e *edgeClient) openPilotWSS(ctx context.Context, f pilotFence, start pilotReply, listener *partywss.Listener, cfg partywss.Config, endpoint string) (*partywss.Conn, error) {
	open, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(f.cadence(125 * time.Millisecond))
		defer ticker.Stop()
		for {
			select {
			case <-open.Done():
				return
			case <-ticker.C:
				current, err := e.pilotCall(open, f, pilotRequest{Action: "probe"})
				if errors.Is(err, errPeerTerminal) || errors.Is(err, errPilotPrior) || err == nil && (current.Mode != "probing_wss" ||
					current.Revision != start.Revision || !samePilotWSSAttempt(start, current)) {
					stop()
					return
				}
			}
		}
	}()
	var carrier *partywss.Conn
	var err error
	if listener != nil {
		carrier, err = listener.Accept(open)
	} else {
		carrier, err = partywss.Dial(open, cfg, "wss://"+endpoint+"/direct-party-v1")
	}
	stop()
	<-done
	return carrier, err
}

func (e *edgeClient) runPilotWSS(parent context.Context, f pilotFence, start pilotReply) (last pilotReply) {
	last = start
	var attempt [16]byte
	if !e.directWSSLab || start.Mode != "probing_wss" || start.Revision != start.WSSBindingRevision ||
		!pilotMaterial(start.Attempt, attempt[:]) || (start.LAN != nil) != (e.directLAN || e.autoPeer && start.LAN != nil) || !e.validInternet(start, f.node.Route.Member) {
		return last
	}
	ctx, cancel := context.WithDeadline(parent, start.until)
	defer cancel()
	identity, pin, err := partywss.NewIdentity()
	if err != nil {
		return last
	}
	parked := false
	saved := e.takeStream(f)
	if saved != nil {
		identity, pin = saved.identity, saved.pin
		defer func() {
			if !parked {
				saved.conn.Close()
			}
		}()
	}
	offer := pilotWSSOffer{Attempt: start.Attempt, Pin: hex.EncodeToString(pin[:])}
	describe := pilotRequest{Action: "probe", Revision: start.Revision, WSS: &offer}
	probe := pilotRequest{Action: "probe"}
	material, err := e.pilotWait(ctx, f, describe, func(r pilotReply) bool {
		return r.Mode == "probing_wss" && r.Revision == start.Revision &&
			samePilotWSSAttempt(start, r) && r.WSS != nil && r.Key != ""
	})
	if err != nil {
		return last
	}
	var secret [32]byte
	var peerPin partywss.Pin
	self, peer := e.cfg.Grant.Member, f.node.Route.Member
	listen := self < peer
	if start.Internet != nil {
		listen = start.Internet.Listener == self
	}
	if !pilotMaterial(material.Key, secret[:]) || !pilotMaterial(material.WSS.Pin, peerPin[:]) ||
		peerPin == pin || material.WSS.Attempt != start.Attempt ||
		(listen && material.WSS.Endpoint != "") {
		return last
	}
	cfg := partywss.Config{
		Route: partywss.Route{Local: self, Peer: peer, Scope: start.Scope, Epoch: start.Epoch,
			Revision: start.WSSBindingRevision},
		PairSecret: secret, Identity: identity, PeerPin: peerPin,
	}
	var listener *partywss.Listener
	bind := "127.0.0.1:0"
	if pair := start.LAN; pair != nil {
		prefixes, err := net.InterfaceAddrs()
		if err != nil || pair.Local.Addr() != e.directLANIP || !sameLocalNetwork(*pair, prefixes) {
			return last
		}
		bind = pair.Local.String()
		cfg.Network = partywss.NetworkApproval{
			ListenIP: pair.Local.Addr(), AcceptFrom: pair.Peer.Addr(), DialPeer: pair.Peer,
			ExactLocal: pair.Local, ExactPeer: pair.Peer,
		}
	}
	if tcp := start.Internet; tcp != nil {
		if listen {
			bind = tcp.Endpoint.String()
			cfg.Network = partywss.NetworkApproval{ListenIP: tcp.Endpoint.Addr(), AcceptFrom: tcp.ClientIP}
		} else {
			cfg.Network = partywss.NetworkApproval{DialPeer: tcp.Endpoint}
		}
	}
	resume := saved != nil && saved.peerPin == peerPin && saved.listen == listen && saved.network == cfg.Network && (!listen || bind == "127.0.0.1:0" || saved.endpoint == bind)
	if saved != nil && !resume {
		saved.conn.Close()
	}
	if listen && resume {
		offer.Endpoint = saved.endpoint
	} else if listen {
		listener, err = partywss.Listen(cfg, bind)
		if err != nil {
			return last
		}
		defer listener.Close()
		offer.Endpoint = listener.URL()[len("wss://") : len(listener.URL())-len("/direct-party-v1")]
		if (start.LAN != nil || start.Internet != nil) && offer.Endpoint != bind {
			return last
		}
	}
	waitRequest := probe
	if listen {
		waitRequest = describe
	}
	provedMaterial, err := e.waitMaterial(ctx, f, waitRequest, func(r pilotReply) bool {
		return !listen && !resume && start.fromActiveUDP && start.Internet == nil &&
			r.Mode == "probing_wss" && r.Revision == start.Revision && samePilotWSSAttempt(start, r) &&
			r.WSS != nil && r.WSS.Attempt == start.Attempt && r.WSS.Pin == material.WSS.Pin &&
			r.Key == material.Key && r.WSS.Endpoint == "" && r.Receipt == ""
	}, func(r pilotReply) bool {
		if r.Mode != "probing_wss" || r.Revision != start.Revision || !samePilotWSSAttempt(start, r) ||
			r.WSS == nil || r.WSS.Attempt != start.Attempt || r.WSS.Pin != material.WSS.Pin ||
			r.Key != material.Key || r.Receipt == "" {
			return false
		}
		if listen {
			return r.WSS.Endpoint == ""
		}
		if start.Internet != nil {
			return r.WSS.Endpoint == start.Internet.Endpoint.String()
		}
		if start.LAN != nil {
			return r.WSS.Endpoint == start.LAN.Peer.String()
		}
		_, approved := pilotWSSEndpoint(r.WSS.Endpoint)
		return approved
	})
	if err != nil {
		return last
	}
	var ownReceipt [16]byte
	if !pilotMaterial(provedMaterial.Receipt, ownReceipt[:]) {
		return last
	}
	var carrier *partywss.Conn
	endpoint := provedMaterial.WSS.Endpoint
	if listen {
		endpoint = offer.Endpoint
	}
	if resume {
		if endpoint != saved.endpoint || !time.Now().Before(saved.until) {
			return last
		}
		carrier = saved.conn
		rebind, stopRebind := context.WithTimeout(ctx, 1200*time.Millisecond)
		err = carrier.Rebind(rebind, cfg)
		stopRebind()
	} else {
		carrier, err = e.openPilotWSS(ctx, f, start, listener, cfg, provedMaterial.WSS.Endpoint)
	}
	if err != nil {
		return last
	}
	defer func() {
		if !parked {
			carrier.Close()
		}
	}()
	retain := *reuseWSS && e.cfg.peerOnly && (listener == nil || listener.Detach(carrier))
	if err := carrier.SendControl(provedMaterial.Receipt); err != nil {
		return last
	}
	received, err := carrier.ReceiveControl(ctx)
	var peerReceipt [16]byte
	if err != nil || !pilotMaterial(received, peerReceipt[:]) || peerReceipt == ownReceipt {
		return last
	}
	verified := pilotRequest{Action: "verified", Revision: start.Revision, Receipt: received}
	installing, err := e.pilotTransition(ctx, f, verified, func(r pilotReply) bool {
		return r.Mode == "installing_wss" && r.Revision == start.Revision+1 && samePilotWSSAttempt(start, r)
	})
	if err != nil {
		return last
	}
	last = installing
	waiting := partyWireRoute{node: f.node, revision: installing.Revision, mode: partyWireWaiting, until: installing.until, pilot: &f}
	if !e.installPartyWire(waiting) {
		return last
	}
	defer e.expirePilotRoute(&f)
	select {
	case <-carrier.Done():
		return last
	default:
	}
	installed := pilotRequest{Action: "installed", Revision: installing.Revision}
	active, err := e.pilotTransition(ctx, f, installed, func(r pilotReply) bool {
		return r.Mode == "direct_wss" && r.Revision == installing.Revision+1 && samePilotWSSAttempt(start, r)
	})
	if err != nil {
		return last
	}
	last = active
	queue := make(chan Packet, 16)
	route := partyWireRoute{node: f.node, revision: active.Revision, peerMedia: active.PeerMedia == peerMediaProfile, peerCompact: active.PeerCompact, peerReference: active.PeerReference, mode: partyWireDirectWSS,
		until: active.until, out: queue, pilot: &f}
	if !e.installPartyWire(route) {
		return last
	}
	if f.recovering {
		recoveryInstalled(parent)
		e.peerNotice(parent, f, "recovered")
	}
	connected, stop := context.WithCancel(parent)
	if retain {
		connected = context.WithValue(connected, retainStreamKey{}, true)
	}
	defer stop()
	var job *upgradeJob
	if e.peerRecovery {
		e.quality.established(f.node.Route.Member, partyWireDirectWSS, time.Now())
		job = newUpgrade(active.Revision, stop, carrier)
		job.measure = e.peerTrial && active.TrialQuality
		connected = context.WithValue(connected, upgradeKey{}, job)
		go job.run(e, parent, connected, f)
	}
	renewed := make(chan struct{})
	var renewErr error
	go func() {
		defer close(renewed)
		renewErr = e.refreshPilotWSS(connected, f, route, active, carrier)
		stop()
	}()
	_ = e.runPartyWSS(connected, carrier, route, queue)
	stop()
	<-renewed
	if errors.Is(renewErr, errRetiredFallback) {
		last.retiredFallback = true
	}
	if job != nil {
		if udp := <-job.result; udp.Revision != 0 {
			return udp
		}
	}
	if retain && parent.Err() != nil {
		parked = e.parkStream(f, &pendingOStream{conn: carrier, identity: identity, pin: pin, peerPin: peerPin, network: cfg.Network, endpoint: endpoint, listen: listen})
	}
	return last
}

func (e *edgeClient) refreshPilotWSS(ctx context.Context, f pilotFence, route partyWireRoute, active pilotReply, carrier *partywss.Conn) error {
	receipts := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			receipt, err := carrier.ReceiveControl(ctx)
			if err != nil {
				return
			}
			select {
			case receipts <- receipt:
			case <-ctx.Done():
				return
			}
		}
	}()
	// One control request per tick per peer. In a four-player party
	// this costs at most nine steady requests/s out of the shared twelve.
	interval := 250 * time.Millisecond
	if f.routes > 1 {
		interval = 350 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var sent, used, pending string
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			return errors.New("peer WSS receipt channel closed")
		case receipt := <-receipts:
			if receipt != sent && receipt != used {
				pending = receipt
			}
		case <-ticker.C:
			if !time.Now().Before(route.until) {
				return errors.New("peer WSS consent expired")
			}
			// Both replies carry the authenticated current route. A receipt
			// submission replaces the poll, it does not need a separate read.
			req := pilotRequest{Action: "probe"}
			if pending != "" {
				req = pilotRequest{Action: "consent", Revision: route.revision, Receipt: pending}
				pending = ""
			}
			current, err := e.pilotCall(e.renewContext(ctx, route.until), f, req)
			if e.retiredAfterRenew(active, current, err) {
				return errors.Join(err, errRetiredFallback)
			}
			if errors.Is(err, errPeerTerminal) || errors.Is(err, errPilotPrior) {
				return err
			}
			if err != nil {
				continue
			} // re-read current state; never loop on a stale proof
			if current.Mode == "direct" && current.Revision > route.revision && ctx.Value(upgradeKey{}) != nil {
				select {
				case <-ctx.Done():
				case <-time.After(min(time.Until(route.until), 1200*time.Millisecond)):
				}
				return nil
			}
			if current.PeerReference != active.PeerReference || current.PeerCompact != active.PeerCompact || current.PeerMedia != active.PeerMedia || current.Mode != "direct_wss" || current.Revision != route.revision || !samePilotWSSAttempt(active, current) {
				return errors.New("peer WSS consent crossed a route boundary")
			}
			e.refreshPeerBatch(route, current)
			if current.TownReady && e.quality.trialAllowed(f.node.Route.Member, time.Now()) {
				if job, ok := ctx.Value(upgradeKey{}).(*upgradeJob); ok {
					select {
					case job.ready <- current.RoomPhase:
					default:
					}
				}
			}
			if req.Action == "consent" {
				used = req.Receipt
			}
			if current.Receipt != "" && current.Receipt != sent {
				if err := carrier.SendControl(current.Receipt); err != nil {
					return err
				}
				sent = current.Receipt
			}
			if current.until.After(route.until) {
				route.until = current.until
				if !e.installPartyWire(route) {
					return errors.New("peer WSS renewal lost local authorization")
				}
			}
		}
	}
}
