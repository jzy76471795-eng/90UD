using System.Buffers.Binary;
using System.Diagnostics;
using System.Globalization;
using System.IO;
using System.IO.Pipes;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using Microsoft.Win32.SafeHandles;

namespace DNFLogin.Services;

public sealed class PythonRelayAuthorization(string endpoint,JsonElement grant,string certificatePem)
{
    public string Endpoint {get;}=endpoint;
    public JsonElement Grant {get;}=grant;
    public string CertificatePem {get;}=certificatePem;
    public override string ToString()=>"PythonRelayAuthorization (credentials redacted)";
}

// Shared by all workers in the launcher, so dual clients do not double the notices.
internal sealed class PartyPeerPolicy
{
    private readonly object gate = new();
    private long nextExhausted, nextUnavailable, nextMismatch, nextReconnecting, nextRecovered;
    internal const long NoticeIntervalMs = 60_000;

    // Before the confirmation field existed, only a non-default, supported
    // mode was evidence of an explicit choice. Never infer consent from junk.
    internal static bool NeedsChoice(string? mode, bool? confirmed, bool ipv6Confirmed = false) => mode switch
    {
        "local" => confirmed != true,
        "auto46" => confirmed != true || !ipv6Confirmed,
        "auto4" or "wan4" or "exactLAN" => confirmed == false,
        _ => true
    };

    internal static string EffectiveMode(string? mode, bool? confirmed, bool ipv6Confirmed = false)
        => NeedsChoice(mode, confirmed, ipv6Confirmed) ? "local" : mode!;

    internal static void AddArguments(ProcessStartInfo info, string? mode)
    {
        info.ArgumentList.Add("-peer-only");
        info.ArgumentList.Add("-report-keep");
        info.ArgumentList.Add("-pace-consent");
        info.ArgumentList.Add("-compact-signal-names");
        info.ArgumentList.Add("-material-recheck");
        info.ArgumentList.Add("-steady-large-proof");
        info.ArgumentList.Add("-spread-large-proof");
        // Preserve the game's unmodified reliable transmission on this update.
        info.Environment["NINETYUS_ACK_BATCH"]="0";
        info.Environment["NINETYUS_FIGHT_PAIR"]="0";
        info.Environment.Remove("NINETYUS_NATIVE_EVENTS_PIPE");
        if (mode is "auto4" or "auto46")
        {
            info.ArgumentList.Add("-direct-auto");
            if (mode == "auto46") info.ArgumentList.Add("-peer-ipv6");
        }
        else if (mode == "exactLAN") info.ArgumentList.Add("-direct-exact-lan-wss");
        else
        {
            info.ArgumentList.Add("-direct-same-host-pilot");
            if (mode == "wan4") info.ArgumentList.Add("-direct-public-udp");
            else if (mode == "local")
            {
                info.ArgumentList.Add("-direct-rediscovery-shadow");
                info.ArgumentList.Add("ordered-cut-auto-v1");
            }
        }
    }

    // A local control signal, never a recovery, a user message or a log record.
    internal static bool RetiresExhausted(string line) =>
        line is "edge path code=peer_exhausted_retired" or "edge path code=peer_exhausted_retired\r";

    internal bool TryNotice(string line, long now, out string code, out string message)
    {
        code = message = "";
        // BoundedLineAsync consumes LF but leaves the CR on Windows.
        if (line.EndsWith('\r')) line = line[..^1];
        lock (gate)
        {
            switch (line)
            {
                case "edge path code=peer_reconnecting":
                    if (now < nextReconnecting) return false;
                    nextReconnecting = now + NoticeIntervalMs;
                    code = "peer_reconnecting";
                    message = "与队友的直连暂时中断，正在自动重连。请稍候，无需退出游戏。";
                    return true;
                case "edge path code=peer_recovered":
                    if (now < nextRecovered) return false;
                    nextRecovered = now + NoticeIntervalMs;
                    code = "peer_recovered";
                    message = "与队友的直连已恢复。";
                    return true;
                case "edge path code=peer_retry_exhausted":
                    if (now < nextExhausted) return false;
                    nextExhausted = now + NoticeIntervalMs;
                    code = "peer_retry_exhausted";
                    message = "与一名队友的直连仍不可用，已停止本轮自动重试。服务器不会代转。请双方检查网络，恢复后手动重新组队。";
                    return true;
                case "edge path code=peer_unavailable":
                    if (now < nextUnavailable) return false;
                    nextUnavailable = now + NoticeIntervalMs;
                    code = "peer_unavailable";
                    message = "暂时无法与队友直连，服务器不会代转。请双方检查网络和组队设置。跨网可选“自动 IPv4”，或同意共享 IPv6 后选“自动 IPv4+IPv6”。下次启动游戏生效。";
                    return true;
                case "edge path code=peer_version_mismatch":
                    if (now < nextMismatch) return false;
                    nextMismatch = now + NoticeIntervalMs;
                    code = "peer_version_mismatch";
                    message = "队友之间的直连版本不兼容。请双方在方便时更新登录器，重新启动游戏后再组队。";
                    return true;
                default:
                    return false;
            }
        }
    }
}

// The DLL pins the launcher's PID+creation time. Its private pipe outlives the
// network worker and returns an empty required view throughout recovery.
public sealed class PythonPartyRelay : IDisposable
{
    private Process? process;
    private readonly string executable,runtime,readyPath,caPath,imageHash;
    private readonly string partyPeerMode=PartyPeerPolicy.EffectiveMode(
        AppConfig.Settings.PartyPeerMode, AppConfig.Settings.PartyPeerChoiceConfirmed,
        AppConfig.Settings.PartyPeerIPv6Confirmed);
    private readonly Func<Task<PythonRelayAuthorization>>? renew;
    private readonly SemaphoreSlim workerGate=new(1,1);
    private readonly CancellationTokenSource stopped=new();
    private readonly TaskCompletionSource bound=new(TaskCreationOptions.RunContinuationsAsynchronously);
    private readonly long ownerCreated;
    private readonly int ownerPid;
    private int disposed,gamePid;
    private long gameCreated;
    private ulong exchangeSequence;
    private string localAckBoot = "", localAckEndpointDigest = "";
    private uint localAckMember;
    private long nextLocalAckMarkerPoll, lastLocalAckWindow;

    private NamedPipeServerStream? nativePipe;
    private readonly bool nativeEvents=Environment.GetEnvironmentVariable("NINETYUS_ENABLE_NATIVE_EVENTS")=="1";
    private byte[]? edgeEventName;
    private readonly object eventGate=new();
    private static readonly PartyPeerPolicy PeerPolicy = new();
    private readonly NativeRelayProofRecovery proofRecovery=new();
    public string PipeName {get;}
    public int ProcessId=>process?.Id??0;
    public long Created=>process?.StartTime.ToUniversalTime().ToFileTimeUtc()??0;
    public int PipeOwnerId=>ownerPid;
    public long PipeOwnerCreated=>ownerCreated;

    private PythonPartyRelay(string executable,string runtime,Func<Task<PythonRelayAuthorization>>? renew)
    {
        this.executable=Path.GetFullPath(executable);this.runtime=Path.GetFullPath(runtime);this.renew=renew;
        readyPath=Path.Combine(runtime,"party-relay-ready.json");caPath=Path.Combine(runtime,"party-relay-ca.pem");
        using var parent=Process.GetCurrentProcess();ownerPid=parent.Id;ownerCreated=parent.StartTime.ToUniversalTime().ToFileTimeUtc();
        PipeName=@"\\.\pipe\90us-relay-"+Convert.ToHexString(RandomNumberGenerator.GetBytes(16)).ToLowerInvariant();
        using var file=File.OpenRead(executable);imageHash=Convert.ToHexString(CompatHash.Stream(file));
    }
    private static async Task WriteAsync(Process child,object value,CancellationToken cancellation)
    {
        byte[] bytes=JsonSerializer.SerializeToUtf8Bytes(value);
        try{
            if(bytes.Length>32768)throw new InvalidOperationException("组队私有消息过大。");
            await child.StandardInput.BaseStream.WriteAsync(bytes,cancellation).ConfigureAwait(false);
            await child.StandardInput.BaseStream.WriteAsync(new byte[]{10},cancellation).ConfigureAwait(false);
            await child.StandardInput.BaseStream.FlushAsync(cancellation).ConfigureAwait(false);
        }finally{CryptographicOperations.ZeroMemory(bytes);}
    }
    private void RecordEvent(string kind,Process? child=null,string? detail=null,int knownPid=0)
    {
        // Bounded local diagnostics. Never record grants, frames, endpoints,
        // account data, or arbitrary exception messages.
        try{
            lock(eventGate){
                var directory=Path.GetDirectoryName(runtime)??runtime;
                Directory.CreateDirectory(directory);
                var path=Path.Combine(directory,"party-relay-events.jsonl");
                if(File.Exists(path)&&new FileInfo(path).Length>262144)
                    File.Move(path,path+".previous",true);
                int pid=knownPid;int? exit=null;
                try{if(child is not null){pid=child.Id;if(child.HasExited)exit=child.ExitCode;}}
                catch(InvalidOperationException){}
                File.AppendAllText(path,JsonSerializer.Serialize(new {at=DateTimeOffset.UtcNow,kind,pid,exit,detail})+Environment.NewLine);
            }
        }catch(IOException){}catch(UnauthorizedAccessException){}catch(InvalidOperationException){}
    }
    private async Task RecordWorkerErrorsAsync(Process child)
    {
        int pid=child.Id;
        var noticeSource = new object();
        try{
            while(!stopped.IsCancellationRequested){
                var line=await BoundedLineAsync(child.StandardError,stopped.Token).ConfigureAwait(false);
                if (PartyPeerPolicy.RetiresExhausted(line))
                {
                    if (ReferenceEquals(process,child) && !stopped.IsCancellationRequested)
                        LoginWindow.NotifyPeerPath("peer_exhausted_retired", "", gamePid, noticeSource);
                    continue;
                }
                if (ReferenceEquals(process,child) && !stopped.IsCancellationRequested &&
                    PeerPolicy.TryNotice(line,Environment.TickCount64,out var pathCode,out var message))
                {
                    RecordEvent("peer_path",detail:pathCode,knownPid:pid);
                    LoginWindow.NotifyPeerPath(pathCode, message, gamePid, noticeSource);
                    continue;
                }
                const string prefix="edge stopped code=";
                if(line.StartsWith(prefix,StringComparison.Ordinal)){
                    var code=line[prefix.Length..];
                    if(code.Length is >0 and <=48&&code.All(c=>c is >= 'a' and <= 'z'||c=='_'))
                        RecordEvent("worker_fault",detail:code,knownPid:pid);
                }
            }
        }catch(IOException){}catch(OperationCanceledException){}catch(ObjectDisposedException){}catch(InvalidOperationException){}
    }
    private void StopWorker(string reason="worker_replaced")
    {
        var child=process;process=null;exchangeSequence=0;
        if(child is null)return;
        RecordEvent(reason,child);
        try{child.StandardInput.Close();if(!child.WaitForExit(100)){child.Kill();child.WaitForExit(1000);}}
        catch(InvalidOperationException){}catch(System.ComponentModel.Win32Exception){}catch(IOException){}
        finally{child.Dispose();}
        try{File.Delete(readyPath);}catch(IOException){}catch(UnauthorizedAccessException){}
    }
    private void ConfigureLocalAckWorker(PythonRelayAuthorization authorization)
    {
        var grant = authorization.Grant;
        localAckBoot = "";
        localAckMember = 0;
        localAckEndpointDigest = "";
        nextLocalAckMarkerPoll = 0;
        if (grant.ValueKind != JsonValueKind.Object ||
            !grant.TryGetProperty("boot", out var boot) || boot.ValueKind != JsonValueKind.String ||
            !grant.TryGetProperty("member_id", out var member) ||
            member.ValueKind != JsonValueKind.Number || !member.TryGetUInt32(out uint workerMember))
            return;
        localAckBoot = boot.GetString() ?? "";
        localAckMember = workerMember;
        localAckEndpointDigest = Convert.ToHexString(SHA256.HashData(Encoding.UTF8.GetBytes(authorization.Endpoint))).ToLowerInvariant();
    }

    private object? GetLocalAckWindow(out long window)
    {
        window = 0;
        long tick = Environment.TickCount64;
        if (tick < nextLocalAckMarkerPoll || localAckMember == 0)
            return null;
        nextLocalAckMarkerPoll = tick + 500;
        try
        {
            return LocalNativeAckMarker.Read(Path.Combine(PythonLauncherPaths.LauncherDirectory, LocalNativeAckMarker.FileName),
                localAckBoot, localAckMember, localAckEndpointDigest, DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                lastLocalAckWindow, out window);
        }
        catch (InvalidOperationException) { return null; }
        catch (ArgumentException) { return null; }
    }

    private async Task StartWorkerAsync(PythonRelayAuthorization authorization)
    {
        if(string.IsNullOrWhiteSpace(authorization.CertificatePem))throw new InvalidOperationException("组队中继缺少可信服务器证书。");
        StopWorker();
        using var image=new FileStream(executable,FileMode.Open,FileAccess.Read,FileShare.Read);
        if(Convert.ToHexString(CompatHash.Stream(image))!=imageHash)throw new InvalidOperationException("组队中继程序已改变。");
        await File.WriteAllTextAsync(caPath,authorization.CertificatePem,stopped.Token).ConfigureAwait(false);
        var info=new ProcessStartInfo(executable){UseShellExecute=false,CreateNoWindow=true,WorkingDirectory=runtime,RedirectStandardInput=true,RedirectStandardOutput=true,RedirectStandardError=true};
        info.ArgumentList.Add("-mode");info.ArgumentList.Add("edge");info.ArgumentList.Add("-ready");info.ArgumentList.Add(readyPath);
        PartyPeerPolicy.AddArguments(info,partyPeerMode);
        edgeEventName=null;
        if(nativeEvents){
            edgeEventName=RandomNumberGenerator.GetBytes(16);
            info.Environment["NINETYUS_NATIVE_EVENTS_PIPE"]=NativeEventChannel.Path(edgeEventName);
        }
        foreach(var name in new[]{"TEMP","TMP","TMPDIR"})info.Environment[name]=runtime;
        foreach(var name in info.Environment.Keys.ToArray())if(name.StartsWith("USDOF_",StringComparison.OrdinalIgnoreCase)||name.StartsWith("DNF_PYTHON_",StringComparison.OrdinalIgnoreCase))info.Environment.Remove(name);
        var child=Process.Start(info)??throw new InvalidOperationException("组队中继程序未启动。");process=child;RecordEvent("worker_started",child);
        _=RecordWorkerErrorsAsync(child);
        try{
            await WriteAsync(child,new {grant=authorization.Grant,relay_url=authorization.Endpoint,ca_file=caPath,pipe_name=PipeName,parent_pid=ownerPid,parent_created=ownerCreated,parent_native_ipc=true},stopped.Token).ConfigureAwait(false);
            var timer=Stopwatch.StartNew();
            while(timer.Elapsed<TimeSpan.FromSeconds(8)){
                stopped.Token.ThrowIfCancellationRequested();
                if(child.HasExited)throw new IOException("组队中继连接暂不可用。");
                try{
                    using var doc=JsonDocument.Parse(await File.ReadAllTextAsync(readyPath,stopped.Token).ConfigureAwait(false));var value=doc.RootElement;
                    if(value.GetProperty("pid").GetInt32()!=child.Id||value.GetProperty("role").GetString()!="edge"||!value.GetProperty("native_pipe_ready").GetBoolean()||!value.GetProperty("parent_native_ipc").GetBoolean())throw new InvalidOperationException("组队中继启动身份不一致。");
                    if(gamePid!=0)await WriteAsync(child,new {game_pid=gamePid,game_created=gameCreated},stopped.Token).ConfigureAwait(false);
                    ConfigureLocalAckWorker(authorization);
                    RecordEvent("worker_ready",child);return;
                }catch(FileNotFoundException){}catch(JsonException){}catch(IOException){}
                await Task.Delay(50,stopped.Token).ConfigureAwait(false);
            }
            throw new IOException("组队中继连接超时。");
        }catch{StopWorker();throw;}
    }
    public static async Task<PythonPartyRelay> StartAsync(PythonRelayAuthorization authorization,string executable,string runtime,Func<Task<PythonRelayAuthorization>>? renew=null)
    {
        var lease=new PythonPartyRelay(executable,runtime,renew);
        try{
            lease.nativePipe=lease.CreatePipe();
            await lease.StartWorkerAsync(authorization).ConfigureAwait(false);
            _=lease.ServeNativeAsync();_=lease.SuperviseAsync();
            if(lease.nativeEvents)_=lease.ServeEventAddressAsync();
            return lease;
        }catch{lease.Dispose();throw;}
    }
    public async Task BindAsync(Process game)
    {
        await workerGate.WaitAsync(stopped.Token).ConfigureAwait(false);
        try{
            if(disposed!=0||game.HasExited||gamePid!=0){
                RecordEvent("bind_rejected",process,disposed!=0?"disposed":game.HasExited?"game_exited":"already_bound");
                throw new InvalidOperationException("组队中继绑定的游戏实例已失效。");
            }
            gamePid=game.Id;gameCreated=game.StartTime.ToUniversalTime().ToFileTimeUtc();
            bool restart=process is null||process.HasExited;
            if(!restart){
                try{await WriteAsync(process!,new {game_pid=gamePid,game_created=gameCreated},stopped.Token).ConfigureAwait(false);}
                catch(IOException){restart=true;}
                catch(InvalidOperationException){restart=true;}
            }
            if(restart){
                RecordEvent("prebind_worker_recovery",process);
                StopWorker("prebind_worker_retired");
                if(renew is null)throw new IOException("组队启动恢复需要新的认证授权。");
                var authorization=await renew().ConfigureAwait(false);
                stopped.Token.ThrowIfCancellationRequested();
                if(!GameAlive())throw new InvalidOperationException("组队恢复期间游戏实例已退出。");
                // The restarted worker receives this exact owned Game identity
                // in StartWorkerAsync; never replay the old single-use grant.
                await StartWorkerAsync(authorization).ConfigureAwait(false);
            }
            RecordEvent("game_bound",process);
            bound.TrySetResult();
        }finally{workerGate.Release();}
    }
    public void Configure(ProcessStartInfo injector)
    {
        if(disposed!=0)throw new InvalidOperationException("组队中继进程已失效。");
        injector.Environment["USDOF_RELAY_PIPE"]=PipeName;
        injector.Environment["USDOF_RELAY_OWNER_PID"]=ownerPid.ToString(CultureInfo.InvariantCulture);
        injector.Environment["USDOF_RELAY_OWNER_CREATED"]=ownerCreated.ToString(CultureInfo.InvariantCulture);
    }
    private bool GameAlive()
    {
        try{using var game=Process.GetProcessById(gamePid);return !game.HasExited&&game.StartTime.ToUniversalTime().ToFileTimeUtc()==gameCreated;}
        catch(ArgumentException){return false;}catch(InvalidOperationException){return false;}catch(System.ComponentModel.Win32Exception){return false;}
    }
    private async Task SuperviseAsync()
    {
        try{
            await bound.Task.WaitAsync(stopped.Token).ConfigureAwait(false);int retry=1;
            while(!stopped.IsCancellationRequested&&GameAlive()){
                await Task.Delay(TimeSpan.FromSeconds(retry),stopped.Token).ConfigureAwait(false);
                await workerGate.WaitAsync(stopped.Token).ConfigureAwait(false);
                try{
                    if(process is not null&&!process.HasExited){retry=1;continue;}
                    StopWorker("worker_exited");
                    if(renew is null){retry=15;continue;}
                    var authorization=await renew().ConfigureAwait(false);
                    stopped.Token.ThrowIfCancellationRequested();
                    await StartWorkerAsync(authorization).ConfigureAwait(false);retry=1;
                }catch(Exception)when(!stopped.IsCancellationRequested){StopWorker();retry=Math.Min(15,retry*2);}
                finally{workerGate.Release();}
            }
        }catch(OperationCanceledException){}
    }
    [StructLayout(LayoutKind.Sequential)]private struct SecurityAttributes{public int Length;public IntPtr Descriptor;public int Inherit;}
    [DllImport("advapi32.dll",CharSet=CharSet.Unicode,SetLastError=true)]private static extern bool ConvertStringSecurityDescriptorToSecurityDescriptor(string text,uint revision,out IntPtr descriptor,out uint size);
    [DllImport("kernel32.dll")]private static extern IntPtr LocalFree(IntPtr memory);
    [DllImport("kernel32.dll",CharSet=CharSet.Unicode,SetLastError=true)]private static extern SafePipeHandle CreateNamedPipe(string name,uint open,uint mode,uint maximum,uint output,uint input,uint timeout,ref SecurityAttributes security);
    [DllImport("kernel32.dll",SetLastError=true)]private static extern bool GetNamedPipeClientProcessId(SafePipeHandle pipe,out uint pid);
    // Event discovery never consumes a snapshot sequence or writes to v1.
    private async Task ServeEventAddressAsync()
    {
        try{
            var token=stopped.Token;
            await bound.Task.WaitAsync(token).ConfigureAwait(false);
            await NativeEventChannel.ServeAsync(PipeName,gamePid,GameAlive,async () => {
                await workerGate.WaitAsync(token).ConfigureAwait(false);
                try{
                    if(edgeEventName is null || process is null || process.HasExited || !GameAlive())return null;
                    return NativeEventChannel.Describe(process,edgeEventName);
                }finally{workerGate.Release();}
            },token).ConfigureAwait(false);
        }catch(OperationCanceledException){}catch(ObjectDisposedException){}
         catch(Exception){RecordEvent("event_channel_unavailable");}
    }
    private NamedPipeServerStream CreatePipe() => CreateLocalPipe(PipeName);
    internal static NamedPipeServerStream CreateLocalPipe(string name)
    {
        if(!ConvertStringSecurityDescriptorToSecurityDescriptor("D:P(A;;GA;;;SY)(A;;GA;;;OW)",1,out var descriptor,out _))throw new IOException("组队私有管道权限失败。");
        try{
            var security=new SecurityAttributes{Length=Marshal.SizeOf<SecurityAttributes>(),Descriptor=descriptor};
            var handle=CreateNamedPipe(name,3|0x40000000|0x80000,8,1,16384,16384,100,ref security);
            if(handle.IsInvalid){handle.Dispose();throw new IOException("组队私有管道创建失败。");}
            return new NamedPipeServerStream(PipeDirection.InOut,true,false,handle);
        }finally{LocalFree(descriptor);}
    }
    private static byte[] ClosedReply(byte[] frame)
    {
        var result=new byte[64];frame.AsSpan(0,24).CopyTo(result);BinaryPrimitives.WriteUInt16LittleEndian(result.AsSpan(6),2);BinaryPrimitives.WriteUInt32LittleEndian(result.AsSpan(8),40);
        var body=frame.AsSpan(24);body[..4].CopyTo(result.AsSpan(24));body.Slice(20,4).CopyTo(result.AsSpan(28));body.Slice(8,8).CopyTo(result.AsSpan(32));BinaryPrimitives.WriteUInt32LittleEndian(result.AsSpan(56),1);
        return result;
    }
    private static async Task<string> BoundedLineAsync(StreamReader reader,CancellationToken cancellation)
    {
        var text=new char[4096];int used=0;
        while(used<text.Length){if(await reader.ReadAsync(text.AsMemory(used,1),cancellation).ConfigureAwait(false)==0)throw new EndOfStreamException();if(text[used]=='\n')return new string(text,0,used);used++;}
        throw new IOException("组队私有响应过大。");
    }
    private async Task<(byte[] Frame,Process? Worker,NativeRelayProofRecovery.Progress Progress)> ExchangeAsync(byte[] frame,CancellationToken cancellation)
    {
        // A healthy supervisor briefly owns this gate too. Wait within the
        // caller's single frame deadline; a transient lock is not revocation.
        await workerGate.WaitAsync(cancellation).ConfigureAwait(false);
        Process? used=null;
        try{
            used=process;
            if(used is null||used.HasExited)return (ClosedReply(frame),used,default);
            var sequence=++exchangeSequence;
            var nativeFrame = Convert.ToBase64String(frame);
            var localAck = GetLocalAckWindow(out long ackWindow);
            if (localAck is null)
                await WriteAsync(used, new { sequence, native_frame = nativeFrame }, cancellation).ConfigureAwait(false);
            else
            {
                await WriteAsync(used, new { sequence, native_frame = nativeFrame, local_native_ack = localAck },
                    cancellation).ConfigureAwait(false);

            }
            using var reply=JsonDocument.Parse(await BoundedLineAsync(used.StandardOutput,cancellation).ConfigureAwait(false));
            if (localAck is not null && reply.RootElement.TryGetProperty("local_native_ack_armed", out var armed)
                && armed.ValueKind == JsonValueKind.True)
                lastLocalAckWindow = ackWindow;
            if(reply.RootElement.GetProperty("sequence").GetUInt64()!=sequence)throw new IOException("组队私有响应序号错误。");
            var result=Convert.FromBase64String(reply.RootElement.GetProperty("native_frame").GetString()!);
            if(result.Length is <64 or >184||BinaryPrimitives.ReadUInt64LittleEndian(result.AsSpan(16))!=BinaryPrimitives.ReadUInt64LittleEndian(frame.AsSpan(16)))throw new IOException("组队私有响应长度错误。");
            NativeRelayProofRecovery.Progress progress=default;
            if(reply.RootElement.TryGetProperty("native_progress",out var report)&&report.ValueKind==JsonValueKind.Object
                &&report.TryGetProperty("routes",out var routes)&&routes.ValueKind==JsonValueKind.Number&&routes.TryGetUInt32(out uint mask)
                &&report.TryGetProperty("age_ms",out var age)&&age.ValueKind==JsonValueKind.Number&&age.TryGetUInt32(out uint ageMs))
                progress=new(mask,ageMs);
            return (result,used,progress);
        }catch(Exception error)when(!stopped.IsCancellationRequested){RecordEvent("native_exchange_failed",process,error.GetType().Name);StopWorker("native_exchange_stop");return (ClosedReply(frame),used,default);}
        finally{workerGate.Release();}
    }
    private async Task ServeNativeAsync()
    {
        try{
            await bound.Task.WaitAsync(stopped.Token).ConfigureAwait(false);
            while(!stopped.IsCancellationRequested&&GameAlive()){
                bool exchanged=false;string stage="accept";NamedPipeServerStream? pipe=null;Process? pipeWorker=null;bool trustedGame=false,pipeHadConfirmed=false,recoverProof=false;
                try{
                    pipe=nativePipe??=CreatePipe();
                    await pipe.WaitForConnectionAsync(stopped.Token).ConfigureAwait(false);
                    if(!GetNamedPipeClientProcessId(pipe.SafePipeHandle,out var pid)||pid!=gamePid||!GameAlive())throw new IOException("组队管道客户端身份错误。");
                    trustedGame=true;pipeWorker=process;
                    proofRecovery.ResetObservation();
                    ulong sequence=0;
                    while(!stopped.IsCancellationRequested){
                        stage="header";var header=new byte[24];await pipe.ReadExactlyAsync(header,stopped.Token).ConfigureAwait(false);sequence++;
                        stage="check_header";uint declared=BinaryPrimitives.ReadUInt32LittleEndian(header.AsSpan(8));
                        if(declared is <40 or >200)throw new IOException("组队管道长度无效。");
                        int size=(int)declared;
                        if(!header.AsSpan(0,4).SequenceEqual("RIPC"u8)||BinaryPrimitives.ReadUInt16LittleEndian(header.AsSpan(4))!=1||BinaryPrimitives.ReadUInt16LittleEndian(header.AsSpan(6))!=1||BinaryPrimitives.ReadUInt32LittleEndian(header.AsSpan(12))!=0||sequence==0||BinaryPrimitives.ReadUInt64LittleEndian(header.AsSpan(16))!=sequence||size is <40 or >200)throw new IOException("组队管道消息无效。");
                        stage="body";var frame=new byte[24+size];header.CopyTo(frame,0);await pipe.ReadExactlyAsync(frame.AsMemory(24),stopped.Token).ConfigureAwait(false);
                        stage="game";if(BinaryPrimitives.ReadUInt32LittleEndian(frame.AsSpan(24))!=gamePid||BinaryPrimitives.ReadInt64LittleEndian(frame.AsSpan(32))!=gameCreated)throw new IOException("组队管道游戏实例改变。");
                        stage="peers";int peers=BinaryPrimitives.ReadUInt16LittleEndian(frame.AsSpan(58));
                        if(peers>10||size!=40+16*peers)throw new IOException("组队原生快照座位长度无效。");
                        bool confirmed=false;
                        for(int i=0;i<peers;i++){
                            int offset=64+16*i;
                            uint state=BinaryPrimitives.ReadUInt32LittleEndian(frame.AsSpan(offset+8));
                            uint proof=BinaryPrimitives.ReadUInt32LittleEndian(frame.AsSpan(offset+12));
                            if(state>3||proof>1||proof==1&&state!=0)throw new IOException("组队原生快照确认无效。");
                            confirmed|=proof==1;
                        }
                        pipeHadConfirmed=confirmed;
                        using var deadline=CancellationTokenSource.CreateLinkedTokenSource(stopped.Token);deadline.CancelAfter(250);
                        long exchangeStarted=Environment.TickCount64;
                        stage="exchange";var result=await ExchangeAsync(frame,deadline.Token).ConfigureAwait(false);
                        if(result.Worker is not null&&!ReferenceEquals(pipeWorker,result.Worker)){
                            pipeWorker=result.Worker;
                            proofRecovery.ResetObservation();
                        }
                        stage="reply";await pipe.WriteAsync(result.Frame,deadline.Token).ConfigureAwait(false);await pipe.FlushAsync(deadline.Token).ConfigureAwait(false);
                        exchanged=true; // No synchronous success log on the proof-recovery path.
                        if(renew is not null&&result.Worker is not null&&proofRecovery.Observe(frame,result.Frame,Environment.TickCount64,result.Progress,exchangeStarted)){
                            recoverProof=true;break;
                        }
                    }
                }catch(IOException ex){if(trustedGame){
                    RecordEvent("native_pipe_closed",pipeWorker,stage+"_"+(exchanged?"active":"initial")+"_"+ex.GetType().Name+"_"+(ex.HResult&65535).ToString(CultureInfo.InvariantCulture));
                }}
                catch(OperationCanceledException)when(!stopped.IsCancellationRequested){RecordEvent("native_pipe_deadline",pipeWorker);}
                finally{
                    pipe?.Dispose();nativePipe=null;
                    // The DLL clears its real handshake evidence on pipe loss.
                    // Retire only the worker used by this authenticated pipe;
                    // a fresh authorization changes endpoints and causes Game
                    // to perform its actual handshake again. A late old-pipe
                    // callback cannot stop an already-replaced worker.
                    if(trustedGame&&(pipeHadConfirmed||recoverProof)&&pipeWorker is not null&&!stopped.IsCancellationRequested&&GameAlive()){
                        await workerGate.WaitAsync(stopped.Token).ConfigureAwait(false);
                        try{if(ReferenceEquals(process,pipeWorker))StopWorker(recoverProof?"native_proof_recovery":"native_pipe_lost");}
                        finally{workerGate.Release();}
                    }
                }
                await Task.Delay(50,stopped.Token).ConfigureAwait(false);
            }
        }catch(OperationCanceledException){}catch(ObjectDisposedException)when(stopped.IsCancellationRequested){}
    }
    public void Dispose()
    {
        if(Interlocked.Exchange(ref disposed,1)!=0)return;
        stopped.Cancel();nativePipe?.Dispose();
        if(workerGate.Wait(1000)){try{StopWorker();}finally{workerGate.Release();}}
        else _=Task.Run(async()=>{await workerGate.WaitAsync().ConfigureAwait(false);try{StopWorker();}finally{workerGate.Release();}});
    }
}
