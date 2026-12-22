#if PYTHON90
using System.Buffers.Binary;
using System.IO;
using System.Net.Security;
using System.Net.Sockets;
using System.Security.Authentication;
using System.Security.Cryptography;
using System.Security.Cryptography.X509Certificates;

namespace DNFLogin.Services;

// Game streams only. A new instance is required for each authenticated connection.
internal sealed class ProfileStream
{
    private readonly byte[]?[] slots = new byte[4][];
    private readonly uint[] ids = new uint[4];
    private uint applied;
    private static readonly SslApplicationProtocol Protocol = new("us90-profile-1");

    internal static bool Enabled(int port) => port != 7001 &&
        (Environment.GetEnvironmentVariable("NINETYUS_PROFILE_PORTS")??"").Split(',').Contains(port.ToString(System.Globalization.CultureInfo.InvariantCulture));

    internal static async Task<SslStream> OpenAsync(Stream remote,string host,CancellationToken token)
    {
        var tls=new SslStream(remote,false);
        using var limit=CancellationTokenSource.CreateLinkedTokenSource(token);
        limit.CancelAfter(TimeSpan.FromSeconds(5));
        try
        {
            await tls.AuthenticateAsClientAsync(new SslClientAuthenticationOptions {
                TargetHost=host, EnabledSslProtocols=SslProtocols.Tls12|SslProtocols.Tls13,
                CertificateRevocationCheckMode=X509RevocationMode.Online,
                ApplicationProtocols=new List<SslApplicationProtocol>{Protocol}
            },limit.Token).ConfigureAwait(false);
            if(tls.NegotiatedApplicationProtocol!=Protocol)throw new AuthenticationException("Game transport mismatch");
            return tls;
        }
        catch {tls.Dispose();throw;}
    }

    private static ushort U16(byte[] data,int at)=>BinaryPrimitives.ReadUInt16BigEndian(data.AsSpan(at));
    private static uint U32(byte[] data,int at)=>BinaryPrimitives.ReadUInt32BigEndian(data.AsSpan(at));

    private byte[] Restore(byte[] data,out int slot,out uint seq)
    {
        if(data.Length<=27)throw new InvalidDataException();
        slot=data[0];seq=U32(data,1);
        uint basis=U32(data,5);
        int size=U16(data,9);
        if(slot>=4 || seq==0 || seq!=applied+1 || size<128)throw new InvalidDataException();
        byte[] restored=new byte[size];
        int pos=27,cursor=0;
        if(basis==0)
        {
            if(data.Length-pos!=size)throw new InvalidDataException();
            Buffer.BlockCopy(data,pos,restored,0,size);
        }
        else
        {
            if(ids[slot]!=basis || slots[slot] is not byte[] old)throw new InvalidDataException();
            while(pos<data.Length)
            {
                if(data.Length-pos<3)throw new InvalidDataException();
                var kind=data[pos++];
                int length=U16(data,pos);pos+=2;
                if(length==0 || length>size-cursor)throw new InvalidDataException();
                if(kind==0 && length<=data.Length-pos)
                {
                    Buffer.BlockCopy(data,pos,restored,cursor,length);pos+=length;
                }
                else if(kind==1 && data.Length-pos>=2)
                {
                    int start=U16(data,pos);pos+=2;
                    if(length>old.Length-start)throw new InvalidDataException();
                    Buffer.BlockCopy(old,start,restored,cursor,length);
                }
                else throw new InvalidDataException();
                cursor+=length;
            }
            if(cursor!=size)throw new InvalidDataException();
        }
        if(!SHA256.HashData(restored).AsSpan(0,16).SequenceEqual(data.AsSpan(11,16)))throw new InvalidDataException();
        return restored;
    }

    internal async Task DownAsync(Stream remote,Stream local,CancellationToken ct)
    {
        var head=new byte[4];
        while(true)
        {
            int read=await remote.ReadAsync(head,ct).ConfigureAwait(false);
            if(read==0)return;
            await remote.ReadExactlyAsync(head.AsMemory(read),ct).ConfigureAwait(false);
            uint code=U32(head,0);
            int len=(int)(code&0x7fffffff);
            if(len<1 || len>65562)throw new InvalidDataException();
            var data=new byte[len];
            await remote.ReadExactlyAsync(data,ct).ConfigureAwait(false);
            if(code<=65536){await local.WriteAsync(data,ct).ConfigureAwait(false);continue;}
            if(code<0x80000000)throw new InvalidDataException();
            var bytes=Restore(data,out int slot,out uint seq);
            await local.WriteAsync(bytes,ct).ConfigureAwait(false);
            slots[slot]=bytes;ids[slot]=seq;
            Volatile.Write(ref applied,seq);
        }
    }

    internal async Task UpAsync(Stream local,Stream remote,CancellationToken ct)
    {
        var buffer=new byte[4102];
        uint last=0;
        while(true)
        {
            int n=await local.ReadAsync(buffer.AsMemory(6,4096),ct).ConfigureAwait(false);
            if(n==0)return;
            uint ack=Volatile.Read(ref applied);
            bool changed=ack!=last;
            int start=changed?0:4;
            BinaryPrimitives.WriteUInt16BigEndian(buffer.AsSpan(start),(ushort)(n|(changed?32768:0)));
            if(changed)BinaryPrimitives.WriteUInt32BigEndian(buffer.AsSpan(2),ack);
            await remote.WriteAsync(buffer.AsMemory(start,6+n-start),ct).ConfigureAwait(false);
            last=ack;
        }
    }

    internal async Task PumpAsync(NetworkStream local,SslStream remote,CancellationTokenSource lifetime)
    {
        var up=UpAsync(local,remote,lifetime.Token);
        var down=DownAsync(remote,local,lifetime.Token);
        var first=await Task.WhenAny(up,down).ConfigureAwait(false);
        if(first==up && up.IsCompletedSuccessfully)
        {
            try{await remote.ShutdownAsync().ConfigureAwait(false);}
            catch{lifetime.Cancel();throw;}
        }
        else lifetime.Cancel();
        try{await Task.WhenAll(up,down).ConfigureAwait(false);}
        finally{lifetime.Cancel();}
    }
}
#endif
