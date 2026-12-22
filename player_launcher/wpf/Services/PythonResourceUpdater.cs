#if PYTHON90
using System.Diagnostics;
using System.IO;
using System.Net.Http;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using SharpCompress.Archives;

namespace DNFLogin.Services;

public sealed record PythonUpdateResult(string BackupDirectory,int InstalledFiles,bool LauncherRestartScheduled=false);

public static class PythonResourceUpdater
{
    private const string LauncherEntry = "90US 登录器.exe";
    private const long MaxDownload=32L*1024*1024*1024,MaxExpanded=64L*1024*1024*1024;
    public static string CacheDirectory => Directory.Exists(@"E:\codex") ? @"E:\codex\登录器缓存\updates" : Path.Combine(LauncherPackage.ConfigurationDirectory,"updates");
    public static Uri DownloadAddress(PythonPvfRelease release,bool hasValidExecutable)
    {
        var text=hasValidExecutable && !string.IsNullOrWhiteSpace(release.DownloadUrl) ? release.DownloadUrl : release.ClientDownloadUrl;
        if(string.IsNullOrWhiteSpace(text))throw new InvalidOperationException(hasValidExecutable ? "游戏资源需要更新，服务器暂未提供自动下载地址。请退出游戏和登录器，使用服主提供的完整更新包。" : "客户端文件不完整，服务器暂未提供整包下载地址。请向服主获取完整客户端。");
        return ValidateDownloadAddress(text);
    }
    public static Uri ValidateDownloadAddress(string text)=>PythonUpdateTrust.Https(text);
    private static string Hash(string path)=>PythonUpdateTrust.Hash(path);
    private static string Within(string root,string relative)=>PythonUpdateTrust.Within(root,relative);
    private static void NoLinks(string path)=>PythonUpdateTrust.NoLinks(path);
    // Protect individual L paths even if the new signed package changes one of them.
    private static readonly Dictionary<string,string> RetainedTargets =
        new(PythonManagedRelease.RetainedFiles, StringComparer.OrdinalIgnoreCase);

    private static bool ExistingRetainedFile(string root, string relative, string retained)
    {
        var path = Within(root, relative);
        NoLinks(path);
        FileAttributes attributes;
        try { attributes = File.GetAttributes(path); }
        catch (FileNotFoundException) { return false; }
        catch (DirectoryNotFoundException) { return false; }
        if ((attributes & (FileAttributes.Directory | FileAttributes.ReparsePoint)) != 0 || Hash(path) != retained)
            throw new InvalidOperationException("本地文件与本次保留版本不同，已停止覆盖。请先备份并核对：" + relative);
        return true;
    }

    // A newer target alone does not authorize replacing a local customization.
    // Accept an earlier signed inventory for this game executable or the L baseline.
    private static string? ProtectedBefore(string root, string relative, string target, string baseline, string exe, string? pem)
    {
        var path = Within(root, relative);
        NoLinks(path);
        FileAttributes attributes;
        try { attributes = File.GetAttributes(path); }
        catch (FileNotFoundException) { return null; }
        catch (DirectoryNotFoundException) { return null; }
        if ((attributes & (FileAttributes.Directory | FileAttributes.ReparsePoint)) != 0)
            throw new InvalidOperationException("资源位置已被占用，请先核对：" + relative);
        var hash = Hash(path);
        if (hash == target || hash == baseline) return hash;
        var receipt = Within(root, PythonUpdateTrust.ManifestName);
        NoLinks(receipt);
        if (!string.IsNullOrWhiteSpace(pem) && File.Exists(receipt))
        {
            using var input = File.OpenRead(receipt);
            if (input.Length is <= 0 or > PythonUpdateTrust.MaxManifestBytes * 4L / 3 + 4096)
                throw new InvalidOperationException("旧版资源回执大小异常，已停止覆盖。");
            using var envelope = JsonDocument.Parse(input);
            var inventory = PythonUpdateTrust.Verify(envelope.RootElement, pem, "resources");
            var schema = inventory.GetProperty("schema").GetInt32();
            if (schema == 3)
                PythonUpdateTrust.Fields(inventory,"schema","version","pvf_sha256","exe_sha256","files","members");
            else
                PythonUpdateTrust.Fields(inventory,"schema","version","pvf_sha256","exe_sha256","files");
            if (schema is 1 or 2 or 3 && inventory.GetProperty("exe_sha256").GetString() == exe)
            {
                var matches = inventory.GetProperty("files").EnumerateArray()
                    .Where(x => string.Equals(x.GetProperty("path").GetString(),relative,StringComparison.OrdinalIgnoreCase))
                    .Take(2).ToArray();
                if (matches.Length == 1 && matches[0].GetProperty("sha256").GetString() == hash &&
                    matches[0].GetProperty("bytes").GetInt64() == new FileInfo(path).Length &&
                    (!relative.Equals("Script.pvf",StringComparison.OrdinalIgnoreCase) ||
                     inventory.GetProperty("pvf_sha256").GetString() == hash))
                    return hash;
            }
        }
        throw new InvalidOperationException("本地资源不符合已知版本，已停止整批更新，请先备份核对：" + relative);
    }

    public static bool ClientIsRunning(string root)
    {
        foreach(var process in Process.GetProcessesByName("DFO"))
        using(process)
        {
            try {if(string.Equals(Path.GetDirectoryName(process.MainModule?.FileName),Path.GetFullPath(root),StringComparison.OrdinalIgnoreCase))return true;}
            catch(System.ComponentModel.Win32Exception){return true;}
            catch(InvalidOperationException){ }
        }
        return false;
    }
    public static async Task<PythonUpdateResult> UpdateAsync(Uri url,string clientRoot,string expectedPvf,string expectedExe,string originalLauncher,
        Action validateInstalled,IProgress<string>? progress=null,CancellationToken cancellation=default,HttpClient? suppliedClient=null,string? cacheDirectory=null,IReadOnlySet<string>? preservedRelativePaths=null,string? trustedCertificatePem=null,string? expectedVersion=null,string? expectedLauncher=null)
    {
        url=ValidateDownloadAddress(url.AbsoluteUri);
        if(expectedPvf.Length!=64||!expectedPvf.All(Uri.IsHexDigit))throw new InvalidOperationException("服务器发布的 PVF SHA256 无效，未下载。");
        expectedPvf=expectedPvf.ToLowerInvariant();
        clientRoot=Path.GetFullPath(clientRoot);NoLinks(clientRoot);
        if(ClientIsRunning(clientRoot))throw new InvalidOperationException("请先退出游戏，再更新客户端。");
        var cache=Path.GetFullPath(cacheDirectory??CacheDirectory);
        using(var updateLock=PythonUpdateTransaction.Lock(clientRoot,cache))
        {
            PythonUpdateTransaction.RecoverLocked(clientRoot,cache);
            var job=Path.Combine(cache,Guid.NewGuid().ToString("N"));Directory.CreateDirectory(job);
            var package=Path.Combine(job,"download.pkg");var extracted=Path.Combine(job,"extracted");Directory.CreateDirectory(extracted);
            bool handedOff = false;
            try {
            using var ownedClient=suppliedClient is null ? new HttpClient(new HttpClientHandler{SslProtocols=System.Security.Authentication.SslProtocols.None,UseProxy=false,UseCookies=false,AllowAutoRedirect=false}){Timeout=TimeSpan.FromMinutes(30)} : null;
            var http=suppliedClient??ownedClient!;
            progress?.Report("正在下载更新包…");
            using(var response=await PythonUpdateTrust.GetAsync(http,url,cancellation).ConfigureAwait(false))
            {
                if(!response.IsSuccessStatusCode)throw new InvalidOperationException($"更新包下载失败：HTTP {(int)response.StatusCode}。");
                var length=response.Content.Headers.ContentLength;
                if(length>MaxDownload)throw new InvalidOperationException("更新包超过允许大小。");
                await using var input=await response.Content.ReadAsStreamAsync(cancellation).ConfigureAwait(false);
                await using var output=new FileStream(package,FileMode.CreateNew,FileAccess.Write,FileShare.None,131072,true);
                var buffer=new byte[131072];long total=0;var last=DateTime.UtcNow;
                while(true)
                {
                    var read=await input.ReadAsync(buffer,cancellation).ConfigureAwait(false);if(read==0)break;
                    total+=read;if(total>MaxDownload)throw new InvalidOperationException("更新包超过允许大小。");
                    await output.WriteAsync(buffer.AsMemory(0,read),cancellation).ConfigureAwait(false);
                    if(DateTime.UtcNow-last>TimeSpan.FromMilliseconds(500)){progress?.Report(length>0?$"正在下载更新包… {total*100/length}%":"正在下载更新包…");last=DateTime.UtcNow;}
                }
                if(length.HasValue&&length.Value!=total)throw new InvalidOperationException("更新包下载不完整，原客户端未修改。");
                await output.FlushAsync(cancellation).ConfigureAwait(false);output.Flush(true);
            }
            if (expectedLauncher is not null)
            {
                var trusted = trustedCertificatePem ?? "";
                using (var input = File.OpenRead(package))
                using (var archive = ArchiveFactory.OpenArchive(input))
                {
                    var signed = VerifyInventory(archive.Entries.Take(100002).ToArray(), expectedPvf, expectedExe,
                        trusted, expectedVersion, expectedLauncher);
                    // Refuse known conflicts before scheduling a restart. Recheck at installation.
                    foreach (var entry in signed)
                        if (RetainedTargets.TryGetValue(entry.Key, out var retained))
                            ProtectedBefore(clientRoot,entry.Key,entry.Value.Hash,retained,expectedExe,trusted);
                }
                PythonLauncherSelfUpdate.Schedule(clientRoot, originalLauncher, cache, job,
                    expectedLauncher, expectedVersion!, expectedPvf, expectedExe);
                handedOff = true;
                return new PythonUpdateResult("", 0, LauncherRestartScheduled:true);
            }
            progress?.Report("正在安装资源并校验 PVF…");
            return await Task.Run(()=>ExtractAndApply(package,extracted,clientRoot,expectedPvf,originalLauncher,validateInstalled,progress,cancellation,preservedRelativePaths,cache,expectedExe,trustedCertificatePem,expectedVersion),cancellation).ConfigureAwait(false);
            } finally {
                if (!handedOff) CleanDownload(job);
            }
        }
    }
    internal static void CleanDownload(string job)
    {
        try { NoLinks(job); Directory.Delete(job, true); }
        catch (IOException) { }
        catch (UnauthorizedAccessException) { }
    }

    internal static void ApplyCombined(string root, string launcher, string cache, string job,
        string pvf, string exe, string version, string launcherSha, string pem, Action validate)
    {
        using var gate = PythonUpdateTransaction.Lock(root, cache);
        PythonUpdateTransaction.RecoverLocked(root, cache);
        var package = Path.Combine(job, "download.pkg");
        var extracted = Path.Combine(job, "extracted");
        NoLinks(package);
        NoLinks(extracted);
        ExtractAndApply(package, extracted, root, pvf, launcher, validate, null, CancellationToken.None,
            null, cache, exe, pem, version, launcherSha);
    }

    private static Dictionary<string,(long Bytes,string Hash)> VerifyInventory(IArchiveEntry[] entries,
        string pvf, string exe, string pem, string? version, string? expectedLauncher)
    {
        if (entries.Length > 100001) throw new InvalidOperationException("更新包文件过多。");
        var manifests = entries.Where(e => !e.IsDirectory &&
            string.Equals(e.Key, PythonUpdateTrust.ManifestName, StringComparison.OrdinalIgnoreCase)).ToArray();
        if (manifests.Length != 1 || manifests[0].Size <= 0 || manifests[0].Size > PythonUpdateTrust.MaxManifestBytes)
            throw new InvalidOperationException("资源包缺少有效的唯一签名清单。");
        using var stream = manifests[0].OpenEntryStream();
        using var envelope = JsonDocument.Parse(stream);
        var manifest = PythonUpdateTrust.Verify(envelope.RootElement, pem, "resources");
        PythonUpdateTrust.Fields(manifest, "schema", "version", "pvf_sha256", "exe_sha256", "files");
        if (manifest.GetProperty("schema").GetInt32() != (expectedLauncher is null ? 1 : 2) ||
            manifest.GetProperty("version").GetString() != version ||
            manifest.GetProperty("pvf_sha256").GetString() != pvf ||
            manifest.GetProperty("exe_sha256").GetString() != exe)
            throw new InvalidOperationException("资源签名与本次发布不一致。");
        var inventory = new Dictionary<string,(long Bytes,string Hash)>(StringComparer.OrdinalIgnoreCase);
        foreach (var record in manifest.GetProperty("files").EnumerateArray())
        {
            PythonUpdateTrust.Fields(record, "path", "bytes", "sha256");
            var name = PythonUpdateTrust.Relative(record.GetProperty("path").GetString() ?? "");
            var size = record.GetProperty("bytes").GetInt64();
            var hash = record.GetProperty("sha256").GetString() ?? "";
            if (size < 0 || size > MaxExpanded || hash.Length != 64 || !hash.All(Uri.IsHexDigit) ||
                !inventory.TryAdd(name, (size, hash.ToLowerInvariant())))
                throw new InvalidOperationException("资源签名文件表无效。");
        }
        if (expectedLauncher is not null &&
            (!inventory.TryGetValue(LauncherEntry, out var launcher) || launcher.Hash != expectedLauncher ||
             launcher.Bytes is <= 0 or > 256 * 1024 * 1024))
            throw new InvalidOperationException("更新包没有包含本次发布的登录器。");
        return inventory;
    }

    internal static void ValidateLauncherPair(string candidate)
    {
        var current = LauncherPackage.Current ?? throw new InvalidOperationException("登录器缺少可信配置。");
        var proposed = LauncherPackage.ReadExecutable(candidate);
        if (proposed.ServerId != current.ServerId || proposed.LoginUrl != current.LoginUrl ||
            proposed.CertificatePem != current.CertificatePem)
            throw new InvalidOperationException("新版登录器的服务器标识或信任配置不同。");
    }

    private static PythonUpdateResult ExtractAndApply(string package,string extracted,string root,string expectedPvf,string launcher,
        Action validateInstalled,IProgress<string>? progress,CancellationToken cancellation,IReadOnlySet<string>? preservedRelativePaths,string cache,string expectedExe,string? pem,string? version,string? expectedLauncher=null)
    {
        var seen=new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        var verified = new Dictionary<string,string>(StringComparer.OrdinalIgnoreCase);
        if(expectedLauncher is null && Hash(package)==expectedPvf)
        {
            File.Copy(package,Path.Combine(extracted,"Script.pvf"));
            seen.Add("Script.pvf");
            verified.Add("Script.pvf",expectedPvf);
        }
        else
        {
            using var source=File.OpenRead(package);using var archive=ArchiveFactory.OpenArchive(source);
            var entries=archive.Entries.Take(100002).ToArray();
            var inventory = VerifyInventory(entries, expectedPvf, expectedExe, pem ?? "", version, expectedLauncher);
            long expanded=0;
            foreach(var entry in entries)
            {
                cancellation.ThrowIfCancellationRequested();
                var key=entry.Key??"";
                if(entry.IsDirectory){PythonUpdateTrust.Relative(key.TrimEnd('/'));continue;}
                // Historical signed inventories are not the PVF version source.
                if(key.Equals(PythonUpdateTrust.ManifestName,StringComparison.OrdinalIgnoreCase))continue;
                var destination=Within(extracted,key);
                if(!seen.Add(key)||entry.Size<0||entry.Size>MaxExpanded)
                    throw new InvalidOperationException("更新包包含重名文件或大小异常的文件，原客户端未修改。");
                Directory.CreateDirectory(Path.GetDirectoryName(destination)!);long written=0;
                using(var input=entry.OpenEntryStream())using(var output=new FileStream(destination,FileMode.CreateNew,FileAccess.Write,FileShare.None))
                {
                    var buffer=new byte[131072];int count;
                    while((count=input.Read(buffer))>0)
                    {
                        cancellation.ThrowIfCancellationRequested();written+=count;expanded+=count;
                        if(written>entry.Size||expanded>MaxExpanded)throw new InvalidOperationException("更新解压大小超过限制。");
                        output.Write(buffer,0,count);
                    }
                    output.Flush(true);
                }
                if(!inventory.Remove(key,out var expected)||expected.Bytes!=written||Hash(destination)!=expected.Hash)
                    throw new InvalidOperationException("资源与签名清单不一致："+key);
                verified.Add(key, expected.Hash);
                if(written!=entry.Size)throw new InvalidOperationException("更新下载或解压不完整，原客户端未修改。");
            }
            if(inventory.Count!=0)throw new InvalidOperationException("更新包缺少签名文件。");
            var pvfPath=seen.SingleOrDefault(p=>p.Equals("Script.pvf",StringComparison.OrdinalIgnoreCase));
            if(pvfPath is null||Hash(Within(extracted,pvfPath))!=expectedPvf)
                throw new InvalidOperationException("更新包中的 Script.pvf 与数据库发布 SHA256 不一致，原客户端未修改。");
        }
        var staged=new Dictionary<string,string>(StringComparer.OrdinalIgnoreCase);
        var expectedBefore = new Dictionary<string,string?>(StringComparer.OrdinalIgnoreCase);
        var unchanged = new Dictionary<string,string>(StringComparer.OrdinalIgnoreCase);
        foreach(var path in seen)
        {
            if (expectedLauncher is not null && path.Equals(LauncherEntry, StringComparison.OrdinalIgnoreCase)) continue;
            var destination=Within(root,path);
            if(preservedRelativePaths?.Contains(path)==true)continue;
            if(destination.Equals(Path.GetFullPath(launcher),StringComparison.OrdinalIgnoreCase)||new[]{"launcher.json","server-cert.pem","密钥与校验.json",".py90-launcher-update-failed.json"}.Contains(Path.GetFileName(destination),StringComparer.OrdinalIgnoreCase))
                throw new InvalidOperationException("更新包不能覆盖当前登录器或连接配置。");
            if (RetainedTargets.TryGetValue(path, out var retained))
            {
                var prior = ProtectedBefore(root,path,verified[path],retained,expectedExe,pem);
                if (prior == verified[path])
                {
                    unchanged.Add(path, verified[path]);
                    continue;
                }
                // Recheck the exact preimage again after extraction and before writing.
                expectedBefore.Add(path, prior);
            }
            staged.Add(path,Within(extracted,path));
        }
        if (expectedLauncher is not null)
        {
            var launcherPath = seen.Single(path => path.Equals(LauncherEntry, StringComparison.OrdinalIgnoreCase));
            var candidate = Within(extracted, launcherPath);
            ValidateLauncherPair(candidate);
            if (Hash(launcher) != expectedLauncher)
                staged.Add(Path.GetFileName(launcher), candidate);
        }
        cancellation.ThrowIfCancellationRequested();progress?.Report("PVF 校验通过，正在安装更新文件…");
        return PythonUpdateTransaction.ApplyLocked(root,cache,staged,()=>{
            validateInstalled();if(Hash(Path.Combine(root,"Script.pvf"))!=expectedPvf)throw new InvalidOperationException("安装后的 PVF 校验失败。");
            foreach (var item in unchanged)
                if (!item.Key.Equals("Script.pvf",StringComparison.OrdinalIgnoreCase) &&
                    !ExistingRetainedFile(root, item.Key, item.Value))
                    throw new InvalidOperationException("保留的资源在更新期间丢失，安装已停止：" + item.Key);
        },()=>ClientIsRunning(root),expectedBefore:expectedBefore);
    }
    public static ProcessStartInfo RestartPlan(string originalLauncher,string root,int processId)
    {
        originalLauncher=Path.GetFullPath(originalLauncher);root=Path.GetFullPath(root);
        if(!File.Exists(originalLauncher)||!Path.GetDirectoryName(originalLauncher)!.Equals(root,StringComparison.OrdinalIgnoreCase))throw new InvalidOperationException("无法定位原始单文件登录器，请手动重新打开。");
        var script="$ErrorActionPreference='Stop';$taskWait=$null;try{$taskWait=[Diagnostics.Process]::GetProcessById([int]$env:PY90_RESTART_PID);if(-not $taskWait.WaitForExit(60000)){exit 1}}catch [ArgumentException]{}finally{if($taskWait){$taskWait.Dispose()}};Start-Process -FilePath $env:PY90_RESTART_EXE -WorkingDirectory $env:PY90_RESTART_ROOT";
        var start=new ProcessStartInfo("powershell.exe"){UseShellExecute=false,CreateNoWindow=true,WindowStyle=ProcessWindowStyle.Hidden};
        start.ArgumentList.Add("-NoProfile");start.ArgumentList.Add("-NonInteractive");start.ArgumentList.Add("-EncodedCommand");start.ArgumentList.Add(Convert.ToBase64String(Encoding.Unicode.GetBytes(script)));
        start.Environment["PY90_RESTART_PID"]=processId.ToString();start.Environment["PY90_RESTART_EXE"]=originalLauncher;start.Environment["PY90_RESTART_ROOT"]=root;
        return start;
    }
}
#endif
