package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"testing"
	"time"

	partypayload "90us.local/direct-party-payload"
	"partyice"
)

func TestSignedPartySelectsVerifiedICEAndSendsActualDatagrams(t *testing.T) {
	h, client := directTLSFixture(t)
	fixture, nativeVersion := directFixtureParty(t, h)
	request := func(index int, req directSignalRequest) directSignalReply {
		t.Helper()
		local, other := fixture[index], fixture[1-index]
		req.Scope, req.Epoch = 81, 7
		req.Context, req.View, req.Peer = local.ctx, nativeVersion, other.grant.Member
		r := directSignedRequest(t, h.http.URL, directSignalPath, local.grant, req)
		return directExpectResponse(t, client, r, 2, http.StatusOK)
	}
	active := exerciseSignedPeerICE(t, fixture, request)
	if result := request(1, directSignalRequest{Action: "fallback", Revision: active.Revision}); result.Mode != "relay" || result.Revision <= active.Revision {
		t.Fatal("peer failure did not authorize a fresh relay generation")
	}
}

func exerciseSignedPeerICE(t *testing.T, fixture []directFixtureActor, request func(int, directSignalRequest) directSignalReply) directSignalReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	type side struct {
		agent  *partyice.Endpoint
		socket net.Conn
		grant  directSignalReply
		frames *partypayload.Pair
	}
	var sides [2]side
	first := request(0, directSignalRequest{Action: "probe"})
	attempt, err := hex.DecodeString(first.Attempt)
	if first.Mode != "probing" || err != nil || len(attempt) != 16 {
		t.Fatal("signed pair did not return a valid attempt")
	}

	for i := range sides {
		local, peer := fixture[i].grant.Member, fixture[1-i].grant.Member
		role := partyice.Controlling
		if i == 1 {
			role = partyice.Controlled
		}
		p := &sides[i]
		cfg := partyice.Config{Mode: partyice.Loopback, Role: role, Attempt: [16]byte(attempt), LocalMember: local, RemoteMember: peer}
		if first.LAN != nil {
			own := request(i, directSignalRequest{Action: "probe"})
			if own.LAN == nil || !own.LAN.Valid() {
				t.Fatal("approved LAN pair missing")
			}
			cfg.Mode = partyice.LAN
			cfg.ExactLAN = *own.LAN
			cfg.AllowRemoteIP = func(ip netip.Addr) bool { return ip == cfg.ExactLAN.Peer.Addr() }
		}
		p.agent, err = partyice.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer p.agent.Close()
		batch, err := p.agent.Gather(ctx)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(batch)
		if err != nil {
			t.Fatal(err)
		}
		var signal directICESignal
		if err := json.Unmarshal(data, &signal); err != nil {
			t.Fatal(err)
		}
		p.grant = request(i, directSignalRequest{Action: "probe", Revision: first.Revision, ICE: &signal})
	}
	sides[0].grant = request(0, directSignalRequest{Action: "probe"})
	var connectResults = make(chan error, 2)
	for i := range sides {
		p := &sides[i]
		data, err := json.Marshal(p.grant.ICE)
		if err != nil || p.grant.Receipt == "" || p.grant.Key == "" {
			t.Fatal("authorized ICE did not supply peer material")
		}
		batch, err := partyice.DecodeSignal(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			var connectErr error
			p.socket, connectErr = p.agent.Connect(ctx, batch)
			connectResults <- connectErr
		}()
	}
	for range sides {
		if err := <-connectResults; err != nil {
			t.Fatal(err)
		}
	}

	key, err := hex.DecodeString(sides[0].grant.Key)
	if err != nil || len(key) != 32 || sides[0].grant.Key != sides[1].grant.Key {
		t.Fatal("authorized peers did not share the same scoped key")
	}
	proofCtx, stopProof := context.WithCancel(ctx)
	defer stopProof()
	proofErr := make(chan error, 2)
	var proofResults [2]chan [16]byte
	for i := range sides {
		receipt, err := hex.DecodeString(sides[i].grant.Receipt)
		if err != nil || len(receipt) != 16 {
			t.Fatal("invalid own challenge")
		}
		proofResults[i] = make(chan [16]byte, 1)
		proof := partyUDPChallenge{
			attempt: [16]byte(attempt), key: [32]byte(key), revision: first.Revision,
			local: fixture[i].grant.Member, peer: fixture[1-i].grant.Member,
			ownReceipt: [16]byte(receipt),
		}
		go func(p *side, result chan [16]byte) { proofErr <- proof.prove(proofCtx, p.socket, result) }(&sides[i], proofResults[i])
	}
	var prepared directSignalReply
	for i, result := range proofResults {
		select {
		case realReceipt := <-result:
			prepared = request(i, directSignalRequest{Action: "verified", Revision: first.Revision, Receipt: hex.EncodeToString(realReceipt[:])})
		case err := <-proofErr:
			t.Fatalf("direct application proof stopped: %v", err)
		case <-ctx.Done():
			t.Fatal("direct application proof did not complete")
		}
	}
	if prepared.Mode != "installing" {
		t.Fatal("both actual proofs did not authorize installing")
	}
	stopProof()
	for range sides {
		<-proofErr
	}
	for i := range sides {
		sides[i].frames, err = partypayload.New([32]byte(key), partypayload.Route{
			Local: fixture[i].grant.Member, Peer: fixture[1-i].grant.Member,
			Scope: 81, Epoch: 7, Revision: prepared.Revision + 1,
		}, 1200)
		if err != nil {
			t.Fatal(err)
		}
		defer sides[i].frames.Close()
	}
	if response := request(0, directSignalRequest{Action: "installed", Revision: prepared.Revision}); response.Mode != "installing" {
		t.Fatal("single receiver activated direct")
	}
	active := request(1, directSignalRequest{Action: "installed", Revision: prepared.Revision})
	if active.Mode != "direct" || active.Revision != prepared.Revision+1 {
		t.Fatal("two installed receivers did not activate direct")
	}
	for i, size := range []int{8, 8192} {
		data := bytes.Repeat([]byte{byte(i + 4)}, size)
		frames, err := sides[i].frames.Encode(data)
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range frames {
			if _, err := sides[i].socket.Write(frame); err != nil {
				t.Fatal(err)
			}
		}
		other := &sides[1-i]
		if err := other.socket.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		var got []byte
		for got == nil {
			var buf [1201]byte
			n, err := other.socket.Read(buf[:])
			if err != nil {
				t.Fatal(err)
			}
			got, _ = other.frames.Decode(buf[:n], time.Now())
		}
		if !bytes.Equal(data, got) {
			t.Fatal("authorized peer carrier changed a native datagram")
		}
	}
	return active
}
