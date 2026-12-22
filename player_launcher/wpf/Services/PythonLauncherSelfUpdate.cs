#if PYTHON90
using System.Diagnostics;
using System.IO;
using System.IO.Pipes;
using System.Text.Json;

namespace DNFLogin.Services;

internal static class PythonLauncherSelfUpdate
{
    private const string WorkerVariable = "PY90_SIGNED_UPDATE_WORKER";
    private const string VerifyVariable = "PY90_SIGNED_UPDATE_VERIFY";
    private const string FailureFile = ".py90-launcher-update-failed.json";
    private static readonly TimeSpan RetryDelay = TimeSpan.FromMinutes(5);

    private sealed record Handoff(string Root, string Launcher, string Cache, string Job,
        int ParentPid, long ParentStartedAt, string Before, string Target,
        string Version, string Pvf, string Exe, string? ManagedID, string? PlanId);

    private sealed record Verification(string Pipe, string Target, string Pvf);

    private static string ConfiguredLauncher => Path.GetFullPath(
        Environment.GetEnvironmentVariable("PY90_LAUNCHER_EXE") ??
        Environment.ProcessPath ?? throw new InvalidOperationException("无法确定登录器位置。"));

    private static bool SamePath(string left, string right) =>
        string.Equals(Path.GetFullPath(left), Path.GetFullPath(right), StringComparison.OrdinalIgnoreCase);

    internal static bool RecentlyFailed(string root, string digest)
    {
        var path = Path.Combine(root, FailureFile);
        PythonUpdateTrust.NoLinks(path);
        if (!File.Exists(path) || new FileInfo(path).Length > 1024) return false;
        try
        {
            using var failure = JsonDocument.Parse(File.ReadAllBytes(path));
            var value = failure.RootElement;
            return value.GetProperty("launcher_sha256").GetString() == digest &&
                value.GetProperty("failed_utc").TryGetDateTime(out var at) && at <= DateTime.UtcNow &&
                DateTime.UtcNow - at < RetryDelay;
        }
        catch (Exception error) when (error is JsonException or KeyNotFoundException or InvalidOperationException)
        { return false; }
    }

    internal static void Schedule(string root, string launcher, string cache, string job,
        string target, string version, string pvf, string exe, string? managedID=null, string? planId=null)
    {
        root = Path.GetFullPath(root);
        launcher = Path.GetFullPath(launcher);
        ValidatePaths(root, launcher, cache, job);
        using var parent = Process.GetCurrentProcess();
        var executable = parent.MainModule?.FileName ?? throw new InvalidOperationException("无法启动签名更新助手。");
        var handoff = new Handoff(root, launcher, cache, job, parent.Id, parent.StartTime.ToUniversalTime().Ticks,
            PythonUpdateTrust.Hash(launcher), target, version, pvf, exe, managedID, planId);
        var start = NewProcess(executable, root);
        start.Environment[WorkerVariable] = JsonSerializer.Serialize(new {
            root = handoff.Root, launcher = handoff.Launcher, cache = handoff.Cache, job = handoff.Job,
            pid = handoff.ParentPid, started = handoff.ParentStartedAt, before = handoff.Before,
            launcher_sha256 = handoff.Target, version = handoff.Version, pvf_sha256 = handoff.Pvf, exe_sha256 = handoff.Exe,
            managed_id = handoff.ManagedID, plan_id = handoff.PlanId
        });
        using var worker = Process.Start(start) ?? throw new InvalidOperationException("无法启动签名更新助手。");
    }

    // Run from the already installed managed host, before the normal UI or game login.
    internal static bool TryHandleStartup(out int status)
    {
        status = 0;
        var worker = Environment.GetEnvironmentVariable(WorkerVariable);
        var verify = Environment.GetEnvironmentVariable(VerifyVariable);
        if (worker is null && verify is null) return TryManualPair(out status);
        Environment.SetEnvironmentVariable(WorkerVariable, null);
        Environment.SetEnvironmentVariable(VerifyVariable, null);
        try
        {
            using var message = JsonDocument.Parse(worker ?? verify!);
            var value = message.RootElement;
            string Text(string key) => value.GetProperty(key).GetString() ?? throw new InvalidOperationException();
            if (worker is not null)
                RunWorker(new Handoff(Text("root"), Text("launcher"), Text("cache"), Text("job"),
                    value.GetProperty("pid").GetInt32(), value.GetProperty("started").GetInt64(), Text("before"),
                    Text("launcher_sha256"), Text("version"), Text("pvf_sha256"), Text("exe_sha256"),
                    value.GetProperty("managed_id").GetString(), value.GetProperty("plan_id").GetString()));
            else
                VerifyStartedLauncher(new Verification(Text("pipe"), Text("launcher_sha256"), Text("pvf_sha256")));
        }
        catch (Exception error)
        {
            status = 1;
            ClientDiagnostics.Append(LauncherPackage.ConfigurationDirectory, "launcher-update.log",
                "签名更新助手退出 " + error.GetType().Name + " HResult=" + error.HResult);
        }
        return true;
    }

    private const string ManualFolder = "90US-1.5.40";
    // A separate launcher in a child directory owns the transaction. Never ask the installed L helper to overwrite itself.
    private static bool TryManualPair(out int status)
    {
        status = 0;
        var source = Path.GetDirectoryName(ConfiguredLauncher)!;
        if (!String.Equals(Path.GetFileName(source),ManualFolder,StringComparison.OrdinalIgnoreCase)) return false;
        try
        {
            var root=Directory.GetParent(source)!.FullName;
            if (!SamePath(ConfiguredLauncher,Path.Combine(source,PythonManagedRelease.LauncherName)))
                throw new InvalidOperationException("请使用升级目录内的原名登录器。");
            using var mutex=new System.Threading.Mutex(true,LauncherPackage.MutexName,out bool created);
            if (!created) throw new InvalidOperationException("请先关闭原登录器。");
            try
            {
                if (System.Windows.MessageBox.Show("将核对上一级游戏目录，仅更新登录器和签名清单。请先关闭游戏。是否继续？\n"+root,
                    "90US 1.5.40 手动更新",System.Windows.MessageBoxButton.YesNo,System.Windows.MessageBoxImage.Question)!=System.Windows.MessageBoxResult.Yes) return true;
                using var api=PythonClientLauncher.CreateApi();
                // Keep the L metadata binding separate from the actual frozen DFO file check.
                var stage=new PythonStage3{ExeSha256="14b85f7e4325ef2d3c7a420740a88ef16bdd1c8f5bcda97044cc630139a56634",PvfSha256=PythonManagedRelease.RetainedFiles["Script.pvf"],
                    ChannelHost="",PvfProfile="",LaunchArgument=""};
                ApplyManualPair(root,source,PythonResourceUpdater.CacheDirectory,api.UpdateCertificatePem,stage);
                System.Windows.MessageBox.Show("已核对更新，请从游戏目录启动原位置的登录器。","90US 1.5.40");
            }
            finally {mutex.ReleaseMutex();}
        }
        catch(Exception e)
        {
            status=1;
            System.Windows.MessageBox.Show("更新未确认，请保留升级目录，关闭游戏后重试。若仍失败，请核对原版和完整升级包。"+
                (e is InvalidOperationException ? "\n"+e.Message : ""),"90US 1.5.40");
        }
        return true;
    }

    internal static void ApplyManualPair(string root,string source,string cache,string pem,PythonStage3 stage,Action? confirm=null)
    {
        const string previousApp="d54e2a912aba09f04ed47bab524218212ff4131284ee75c12485c889826e8a0f",previousManifest="269f9aa4012a3625e61b157ccf2058082a42f8d7600b83ee9edaf4efac3a7f3a";
        const string app=PythonManagedRelease.LauncherName,meta=PythonUpdateTrust.ManifestName;
        PythonUpdateTrust.NoLinks(root);
        PythonUpdateTrust.NoLinks(source);
        if (!String.Equals(Path.GetFullPath(source),Path.Combine(root,ManualFolder),StringComparison.OrdinalIgnoreCase))
            throw new InvalidOperationException("请将升级文件夹放在游戏根目录内。");
        using var gate=PythonUpdateTransaction.Lock(root,cache);
        PythonUpdateTransaction.RecoverLocked(root,cache);
        PythonManagedRelease.RequireConfiguredIfOrdered(root,cache);
        var launcher=Path.Combine(root,app);
        var manifest=Path.Combine(root,meta);
        var next=Path.Combine(source,app);
        var receipt=Path.Combine(source,meta);
        foreach(var path in new[]{launcher,manifest,next,receipt,Path.Combine(root,"DFO.exe")}) PythonUpdateTrust.NoLinks(path);
        if(PythonResourceUpdater.ClientIsRunning(root))throw new InvalidOperationException("请先退出游戏。");
        var appHash=PythonUpdateTrust.Hash(next);
        var metaHash=PythonUpdateTrust.Hash(receipt);
        if(new FileInfo(receipt).Length>2*1024*1024||appHash==previousApp)
            throw new InvalidOperationException("升级包与目标版本不符。");
        using(var doc=JsonDocument.Parse(File.ReadAllBytes(receipt)))
        {
            var payload=PythonUpdateTrust.Verify(doc.RootElement,pem,"resources");
            var files=payload.GetProperty("files").EnumerateArray().ToDictionary(r=>r.GetProperty("path").GetString()!,r=>r.GetProperty("sha256").GetString(),StringComparer.Ordinal);
            var names=payload.GetProperty("members").EnumerateArray().Select(x=>x.GetString()!).ToArray();
            if(payload.GetProperty("schema").GetInt32()!=3 || payload.GetProperty("pvf_sha256").GetString()!=stage.PvfSha256 ||
               payload.GetProperty("exe_sha256").GetString()!=stage.ExeSha256 || files.Count!=14 || names.Length!=14 ||
               !new HashSet<string>(names,StringComparer.Ordinal).SetEquals(files.Keys) || files[app]!=appHash ||
               PythonManagedRelease.RetainedFiles.Any(r=>files[r.Key]!=r.Value))
                throw new InvalidOperationException("升级包须保留原有 13 件资源。");
        }
        void VerifyComponents()
        {
            if(PythonUpdateTrust.Hash(Path.Combine(root,"DFO.exe"))!=PythonLauncherApi.FrozenExeSha256) throw new InvalidOperationException("游戏主程序不配套。");
            PythonClientLauncher.ValidateRetainedFiles(root);
            PythonClientLauncher.ValidateComponents(root);
        }
        void Check()
        {
            VerifyComponents();
            if (PythonUpdateTrust.Hash(launcher)!=appHash || PythonUpdateTrust.Hash(manifest)!=metaHash ||
                !PythonManagedRelease.TryValidateManualPackage(root,launcher,pem,stage))
                throw new InvalidOperationException("安装后签名清单不匹配。");
            confirm?.Invoke();
        }
        if(PythonUpdateTrust.Hash(launcher)==appHash && PythonUpdateTrust.Hash(manifest)==metaHash){Check();return;}
        if(PythonUpdateTrust.Hash(launcher)!=previousApp || PythonUpdateTrust.Hash(manifest)!=previousManifest)
            throw new InvalidOperationException("原登录器或清单已变动，请先核对 1.5.39 原件。");
        VerifyComponents();
        var filesToInstall=new Dictionary<string,string>{{meta,receipt},{app,next}};
        var old=new Dictionary<string,string?>{{app,previousApp},{meta,previousManifest}};
        PythonUpdateTransaction.ApplyLocked(root,cache,filesToInstall,Check,()=>PythonResourceUpdater.ClientIsRunning(root),expectedBefore:old);
    }


    private static ProcessStartInfo NewProcess(string executable, string root) =>
        new(executable) { WorkingDirectory = root, UseShellExecute = false, CreateNoWindow = true };

    private static void ValidatePaths(string root, string launcher, string cache, string job)
    {
        if (!SamePath(root, PythonLauncherPaths.LauncherDirectory) ||
            !SamePath(launcher, ConfiguredLauncher) ||
            !SamePath(Path.GetDirectoryName(launcher)!, root) ||
            !SamePath(cache, PythonResourceUpdater.CacheDirectory) ||
            !SamePath(Path.GetDirectoryName(job)!, cache) ||
            !Guid.TryParseExact(Path.GetFileName(job), "N", out _))
            throw new InvalidOperationException("签名更新路径无效。");
        PythonUpdateTrust.NoLinks(launcher);
        PythonUpdateTrust.NoLinks(job);
    }

    private static void WaitForParent(Handoff update)
    {
        Process parent;
        try { parent = Process.GetProcessById(update.ParentPid); }
        catch (ArgumentException) { return; }
        using (parent)
        {
            if (parent.StartTime.ToUniversalTime().Ticks != update.ParentStartedAt) return;
            if (!parent.WaitForExit(60000)) throw new InvalidOperationException("等待原登录器退出超时。");
        }
    }

    private static void WaitForLauncherFile(string launcher)
    {
        var until = Stopwatch.StartNew();
        while (true)
        {
            try
            {
                using var file = new FileStream(launcher, FileMode.Open, FileAccess.ReadWrite, FileShare.None);
                return;
            }
            catch (IOException error) when ((error.HResult & 0xffff) is 32 or 33 && until.Elapsed < TimeSpan.FromSeconds(10))
            {
                Thread.Sleep(100);
            }
        }
    }

    private static void RunWorker(Handoff update)
    {
        ValidatePaths(update.Root, update.Launcher, update.Cache, update.Job);
        WaitForParent(update);
        using var instance = new Mutex(false, LauncherPackage.MutexName);
        try
        {
            if (!instance.WaitOne(0))
            {
                PythonResourceUpdater.CleanDownload(update.Job);
                return;
            }
        }
        catch (AbandonedMutexException) { }
        var restart = false;
        try
        {
            if (PythonUpdateTrust.Hash(update.Launcher) != update.Before)
                throw new InvalidOperationException("当前登录器在下载期间发生变化。");
            restart = true;
            WaitForLauncherFile(update.Launcher);
            var cert = LauncherPackage.Current!.CertificatePem;
            if (update.ManagedID is null)
                PythonResourceUpdater.ApplyCombined(update.Root, update.Launcher, update.Cache, update.Job,
                    update.Pvf, update.Exe, update.Version, update.Target, cert,
                    () => ConfirmNewLauncher(update));
            else
                ApplyCurrentRelease(update);
            TryDeleteFailure(update.Root);
            ClientDiagnostics.Append(LauncherPackage.ConfigurationDirectory, "launcher-update.log",
                "签名更新已提交 " + update.Version + " " + update.Target);
        }
        catch (Exception error)
        {
            if (restart)
            {
                RecordFailure(update.Root, update.ManagedID ?? update.Target);
                restart = File.Exists(update.Launcher) && PythonUpdateTrust.Hash(update.Launcher) == update.Before;
            }
            ClientDiagnostics.Append(LauncherPackage.ConfigurationDirectory, "launcher-update.log",
                "签名更新未完成 " + error.GetType().Name + " HResult=" + error.HResult + " " + error.Message);
            if (!restart)
            {
                if (update.ManagedID is not null)
                    System.Windows.MessageBox.Show("签名更新未完成。请从官方入口获取最新完整修复包。",
                        "90US 客户端修复", System.Windows.MessageBoxButton.OK, System.Windows.MessageBoxImage.Warning);
                throw;
            }
        }
        finally
        {
            instance.ReleaseMutex();
            instance.Dispose();
            PythonResourceUpdater.CleanDownload(update.Job);
        }
        if (restart)
        {
            using var launched = Process.Start(NewProcess(update.Launcher, update.Root))
                ?? throw new InvalidOperationException("请重新打开登录器。");
        }
    }

    private static void ApplyCurrentRelease(Handoff update)
    {
        using var api = PythonClientLauncher.CreateApi();
        var stage = api.MetaAsync().GetAwaiter().GetResult();
        using var updateLock = PythonUpdateTransaction.Lock(update.Root, update.Cache);
        var cursor = PythonManagedRelease.ReadApplied(update.Root, update.Cache);
        var release = api.CurrentClientReleaseAsync(stage, cursor).GetAwaiter().GetResult();
        if (release is null || release.ID != update.ManagedID || release.PlanId != update.PlanId || release.Status == "paused" ||
            release.LauncherSHA != update.Target || release.Pvf != update.Pvf || release.Exe != update.Exe)
            throw new InvalidOperationException("发布已切换或暂停，请重新检查更新。");
        release.InstallLocked(update.Root, update.Launcher, update.Cache, update.Job, mayReplaceLauncher: true,
            validateInstalled: () => ConfirmNewLauncher(update));
        release.MarkApplied(update.Root, update.Cache, update.Launcher);
    }

    private static void ConfirmNewLauncher(Handoff update)
    {
        var verification = new Verification("90US-Verify-" + Guid.NewGuid().ToString("N"), update.Target, update.Pvf);
        using var pipe = new NamedPipeServerStream(verification.Pipe, PipeDirection.In, 1, PipeTransmissionMode.Byte,
            PipeOptions.Asynchronous | PipeOptions.CurrentUserOnly);
        var start = NewProcess(update.Launcher, update.Root);
        start.Environment[VerifyVariable] = JsonSerializer.Serialize(new {
            pipe = verification.Pipe, launcher_sha256 = verification.Target, pvf_sha256 = verification.Pvf
        });
        using var process = Process.Start(start) ?? throw new InvalidOperationException("新版登录器未启动。");
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(40));
        try
        {
            pipe.WaitForConnectionAsync(timeout.Token).GetAwaiter().GetResult();
            var response = new byte[1];
            if (pipe.ReadAsync(response.AsMemory(), timeout.Token).AsTask().GetAwaiter().GetResult() != 1 || response[0] != 1)
                throw new InvalidOperationException("新版登录器或配套资源自检失败。");
        }
        catch (OperationCanceledException error)
        {
            throw new InvalidOperationException("新版登录器自检超时。", error);
        }
        finally
        {
            // The native single-file wrapper may exit before its managed child.
            // The child closes its read handles before acknowledging the check.
            if (!process.WaitForExit(5000))
            {
                try { process.Kill(entireProcessTree: true); }
                catch (InvalidOperationException) when (process.HasExited) { }
                process.WaitForExit();
            }
        }
    }

    private static void VerifyStartedLauncher(Verification verification)
    {
        using var pipe = new NamedPipeClientStream(".", verification.Pipe, PipeDirection.Out, PipeOptions.Asynchronous);
        pipe.Connect(8000);
        var root = PythonLauncherPaths.LauncherDirectory;
        if (PythonUpdateTrust.Hash(ConfiguredLauncher) != verification.Target ||
            !File.Exists(Path.Combine(root, "DFO.exe")) ||
            PythonUpdateTrust.Hash(Path.Combine(root, "Script.pvf")) != verification.Pvf)
            throw new InvalidOperationException("新版登录器与发布摘要不一致。");
        PythonClientLauncher.ValidateComponents(root);
        pipe.WriteByte(1);
        pipe.Flush();
    }

    private static void RecordFailure(string root, string target)
    {
        var path = Path.Combine(root, FailureFile);
        var temporary = path + "." + Guid.NewGuid().ToString("N");
        try
        {
            PythonUpdateTrust.NoLinks(path);
            PythonUpdateTransaction.Durable(temporary,
                JsonSerializer.SerializeToUtf8Bytes(new { launcher_sha256 = target, failed_utc = DateTime.UtcNow }));
            File.Move(temporary, path, true);
        }
        catch (IOException) { }
        catch (UnauthorizedAccessException) { }
        finally { if (File.Exists(temporary)) File.Delete(temporary); }
    }

    private static void TryDeleteFailure(string root)
    {
        try
        {
            var path = Path.Combine(root, FailureFile);
            PythonUpdateTrust.NoLinks(path);
            File.Delete(path);
        }
        catch (IOException) { }
        catch (UnauthorizedAccessException) { }
    }
}
#endif
