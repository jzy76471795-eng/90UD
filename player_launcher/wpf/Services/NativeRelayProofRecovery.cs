using System.Buffers.Binary;

namespace DNFLogin.Services;

// Observes authenticated IPC only. A recovery requests a new authorization;
// it never creates or changes the native handshake evidence in a frame.
internal sealed class NativeRelayProofRecovery
{
    internal const long GraceMilliseconds=6000,CooldownMilliseconds=30000;
    internal const int MaximumAttempts=3;
    private const long ProgressFreshMilliseconds=2000,ExchangeDeadlineMilliseconds=250;

    internal readonly record struct Progress(uint Routes,uint AgeMilliseconds);
    private readonly record struct GameBinding(uint Pid,ulong Created,uint Actor,uint Socket,uint Context,ushort Port);
    private readonly record struct PeerRoute(uint Member,uint Actor,uint Key,uint Ip,ushort Port,ushort Local,ulong Scope,ulong Epoch);

    private readonly Dictionary<PeerRoute,long?> watched=[];
    private GameBinding binding;
    private long nextAttempt;
    internal int Attempts {get;private set;}

    internal void ResetObservation()
    {
        binding=default;
        watched.Clear();
    }

    internal bool Observe(ReadOnlySpan<byte> snapshot,ReadOnlySpan<byte> reply,long now,Progress progress=default,long exchangeStarted=-1)
    {
        if(now<0||!Header(snapshot,1)||!Header(reply,2)||snapshot.Length<64||reply.Length<64
            ||U64(snapshot,16)!=U64(reply,16)||U32(snapshot,24)!=U32(reply,24)
            ||U64(snapshot,32)!=U64(reply,32)||U32(snapshot,44)!=U32(reply,28))
            return Pause();
        var current=new GameBinding(U32(snapshot,24),U64(snapshot,32),U32(snapshot,28),U32(snapshot,40),U32(snapshot,44),U16(snapshot,56));
        uint count=U32(reply,60);
        int peers=U16(snapshot,58);
        if(binding!=current){binding=current;watched.Clear();}
        if(current.Actor is 0 or >=65535||current.Context==0||current.Socket is 0 or uint.MaxValue
            ||current.Pid==0||current.Created==0||current.Port==0||count==0||count>3||peers>10
            ||snapshot.Length!=64+16*peers||reply.Length!=64+40*count
            ||U32(reply,56)!=1||U64(reply,48)<=(ulong)now
            ||U64(snapshot,48)==0||U64(snapshot,48)!=U64(reply,40))
            return Pause();
        var expected=new PeerRoute[count];
        var keys=new HashSet<uint>();
        for(int i=0;i<count;i++){
            int offset=64+40*i;
            var route=new PeerRoute(U32(reply,offset),U32(reply,offset+4),U32(reply,offset+8),U32(reply,offset+12),
                U16(reply,offset+16),U16(reply,offset+18),U64(reply,offset+20),U64(reply,offset+28));
            if(route.Member==0||route.Actor is 0 or >=65535||route.Key==0||!keys.Add(route.Key)
                ||reply[offset+12]!=198||reply[offset+13] is not (18 or 19)
                ||route.Port==0||route.Local==0||route.Scope==0||route.Epoch==0||U32(reply,offset+36)!=0)return Pause();
            expected[i]=route;
        }
        var actual=new Dictionary<uint,(uint State,bool Confirmed)>();
        for(int i=0;i<peers;i++){
            int offset=64+16*i;uint key=U32(snapshot,offset+4),state=U32(snapshot,offset+8),proof=U32(snapshot,offset+12);
            if(key==0||state>3||proof>1||proof==1&&state!=0||!actual.TryAdd(key,(state,proof==1)))return Pause();
        }

        uint progressRoutes=0;
        long exchangeAge=now-exchangeStarted;
        if(exchangeStarted>=0&&exchangeAge>=0&&exchangeAge<=ExchangeDeadlineMilliseconds
            &&(progress.Routes>>expected.Length)==0&&progress.AgeMilliseconds+exchangeAge<ProgressFreshMilliseconds)
            progressRoutes=progress.Routes;

        foreach(var prior in watched.Keys.ToArray())
            if(Array.IndexOf(expected,prior)<0)watched.Remove(prior);
        bool recover=false;
        for(int index=0;index<expected.Length;index++){
            var route=expected[index];
            bool present=actual.TryGetValue(route.Key,out var peer);
            if(peer.Confirmed){
                watched[route]=null;
                continue;
            }
            if(!watched.TryGetValue(route,out var since))continue;
            // Native state stayed connected through a transient lease gap.
            // Recent gameplay in both directions confirms current forwarding
            // for the watchdog only. It cannot restore the handshake bit.
            if(present&&peer.State==0&&(progressRoutes&(1u<<index))!=0){
                watched[route]=null;
                continue;
            }
            watched[route]=since??now;
            recover|=since.HasValue&&now-since.Value>=GraceMilliseconds;
        }
        if(!recover||now<nextAttempt||Attempts>=MaximumAttempts)return false;
        Attempts++;nextAttempt=now+CooldownMilliseconds;
        Pause();
        return true;
    }

    private bool Pause(){foreach(var route in watched.Keys.ToArray())watched[route]=null;return false;}
    private static ushort U16(ReadOnlySpan<byte> value,int offset)=>BinaryPrimitives.ReadUInt16LittleEndian(value[offset..]);
    private static uint U32(ReadOnlySpan<byte> value,int offset)=>BinaryPrimitives.ReadUInt32LittleEndian(value[offset..]);
    private static ulong U64(ReadOnlySpan<byte> value,int offset)=>BinaryPrimitives.ReadUInt64LittleEndian(value[offset..]);
    private static bool Header(ReadOnlySpan<byte> value,ushort kind)=>value.Length>=24
        &&value[..4].SequenceEqual("RIPC"u8)&&BinaryPrimitives.ReadUInt16LittleEndian(value[4..])==1
        &&BinaryPrimitives.ReadUInt16LittleEndian(value[6..])==kind&&U32(value,8)==value.Length-24
        &&U32(value,12)==0&&U64(value,16)!=0;
}
