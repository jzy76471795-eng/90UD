package partyice

import (
	"context"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/stun/v4"
)

func TestPublicGatherUsesOnlyExplicitLocalSTUN(t *testing.T) {
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Uint64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			var data [1500]byte
			n, source, err := server.ReadFromUDP(data[:])
			if err != nil {
				return
			}
			var request stun.Message
			if stun.Decode(data[:n], &request) != nil || request.Type != stun.BindingRequest {
				continue
			}
			requests.Add(1)
			reply, err := stun.Build(stun.NewTransactionIDSetter(request.TransactionID), stun.BindingSuccess,
				&stun.XORMappedAddress{IP: net.IPv4(11, 31, 7, 42), Port: 42000})
			if err == nil {
				_, _ = server.WriteToUDP(reply.Raw, source)
			}
		}
	}()
	t.Cleanup(func() { server.Close(); <-done })
	c := cfg()
	c.Mode = Public
	c.STUN = []netip.AddrPort{netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(server.LocalAddr().(*net.UDPAddr).Port))}
	c.AllowRemoteIP = func(netip.Addr) bool { return false }
	c.GatherTimeout = 2 * time.Second
	endpoint := newTestEndpoint(t, c)
	signal, err := endpoint.Gather(context.Background())
	if err != nil || requests.Load() == 0 {
		t.Fatalf("injected loopback STUN did not produce an announced candidate (requests=%d): %v", requests.Load(), err)
	}
	for _, candidate := range signal.Candidates {
		// The mapping is a fabricated reply field; no socket connects to it.
		if candidate.Reflexive && candidate.Endpoint == netip.MustParseAddrPort("11.31.7.42:42000") {
			return
		}
	}
	t.Fatal("synthetic STUN mapping was not retained in the bounded candidate batch")
}
