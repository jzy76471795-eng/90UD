using System.Buffers.Binary;
using System.Diagnostics;
using System.IO;
using System.IO.Pipes;
using System.Runtime.InteropServices;
using Microsoft.Win32.SafeHandles;
namespace DNFLogin.Services;

internal static class NativeEventChannel
{
    [DllImport("kernel32.dll",SetLastError=true)]
    private static extern bool GetNamedPipeClientProcessId(SafePipeHandle pipe,out uint pid);

    internal static string Path(byte[] id)
    {
        if(id.Length!=16)throw new ArgumentException("worker pipe id");
        return @"\\.\pipe\90us-relay-"+Convert.ToHexString(id).ToLowerInvariant();
    }

    internal static byte[] Describe(Process worker,byte[] id)
    {
        if(id.Length!=16)throw new ArgumentException("worker pipe id");
        byte[] frame=new byte[32];
        "NEV2"u8.CopyTo(frame);
        BinaryPrimitives.WriteInt32LittleEndian(frame.AsSpan(4),worker.Id);
        BinaryPrimitives.WriteInt64LittleEndian(frame.AsSpan(8),worker.StartTime.ToUniversalTime().ToFileTimeUtc());
        id.CopyTo(frame,16);
        return frame;
    }

    internal static async Task ServeAsync(string root,int game,Func<bool> alive,
        Func<Task<byte[]?>> current,CancellationToken cancel)
    {
        while(!cancel.IsCancellationRequested && alive()){
            try{
                using var pipe=PythonPartyRelay.CreateLocalPipe(root+"-events");
                await pipe.WaitForConnectionAsync(cancel).ConfigureAwait(false);
                if(!GetNamedPipeClientProcessId(pipe.SafePipeHandle,out var pid)||pid!=game||!alive())continue;
                var record=await current().ConfigureAwait(false);
                if(record is null||!alive())continue;
                using var limit=CancellationTokenSource.CreateLinkedTokenSource(cancel);
                limit.CancelAfter(350);
                await pipe.WriteAsync(record,limit.Token).ConfigureAwait(false);
                // Do not disconnect before the client has the full address.
                var receipt=new byte[1];
                await pipe.ReadAsync(receipt,limit.Token).ConfigureAwait(false);
            }catch(IOException){}catch(OperationCanceledException)when(!cancel.IsCancellationRequested){}
            finally { if(!cancel.IsCancellationRequested)await Task.Delay(30,cancel).ConfigureAwait(false); }
        }
    }
}
