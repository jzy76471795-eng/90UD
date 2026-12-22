package main

import (
	"net"
	"testing"
	"time"
)

func TestManagedRelayUDPCreditIsPerPairAndEndpoint(t *testing.T) {
	now := time.Now()
	oldConn, newConn := &net.UDPConn{}, &net.UDPConn{}
	edge := &edgeClient{
		udp: &edgeUDP{conn: oldConn, generation: "candidate-a", selected: true, verified: map[int]time.Time{
			64: now, 512: now, udpLargeProbeSize: now,
		}},
		nodes: map[uint32]*edgeRoute{
			2: {
				partyWire: partyWireRoute{revision: 8, mode: partyWireRelayUDP},
				managedUDPLease: managedUDPLease{revision: 8, generation: "candidate-a", conn: oldConn,
					until: now.Add(time.Second)},
			},
			3: {partyWire: partyWireRoute{revision: 8, mode: partyWireRelayUDP}},
		},
	}
	if edge.managedUDPDestinationLocked(2, 8, now) != oldConn ||
		edge.managedUDPDestinationLocked(3, 8, now) != nil ||
		edge.managedUDPDestinationLocked(2, 9, now) != nil {
		t.Fatal("a renewal escaped its peer or pair revision")
	}
	edge.udp.conn = newConn
	if edge.managedUDPDestinationLocked(2, 8, now) != nil {
		t.Fatal("scope-specific lease survived endpoint socket replacement")
	}
	edge.udp.conn = oldConn
	edge.udp.generation = "candidate-b"
	if edge.managedUDPDestinationLocked(2, 8, now) != nil {
		t.Fatal("scope-specific lease survived endpoint proof replacement")
	}
}
