package main
import("time";"testing")
func TestRc9OfflineEdgeFence(t *testing.T) {
 n:=&edgeRoute{}; n.Route.Member=2
 e:=&edgeClient{nodes:map[uint32]*edgeRoute{2:n}}
 e.cfg.peerOnly=true
 e.cfg.Grant.Member=1
 e.managedRelayWire=true
 h:=Header{Kind:1, Source:2, Target:1}
 if e.legacyPartyWireLocked(h){t.Fatal("legacy admitted")}
 for index,mode:=range []partyWireMode{partyWireRelayUDP,partyWireRelayWSS,partyWireDirectUDP,partyWireDirectWSS}{
  p:=partyWireRoute{node:n,revision:uint64(index+1),mode:mode,until:time.Now().Add(time.Second),out:make(chan Packet,1)}
  if e.canQueueManagedRelay(p){t.Fatal("relay accepted")}
  if e.installPartyWire(p)!=(index>1){t.Fatal("unexpected decision")}
  q:=p;q.revision=1
  if index>1&&e.installPartyWire(q){t.Fatal("stale revision accepted")}
 }
}
