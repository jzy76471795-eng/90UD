package main
import("time";"testing")
func TestRc9OfflineRelayFence(t *testing.T) {
 v:=&service{}
 v.enablePeerOnly(true,true,true,true)
 if !v.peerOnly||v.directCutEnabled||v.orderedReliable||!v.independentControl||!v.directParty.autoPeer||!v.directParty.publicUDP{t.Fatal("peer only mode")}
 if v.mayOpenManagedUDP(nil,nil,time.Now()){t.Fatal("udp opened")}
 s:=&relaySession{}; s.grant.Member=1
 for _,udp:=range []bool{true,false}{
  if !v.blockNative(udp){t.Fatal("native ingress allowed")}
  for _,rev:=range []uint64{0,1}{
   p:=Packet{H:Header{Kind:1,Source:2,Target:1,PairRevision:rev},UDP:udp}
   if v.writeFrames(nil,s,p)!=errAttemptPath{t.Fatal("outbound admitted")}
  }
 }
 x:=v.peerOnlyStatus()
 if x["udp_in"]!=1||x["wss_in"]!=1||x["out"]!=4{t.Fatal("unexpected counts")}
}
