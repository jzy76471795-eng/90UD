#if PYTHON90
using System.IO;
using System.IO.Compression;
using System.Net;
using System.Net.Http;
using System.Security.Cryptography;
using System.Text.Json;

namespace DNFLogin.Services;

internal sealed class PythonManagedRelease
{
    internal const string LauncherName = "90US 登录器.exe";
    private const long MaxZIP = 32L * 1024 * 1024 * 1024;
    private const long MaxExpanded = 64L * 1024 * 1024 * 1024;
    // Populate from verified predecessor manifests when preparing a manual release.
    private static readonly string[] ManualPredecessorPayloads = ["3da0367d4c44205d328b720de768e5479118c7cf1a87f8c16eccc47da3a0e8b1", "81ddd2cdaf7857cfdeabb6a5154218799f69ee22992ae4b4b4d23d11864061d8", "429c90cd60e92ad2d42ccd2e9173c4a84cdc3af43c0ec633c58398bf3154e2ad", "989735fbdf9928f175b2b5a5445ddfb6f6859fcde711f672e60228ddc8f6a943", "6fb6c13d6c5f28917d10b19ddbf230a5733979171e058dd4e47c5930c05faa0a", "2137757017759cc71c43a08d7b38defba532e80ba6790fffa778435b1d36e8ac"];
    internal static bool SupportsManualInstall => ManualPredecessorPayloads.Length != 0;
    internal sealed record TargetFile(string Path, long Size, string SHA);

    internal required string ID { get; init; }
    internal required string Status { get; init; }
    internal required string LatestID { get; init; }
    internal required int PendingCount { get; init; }
    internal bool IsLatest => ID == LatestID;
    internal required Uri ZIP { get; init; }
    internal required Uri? Repair { get; init; }
    internal required long Size { get; init; }
    internal required string SHA { get; init; }
    internal required string Version { get; init; }
    internal required string Pvf { get; init; }
    internal required string Exe { get; init; }
    internal required string ManifestPayload { get; init; }
    internal required string ManifestSignature { get; init; }
    internal required Dictionary<string, TargetFile> Files { get; init; }
    internal required HashSet<string> Members { get; init; }

    internal string LauncherSHA => Files[LauncherName].SHA;
    // Only the verified complete L release can use this launcher-only transition.
    private const string RetainedLPayload = "f59e8b4059bd2463ccb1bfcb991e72749e17ff20e12377fdb703303732c012de";
    private string PayloadDigest => Convert.ToHexString(SHA256.HashData(Convert.FromBase64String(ManifestPayload)));
    private bool IsRetainedL => string.Equals(PayloadDigest, RetainedLPayload, StringComparison.OrdinalIgnoreCase);
    internal bool IsOrderedRestore => IsRetainedL && delivery is not null && IsLatest && Status == "published";
    internal bool IsManualPredecessor => IsLatest && Status == "published" && SupportsManualInstall &&
        (ManualPredecessorPayloads.Contains(PayloadDigest, StringComparer.OrdinalIgnoreCase) ||
         (LauncherVersion.Current == "1.5.40" && IsRetainedL));

    private static string Text(JsonElement value, string name) =>
        value.GetProperty(name).GetString() ?? throw new InvalidOperationException("客户端发布字段无效。");

    private static string Digest(JsonElement value, string name)
    {
        var hash = Text(value, name);
        if (hash.Length != 64 || !hash.All(c => c is >= '0' and <= '9' or >= 'a' and <= 'f'))
            throw new InvalidOperationException("客户端发布 SHA-256 无效。");
        return hash;
    }

    private static bool Allowed(string relative) =>
        relative is LauncherName or "Script.pvf" or "DFO.exe" ||
        relative.StartsWith("ImagePacks2/", StringComparison.Ordinal) ||
        relative.StartsWith("us_extend_dll/", StringComparison.Ordinal) ||
        relative.StartsWith("runtime/auction-index/", StringComparison.Ordinal) ||
        relative.StartsWith("runtime/server/patches/", StringComparison.Ordinal);

    internal static PythonManagedRelease? Read(JsonElement response, string pem, PythonStage3 stage)
    {
        if (response.ValueKind == JsonValueKind.Undefined || Text(response, "status") == "unconfigured")
            return null;
        var state = Text(response, "status");
        var channel = Text(response, "channel");
        var id = Text(response, "id");
        if (id.Length != 24 || !id.All(Uri.IsHexDigit) ||
            (channel, state) is not (("production", "published") or ("production", "paused") or
                ("isolation", "trial") or ("isolation", "paused")))
            throw new InvalidOperationException("客户端发布渠道或状态无效。");
        var package = response.GetProperty("package");
        var envelope = package.GetProperty("manifest");
        var verified = PythonUpdateTrust.Verify(envelope, pem, "resources");
        PythonUpdateTrust.Fields(verified, "schema", "version", "pvf_sha256", "exe_sha256", "files", "members");
        var pvf = Digest(verified, "pvf_sha256");
        var exe = Digest(verified, "exe_sha256");
        var latest = response.TryGetProperty("latest_id", out var latestValue) ? latestValue.GetString() : id;
        var latestPVF = response.TryGetProperty("latest_pvf_sha256", out var latestDigest) ? latestDigest.GetString() : pvf;
        var remaining = response.TryGetProperty("pending_count", out var pending) ? pending.GetInt32() : 1;
        // A manually distributed PVF can become current before a replacement URL is available.
        if (channel == "production" && state == "published" && latest == id && latestPVF == pvf &&
            pvf != stage.PvfSha256 && exe == stage.ExeSha256 &&
            verified.GetProperty("schema").GetInt32() == 3 && remaining is >= 0 and <= 64)
            return null;
        if (latest is null || latest.Length != 24 || !latest.All(Uri.IsHexDigit) || remaining is < 0 or > 64 ||
            (id != latest && (channel != "production" || remaining < 2)) ||
            verified.GetProperty("schema").GetInt32() != 3 || latestPVF != stage.PvfSha256 ||
            id == latest && pvf != stage.PvfSha256 || exe != stage.ExeSha256)
            throw new InvalidOperationException("客户端签名清单与当前游戏服务不一致。");
        var size = package.GetProperty("zip_bytes").GetInt64();
        if (size <= 0 || size > MaxZIP) throw new InvalidOperationException("客户端更新包大小无效。");
        var (files, members) = ReadTargets(verified, pvf);
        var repair = package.TryGetProperty("repair_url", out var hint) ? hint.GetString() : null;
        var release = new PythonManagedRelease {
            ID = id, Status = state, LatestID = latest, PendingCount = remaining,
            ZIP = PythonUpdateTrust.Https(Text(package, "url")),
            Repair = string.IsNullOrEmpty(repair) ? null : PythonUpdateTrust.Https(repair),
            Size = size, SHA = Digest(package, "zip_sha256"), Version = Text(verified, "version"),
            Pvf = pvf, Exe = exe, ManifestPayload = Text(envelope, "payload"),
            ManifestSignature = Text(envelope, "signature"), Files = files, Members = members
        };
        // A legacy updater may install only its own executable. The full receipt is
        // a separately verified resources envelope, never inferred from a delta.
        release.resourcePublicKey = pem;
        if (package.TryGetProperty("complete_manifest", out var full))
            release.BindReceipt(full, pem, verified);
        if (package.TryGetProperty("delivery",out var transport))
            release.BindDelivery(transport,pem);
        if (release.IsLatest && release.Status=="published" && release.RetainsLAssets &&
            release.Members.Count!=release.Files.Count && release.completePayload is null)
            throw new InvalidOperationException("登录器更新缺少配套完整签名清单。");
        return release;
    }

    private string? completePayload, completeSignature;
    private void BindReceipt(JsonElement envelope, string pem, JsonElement selection)
    {
        var receipt = PythonUpdateTrust.Verify(envelope, pem, "resources");
        PythonUpdateTrust.Fields(receipt, "schema", "version", "pvf_sha256", "exe_sha256", "files", "members");
        var (targets, members) = ReadTargets(receipt, Pvf);
        if (receipt.GetProperty("schema").GetInt32() != 3 || Text(receipt, "version") != Version ||
            Digest(receipt, "exe_sha256") != Exe || Digest(receipt, "pvf_sha256") != Pvf ||
            targets.Count != Files.Count || members.Count != targets.Count ||
            Files.Any(x => !targets.TryGetValue(x.Key, out var f) || f != x.Value) ||
            receipt.GetProperty("files").GetRawText() != selection.GetProperty("files").GetRawText())
            throw new InvalidOperationException("完整安装清单与更新目标不一致。");
        completePayload = Text(envelope, "payload");
        completeSignature = Text(envelope, "signature");
    }

    private static (Dictionary<string, TargetFile> Files, HashSet<string> Members) ReadTargets(JsonElement verified, string pvf)
    {
        var files = new Dictionary<string, TargetFile>(StringComparer.OrdinalIgnoreCase);
        long total = 0;
        foreach (var entry in verified.GetProperty("files").EnumerateArray())
        {
            PythonUpdateTrust.Fields(entry, "path", "bytes", "sha256");
            var name = PythonUpdateTrust.Relative(Text(entry, "path"));
            var bytes = entry.GetProperty("bytes").GetInt64();
            if (!Allowed(name) || bytes < 0 || bytes > MaxExpanded - total ||
                !files.TryAdd(name, new TargetFile(name, bytes, Digest(entry, "sha256"))))
                throw new InvalidOperationException("签名清单存在无效文件。");
            total += bytes;
        }
        var members = new HashSet<string>(StringComparer.Ordinal);
        foreach (var item in verified.GetProperty("members").EnumerateArray())
        {
            var name = PythonUpdateTrust.Relative(item.GetString() ?? "");
            if (!files.TryGetValue(name, out var entry) || entry.Path != name || !members.Add(name))
                throw new InvalidOperationException("签名 ZIP 成员表无效。");
        }
        if (!files.TryGetValue("Script.pvf", out var pvfFile) || pvfFile.SHA != pvf ||
            !files.TryGetValue(LauncherName, out var launcher) || launcher.Size is <= 0 or > 256 * 1024 * 1024 ||
            !files.ContainsKey("us_extend_dll/usdof_game_assist.dll") ||
            !files.ContainsKey("us_extend_dll/usdof_adventure_tooltip.dll") || members.Count == 0)
            throw new InvalidOperationException("缺少客户端受管文件的签名目标。");
        return (files, members);
    }

    internal void ValidateManualInstall(string root, string launcher, string pem, PythonStage3 stage) =>
        ValidateManualPackage(root, launcher, pem, stage, this);

    internal static bool TryValidateManualPackage(string root, string launcher, string pem, PythonStage3 stage)
    {
        if (!File.Exists(Path.Combine(root, PythonUpdateTrust.ManifestName))) return false;
        try
        {
            ValidateManualPackage(root, launcher, pem, stage, null);
            return true;
        }
        catch (InvalidOperationException) { return false; }
    }

    private static void ValidateManualPackage(string root, string launcher, string pem, PythonStage3 stage,
        PythonManagedRelease? predecessor)
    {
        try
        {
            var path = PythonUpdateTrust.Within(root, PythonUpdateTrust.ManifestName);
            PythonUpdateTrust.NoLinks(path);
            using var stream = File.OpenRead(path);
            if (stream.Length is <= 0 or > PythonUpdateTrust.MaxManifestBytes * 4L / 3 + 4096)
                throw new InvalidOperationException("手动更新签名清单大小无效。");
            using var envelope = JsonDocument.Parse(stream, new JsonDocumentOptions { MaxDepth = 4 });
            var signed = PythonUpdateTrust.Verify(envelope.RootElement, pem, "resources");
            PythonUpdateTrust.Fields(signed, "schema", "version", "pvf_sha256", "exe_sha256", "files", "members");
            if (signed.GetProperty("schema").GetInt32() != 3 || predecessor is not null && Text(signed, "version") == predecessor.Version ||
                Digest(signed, "pvf_sha256") != stage.PvfSha256 || Digest(signed, "exe_sha256") != stage.ExeSha256)
                throw new InvalidOperationException("手动更新与当前游戏版本不匹配。");
            var (files, members) = ReadTargets(signed, stage.PvfSha256);
            if (members.Count != files.Count || predecessor is not null && !predecessor.Files.Keys.All(members.Contains) ||
                !files.Values.All(row => Matches(Destination(root, launcher, row.Path), row)))
                throw new InvalidOperationException("手动更新文件不完整或已被修改。");
            if (predecessor is not null && predecessor.IsRetainedL &&
                (!predecessor.IsManualPredecessor || files.Count != predecessor.Files.Count ||
                 files[LauncherName].SHA == predecessor.LauncherSHA ||
                 predecessor.Files.Any(pair => pair.Key != LauncherName && files[pair.Key] != pair.Value)))
                throw new InvalidOperationException("当前手动更新须只更换登录器并保留原版完整资源。");
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException or JsonException or InvalidOperationException)
        {
            throw new InvalidOperationException("手动更新校验未通过，请将完整签名更新包覆盖到游戏目录（包括 .90us-update.json）。", error);
        }
    }

    private static string CursorPath(string root, string cache) => PythonUpdateTransaction.CursorPath(root,cache);

    internal static string? ReadApplied(string root, string cache)
    {
        var order = PythonUpdateTransaction.ReadOrder(root,cache);
        if (order is not null) return order[2];
        return ReadLegacyId(CursorPath(root,cache)) ?? ReadLegacyId(PythonUpdateTransaction.LegacyCursorPath(root,cache));
    }

    private static string? ReadLegacyId(string path)
    {
        PythonUpdateTrust.NoLinks(path);
        var file = new FileInfo(path);
        if (!file.Exists || file.Length != 24) return null;
        var value = File.ReadAllText(path);
        return value.Length == 24 && value.All(Uri.IsHexDigit) ? value : null;
    }

    // Called only after Read verified the signed release, all files matched and ValidateClient succeeded.
    // Never defer an installation, an unverified manual package or a release cursor write.
    internal void MarkVerifiedCurrent(string root, string cache, string launcher)
    {
        CheckOrder(root, cache);
        if (!CanSyncManifest)
        {
            MarkApplied(root, cache, launcher);
            return;
        }
        RequireSingleLauncher(root, launcher);
        if (PythonUpdateTransaction.HasPending(root, cache))
            throw new InvalidOperationException("客户端有待恢复的更新，请先完成恢复。");
        bool deferred;
        try
        {
            deferred = ManifestBlocked(root);
            if (!deferred) SyncManifestLocked(root, cache, launcher);
        }
        catch (IOException error) when (SharingViolation(error) && ManifestBlocked(root)) { deferred = true; }
        catch (UnauthorizedAccessException) when (ManifestBlocked(root)) { deferred = true; }
        if (!deferred)
        {
            WriteCursor(root, cache);
            return;
        }

        // No cursor advance. Recheck all targets under the same lock and retry metadata on the next check.
        RequireSingleLauncher(root, launcher);
        if (PythonUpdateTransaction.HasPending(root, cache) || PythonResourceUpdater.ClientIsRunning(root) ||
            !CanSyncManifest || Differences(root, launcher).Count != 0)
            throw new InvalidOperationException("签名清单暂不可写，文件或更新状态已变化，请退出游戏后重试。");
    }

    private static bool SharingViolation(IOException error) => (error.HResult & 0xffff) is 32 or 33;

    private bool ManifestBlocked(string root)
    {
        var file = PythonUpdateTrust.Within(root, PythonUpdateTrust.ManifestName);
        PythonUpdateTrust.NoLinks(file);
        try
        {
            var attributes = File.GetAttributes(file);
            if ((attributes & FileAttributes.Directory) != 0)
                throw new InvalidOperationException("签名清单与目录冲突。");
            if (ManifestMatches(root)) return false;
            if ((attributes & FileAttributes.ReadOnly) != 0) return true;
            using var probe = new FileStream(file, FileMode.Open, FileAccess.Read, FileShare.None);
            return false;
        }
        catch (FileNotFoundException) { return false; }
        catch (IOException error) when (SharingViolation(error)) { return true; }
    }

    internal void MarkApplied(string root, string cache, string launcher)
    {
        CheckOrder(root, cache);
        SyncManifestLocked(root, cache, launcher);
        WriteCursor(root, cache);
    }

    private void SyncManifestLocked(string root, string cache, string launcher)
    {
        // A previous launcher can have installed the files without the signed envelope.
        // Only reconcile a fully verified published release. Manual predecessors do not call this.
        if (CanSyncManifest && !ManifestMatches(root))
        {
            RequireSingleLauncher(root, launcher);
            var source = Path.Combine(cache, "manifest-" + Guid.NewGuid().ToString("N") + ".tmp");
            try
            {
                PythonUpdateTransaction.Durable(source, ManifestBytes());
                var items = new Dictionary<string, string> { [PythonUpdateTrust.ManifestName] = source };
                PythonUpdateTransaction.ApplyLocked(root, cache, items, () =>
                {
                    if (!ManifestMatches(root) || Differences(root, launcher).Count != 0)
                        throw new InvalidOperationException("签名清单与当前文件不匹配。");
                }, () => PythonResourceUpdater.ClientIsRunning(root), releaseOrder: delivery is null ? null : OrderRecord);
            }
            finally { if (File.Exists(source)) File.Delete(source); }
        }
    }

    private void WriteCursor(string root, string cache)
    {
        CheckOrder(root,cache);
        if (delivery is not null)
        {
            PythonUpdateTransaction.CommitOrder(root,cache,OrderRecord);
            return;
        }
        var path = CursorPath(root, cache);
        PythonUpdateTrust.NoLinks(path);
        var temporary = path + "." + Guid.NewGuid().ToString("N");
        try
        {
            PythonUpdateTransaction.Durable(temporary, System.Text.Encoding.ASCII.GetBytes(ID));
            File.Move(temporary, path, true);
        }
        finally { if (File.Exists(temporary)) File.Delete(temporary); }
    }

    internal List<TargetFile> Differences(string root, string launcher, bool onlyPackaged = false) =>
        Files.Values.Where(file => (!onlyPackaged || Members.Contains(file.Path)) &&
            !Matches(Destination(root, launcher, file.Path), file)).ToList();

    private static string Destination(string root, string launcher, string name)
    {
        if (name == LauncherName && Path.GetDirectoryName(Path.GetFullPath(launcher))?.Equals(
                Path.TrimEndingDirectorySeparator(Path.GetFullPath(root)), StringComparison.OrdinalIgnoreCase) == true)
            return launcher;
        return PythonUpdateTrust.Within(root, name);
    }

    private static bool Matches(string path, TargetFile target)
    {
        PythonUpdateTrust.NoLinks(path);
        var file = new FileInfo(path);
        return file.Exists && file.Length == target.Size && PythonUpdateTrust.Hash(path) == target.SHA;
    }

    internal void CheckCoverage(string root, string launcher, List<TargetFile> changes)
    {
        if (Status == "paused")
            throw new InvalidOperationException("当前更新已暂停，请等待修正版。");
        _ = ProtectedInputs(root, launcher, changes);
        var contentAvailable = delivery is not null && completePayload is not null;
        var uncovered = changes.Where(file => !Members.Contains(file.Path) && !contentAvailable).Select(file => file.Path).ToList();
        if (!File.Exists(Path.Combine(root, "DFO.exe")) && !Members.Contains("DFO.exe") && !(contentAvailable && Files.ContainsKey("DFO.exe")))
            uncovered.Add("DFO.exe");
        if (uncovered.Count != 0)
            throw new InvalidOperationException("本次 ZIP 无法补齐以下文件，请使用完整修复包：" + string.Join("、", uncovered.Take(3)));
        if (changes.Any(file => file.Path != LauncherName &&
            Destination(root, launcher, file.Path).Equals(launcher, StringComparison.OrdinalIgnoreCase)))
            throw new InvalidOperationException("更新文件与当前登录器名称冲突。");
    }

    // The L -> 1.5.40 cumulative package changes only the launcher. These digests
    // identify unchanged resources to protect; they confer no signature trust.
    private static readonly Dictionary<string, string> RetainedAssets = new(StringComparer.OrdinalIgnoreCase)
    {
        ["ImagePacks2/!                                                         90US_local_beast_hero_town_fit.npk"] = "c7fe90edbca84293ca69ecea0a59117f1b06fffb06013004185de84747bb1ceb",
        ["ImagePacks2/!                                                        90US_local_legacy_avatar_frames.npk"] = "d34e5b4e63bfd5ee178eb1ce56daeb538a22156f25ea323e47e317332f51fcc8",
        ["ImagePacks2/!90us_male_slayer_legacy_wedding_frames.npk"] = "e9ae4ad00120a48a29800a206f4c43ce43148c3c0d18829c6d84bb802ac609b7",
        ["ImagePacks2/NpkIndex.etc"] = "9ee1a4e81696feb121a4d85132b98c954fb29d2075ead16f8230e6b3fe809502",
        ["ImagePacks2/sprite_creature_90us_2018_beast_model_restore.NPK"] = "d30226aac9815efca9d00336f24d286a3e1338cbd3368eb101fb162a9a9e8d1f",
        ["ImagePacks2/sprite_creature_90us_2018_rabbit_fox_retreat.npk"] = "3df92ae54bcb6579ddb2856edeb80dbae23039f30d67584cf4011c24c6c98db3",
        ["ImagePacks2/sprite_creature_90us_2018_rabbit_fox_skillcut.NPK"] = "ecda837bef0c2682d7103bd9c77d7285f4ef80dca60d2db45e7a4e815d0e3e53",
        ["Script.pvf"] = "951ea88a19614689727fbea0d6534a15240c36167aac1cf216611e77dc13855d",
        ["runtime/auction-index/current.bin"] = "9a6b32cd59e0a46ac90f489b67717831eee134d4788a6b1647198bad36d7408e",
        ["us_extend_dll/usdof_adventure_tooltip.dll"] = "7c8adea52d92508620f0fc05e9d373652e137bb8bdad0e2d20516ba2a7bdc049",
        ["us_extend_dll/usdof_game_assist.dll"] = "4015cf4a19e5d399de0ae5dd03d154ab7caad2ae9daf1275007ae802ea6530f0",
        ["us_extend_dll/usdof_local_notice_fix.dll"] = "5fe8a82420ec6f251dda3602658fcdfba92f5bac7a457f1741e80831c4c15bcc",
        ["us_extend_dll/usdof_nearby_pickup.dll"] = "32e66af66c8d421e7e1f6551917426fb9d55d73c14f03fce81b63b7c6f56eafa",
    };

    internal static IReadOnlyDictionary<string,string> RetainedFiles => RetainedAssets;

    private bool RetainsLAssets => Files.Count == RetainedAssets.Count + 1 &&
        Files.ContainsKey(LauncherName) &&
        RetainedAssets.All(a => Files.TryGetValue(a.Key, out var f) && f.SHA == a.Value);

    private string? resourcePublicKey;

    // The old signed receipt can authorize the next transition after an asset
    // has already moved beyond L. An unsigned local snapshot is never a baseline.
    private Dictionary<string,TargetFile> PreviousTargets(string root)
    {
        var path = PythonUpdateTrust.Within(root, PythonUpdateTrust.ManifestName);
        PythonUpdateTrust.NoLinks(path);
        if (resourcePublicKey is null || !File.Exists(path))
            throw new InvalidOperationException("缺少原版签名回执，未覆盖本地资源。");
        using var input = File.OpenRead(path);
        if (input.Length is <= 0 or > PythonUpdateTrust.MaxManifestBytes * 4L / 3 + 4096)
            throw new InvalidOperationException("旧版回执长度异常，未覆盖本地资源。");
        using var envelope = JsonDocument.Parse(input);
        var signed = PythonUpdateTrust.Verify(envelope.RootElement, resourcePublicKey, "resources");
        PythonUpdateTrust.Fields(signed,"schema","version","pvf_sha256","exe_sha256","files","members");
        var (targets,members) = ReadTargets(signed,Digest(signed,"pvf_sha256"));
        if (signed.GetProperty("schema").GetInt32()!=3 || members.Count!=targets.Count ||
            Digest(signed,"exe_sha256")!=Exe)
            throw new InvalidOperationException("旧版签名回执不匹配，未覆盖本地资源。");
        return targets;
    }

    private Dictionary<string,string?> ProtectedInputs(string root, string launcher, List<TargetFile> changes)
    {
        var expected = new Dictionary<string,string?>(StringComparer.OrdinalIgnoreCase);
        Dictionary<string,TargetFile>? approved = null;
        foreach (var item in changes)
        {
            if (item.Path == LauncherName || !RetainedAssets.TryGetValue(item.Path, out var baseline)) continue;
            var path = Destination(root, launcher, item.Path);
            PythonUpdateTrust.NoLinks(path);
            try
            {
                _ = File.GetAttributes(path);
                var local = PythonUpdateTrust.Hash(path);
                if (local != baseline)
                {
                    approved ??= PreviousTargets(root);
                    if (!approved.TryGetValue(item.Path, out var prior) || prior.SHA != local || prior.Size != new FileInfo(path).Length)
                        throw new InvalidOperationException("本地资源与已知原版不同，已停止整批更新，请先备份并核对：" + item.Path);
                }
                if (local == item.SHA)
                    throw new InvalidOperationException("资源在核对期间发生变化，请重试。");
                expected.Add(item.Path,local);
                continue;
            }
            catch (FileNotFoundException) { }
            catch (DirectoryNotFoundException) { }
            // A missing member may be restored. Refuse a new collision under the commit lock.
            expected.Add(item.Path, null);
        }
        return expected;
    }

    internal string ZIPPath(string root, string cache)
    {
        var hash = System.Security.Cryptography.SHA256.HashData(System.Text.Encoding.UTF8.GetBytes(PythonUpdateTransaction.Canonical(root).ToUpperInvariant()));
        return Path.Combine(cache, "client-release-" + Convert.ToHexString(hash)[..16] + "-" + SHA + ".zip");
    }

    // Optional signed transport. The resource envelope remains authoritative for every file.
    private sealed record Delivery(long Sequence, string Binding, Uri App, Uri Assets);
    private Delivery? delivery;
    private void BindDelivery(JsonElement envelope,string pem)
    {
        var signed = PythonUpdateTrust.Verify(envelope,pem,"delivery");
        PythonUpdateTrust.Fields(signed,"schema","sequence","release_id","payload_sha256","zip_sha256","zip_bytes","app_base","asset_base");
        var seq = signed.GetProperty("sequence").GetInt64();
        if (signed.GetProperty("schema").GetInt32()!=1 || seq<1 || Text(signed,"release_id")!=ID ||
            !string.Equals(Digest(signed,"payload_sha256"), PayloadDigest, StringComparison.OrdinalIgnoreCase) ||
            Digest(signed,"zip_sha256")!=SHA || signed.GetProperty("zip_bytes").GetInt64()!=Size ||
            (Members.Count!=Files.Count && completePayload is null))
            throw new InvalidOperationException("下载计划与签名清单不配套。");
        Uri DirectoryUri(string field)
        {
            var link=PythonUpdateTrust.Https(Text(signed,field));
            if (!link.AbsolutePath.EndsWith("/",StringComparison.Ordinal) || link.Query.Length!=0)
                throw new InvalidOperationException("下载源需要 HTTPS 目录地址。");
            return link;
        }
        var binding=Convert.ToHexString(SHA256.HashData(Convert.FromBase64String(Text(envelope,"payload"))));
        delivery=new Delivery(seq,binding,DirectoryUri("app_base"),DirectoryUri("asset_base"));
    }

    internal string PlanId => Convert.ToHexString(SHA256.HashData(System.Text.Encoding.UTF8.GetBytes(
        ID+"|"+SHA+"|"+ManifestPayload+"|"+completePayload+"|"+delivery?.Binding)));
    internal bool SamePlan(PythonManagedRelease previous) =>
        ID==previous.ID && SHA==previous.SHA && ManifestPayload==previous.ManifestPayload &&
        completePayload==previous.completePayload && delivery?.Binding==previous.delivery?.Binding;

    private string OrderRecord => delivery!.Sequence.ToString(System.Globalization.CultureInfo.InvariantCulture)+" "+delivery.Binding+" "+ID;
    internal static void RequireConfiguredIfOrdered(string root,string cache)
    {
        if (PythonUpdateTransaction.ReadOrder(root,cache) is not null)
            throw new InvalidOperationException("当前完整安装清单未通过，请恢复受管更新或使用完整签名包。");
    }
    internal void CheckOrder(string root,string cache)
    {
        if (PythonUpdateTransaction.HasPending(root,cache))
            throw new InvalidOperationException("请先恢复未完成的更新，再检查发布序号。");
        var fields=PythonUpdateTransaction.ReadOrder(root,cache);
        if(fields is null) return;
        long seq=long.Parse(fields[0],System.Globalization.CultureInfo.InvariantCulture);
        if (delivery is null || seq>delivery.Sequence ||
            (seq==delivery.Sequence && (fields[1]!=delivery.Binding || fields[2]!=ID)))
            throw new InvalidOperationException("更新序号或内容与已安装记录冲突，请等待新的签名发布。");
    }
    private static string Blob(string cache, TargetFile row) => Path.Combine(cache,"content-"+row.SHA);
    internal async Task EnsureDownloadedAsync(string root, string cache, HttpClient http, IProgress<string> progress,
        string? launcher=null, Func<Uri,HttpClient>? forSource=null)
    {
        CheckOrder(root,cache);
        if (Status=="paused") throw new InvalidOperationException("当前更新已暂停。");
        if (delivery is null)
        {
            await FetchAsync(ZIPPath(root,cache),ZIP,Size,SHA,http,progress).ConfigureAwait(false);
            return;
        }
        if (launcher is null) throw new InvalidOperationException("需要核对实际启动入口。");
        RequireSingleLauncher(root,launcher);
        var changes=Differences(root,launcher);
        CheckCoverage(root,launcher,changes);
        foreach (var row in changes.OrderBy(row=>row.Path==LauncherName))
        {
            var url=new Uri(row.Path==LauncherName?delivery.App:delivery.Assets,row.SHA);
            using var client=forSource?.Invoke(url);
            await FetchAsync(Blob(cache,row),url,row.Size,row.SHA,client??http,progress).ConfigureAwait(false);
        }
    }

    private static async Task FetchAsync(string archive,Uri url,long size,string hash,HttpClient http,IProgress<string> progress)
    {

        var part = archive + ".part";
        PythonUpdateTrust.NoLinks(archive);
        PythonUpdateTrust.NoLinks(part);
        var existing = new FileInfo(archive);
        if (existing.Exists && existing.Length == size && PythonUpdateTrust.Hash(archive) == hash) return;
        if (existing.Exists) existing.Delete();
        var partial = new FileInfo(part);
        long offset = partial.Exists ? partial.Length : 0;
        if (offset > size)
        {
            partial.Delete();
            offset = 0;
        }
        if (size == 0 && !File.Exists(part))
            PythonUpdateTransaction.Durable(part, Array.Empty<byte>());
        if (offset < size)
        {
            var response = await PythonUpdateTrust.GetAsync(http, url, CancellationToken.None, offset).ConfigureAwait(false);
            var advertised=response.Content.Headers.ContentRange;
            if (offset>0 && (response.StatusCode==HttpStatusCode.RequestedRangeNotSatisfiable ||
                (response.StatusCode==HttpStatusCode.PartialContent &&
                 (advertised?.From!=offset || advertised.To!=size-1 || advertised.Length!=size ||
                  response.Content.Headers.ContentLength is long remaining && remaining!=size-offset))))
            {
                response.Dispose();
                // One clean retry. Never append a mismatched range.
                offset=0;
                response=await PythonUpdateTrust.GetAsync(http,url,CancellationToken.None,0).ConfigureAwait(false);
            }
            using var reply=response;
            if (reply.StatusCode == HttpStatusCode.OK) offset = 0;
            else if (reply.StatusCode == HttpStatusCode.PartialContent && offset > 0)
            {
                var range = reply.Content.Headers.ContentRange;
                if (range?.From != offset || range.To != size - 1 || range.Length != size)
                    throw new InvalidOperationException("直链续传范围与签名发布不一致。");
            }
            else throw new InvalidOperationException($"更新包下载失败，HTTP {(int)reply.StatusCode}。");
            if (reply.Content.Headers.ContentLength is long length && length != size - offset)
                throw new InvalidOperationException("直链返回的文件大小与发布记录不一致。");
            await using var input = await reply.Content.ReadAsStreamAsync().ConfigureAwait(false);
            await using var output = new FileStream(part, offset == 0 ? FileMode.Create : FileMode.Append,
                FileAccess.Write, FileShare.None, 128 * 1024, true);
            var buffer = new byte[128 * 1024];
            var updated = DateTime.UtcNow;
            int count;
            using var idle=new CancellationTokenSource();
            while (true)
            {
                idle.CancelAfter(TimeSpan.FromSeconds(60));
                try { count=await input.ReadAsync(buffer.AsMemory(),idle.Token).ConfigureAwait(false); }
                catch (OperationCanceledException ex) when (idle.IsCancellationRequested)
                { throw new IOException("更新读取超时，已保留断点。",ex); }
                if (count==0) break;
                if (count > size - offset) throw new InvalidOperationException("直链返回的数据超出发布大小。");
                await output.WriteAsync(buffer.AsMemory(0, count)).ConfigureAwait(false);
                offset += count;
                if (DateTime.UtcNow - updated > TimeSpan.FromMilliseconds(500))
                {
                    progress.Report($"正在下载签名文件… {100 * offset / size}%");
                    updated = DateTime.UtcNow;
                }
            }
            output.Flush(true);
        }
        if (offset != size) throw new InvalidOperationException("文件下载中断，下次检查会续传。");
        if (PythonUpdateTrust.Hash(part) != hash)
        {
            File.Delete(part);
            throw new InvalidOperationException("下载文件的 SHA-256 与发布记录不一致。");
        }
        File.Move(part, archive);
    }

    internal static void RequireSingleLauncher(string root, string launcher)
    {
        var active = Path.GetFullPath(launcher);
        var canonical = PythonUpdateTrust.Within(root, LauncherName);
        if (!string.Equals(Path.GetDirectoryName(active), Path.GetDirectoryName(canonical), StringComparison.OrdinalIgnoreCase))
            throw new InvalidOperationException("请从游戏目录内启动登录器。");
        if (!string.Equals(active, canonical, StringComparison.OrdinalIgnoreCase) && File.Exists(canonical))
            throw new InvalidOperationException("游戏目录同时存在改名登录器和 90US 登录器.exe。请退出后使用完整更新包中的标准登录器，并更新快捷方式。");
    }

    // Never turn an intermediate, paused, trial or partial release into a manual package.
    private bool CanSyncManifest => IsLatest && Status == "published" &&
        (Members.Count == Files.Count || completePayload is not null);
    private byte[] ManifestBytes() => JsonSerializer.SerializeToUtf8Bytes(
        new { payload = completePayload ?? ManifestPayload, signature = completeSignature ?? ManifestSignature },
        new JsonSerializerOptions { Encoder = System.Text.Encodings.Web.JavaScriptEncoder.UnsafeRelaxedJsonEscaping });

    private bool ManifestMatches(string root)
    {
        var file = PythonUpdateTrust.Within(root, PythonUpdateTrust.ManifestName);
        PythonUpdateTrust.NoLinks(file);
        if (!File.Exists(file) || new FileInfo(file).Length > PythonUpdateTrust.MaxManifestBytes * 4L / 3 + 4096)
            return false;
        try
        {
            using var input = File.OpenRead(file);
            using var doc = JsonDocument.Parse(input);
            var e = doc.RootElement;
            PythonUpdateTrust.Fields(e, "payload", "signature");
            return Text(e, "payload") == (completePayload ?? ManifestPayload) && Text(e, "signature") == (completeSignature ?? ManifestSignature);
        }
        catch (Exception error) when (error is JsonException or InvalidOperationException) { return false; }
    }

    internal void InstallLocked(string root, string launcher, string cache, string job, bool mayReplaceLauncher, Action validateInstalled)
    {
        RequireSingleLauncher(root, launcher);
        PythonUpdateTransaction.RecoverLocked(root, cache);
        CheckOrder(root, cache);
        var changes = Differences(root, launcher);
        if (changes.Count == 0) { validateInstalled(); return; }
        CheckCoverage(root, launcher, changes);
        var expected = ProtectedInputs(root, launcher, changes);
        var package = ZIPPath(root, cache);
        PythonUpdateTrust.NoLinks(package);
        if (delivery is null && (new FileInfo(package).Length != Size || PythonUpdateTrust.Hash(package) != SHA))
            throw new InvalidOperationException("待安装 ZIP 的摘要不匹配。");
        if (!mayReplaceLauncher && changes.Any(row => row.Path == LauncherName))
            throw new InvalidOperationException("请等待登录器重开后再完成更新。");
        if (PythonResourceUpdater.ClientIsRunning(root)) throw new InvalidOperationException("请先退出游戏。");
        var staging = Path.Combine(job, "files");
        Directory.CreateDirectory(staging);
        var staged = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
        if (delivery is not null)
        {
            foreach (var row in changes.OrderBy(file=>file.Path==LauncherName))
            {
                var cached = Blob(cache,row);
                if (!Matches(cached,row)) throw new InvalidOperationException("更新缓存已变更，请重新检查。");
                var from = PythonUpdateTrust.Within(staging,row.Path);
                Directory.CreateDirectory(Path.GetDirectoryName(from)!);
                File.Copy(cached,from,false);
                if (!Matches(from,row)) throw new InvalidOperationException("文件内容与签名不一致。");
                if (row.Path==LauncherName) PythonResourceUpdater.ValidateLauncherPair(from);
                staged.Add(row.Path==LauncherName?Path.GetFileName(launcher):row.Path,from);
            }
        }
        else using (var zip = ZipFile.OpenRead(package))
        {
            var entries = new Dictionary<string, ZipArchiveEntry>(StringComparer.Ordinal);
            foreach (var entry in zip.Entries)
                if (!entries.TryAdd(entry.FullName, entry))
                    throw new InvalidOperationException("ZIP 含重复成员。");
            if (!entries.Remove(PythonUpdateTrust.ManifestName, out var manifest) || manifest.Length > 2 * 1024 * 1024 ||
                !Members.SetEquals(entries.Keys))
                throw new InvalidOperationException("ZIP 成员与签名清单不一致。");
            using (var stream = manifest.Open())
            using (var signed = JsonDocument.Parse(stream))
                if (Text(signed.RootElement, "payload") != ManifestPayload ||
                    Text(signed.RootElement, "signature") != ManifestSignature)
                    throw new InvalidOperationException("ZIP 签名与服务端发布不一致。");
            foreach (var entry in entries)
                if (entry.Value.Length != Files[entry.Key].Size ||
                    ((entry.Value.ExternalAttributes >> 16) & 0xf000) == 0xa000)
                    throw new InvalidOperationException("ZIP 文件长度或类型无效：" + entry.Key);
            foreach (var row in changes.OrderBy(file => file.Path == LauncherName))
            {
                var from = PythonUpdateTrust.Within(staging, row.Path);
                Directory.CreateDirectory(Path.GetDirectoryName(from)!);
                using (var input = entries[row.Path].Open())
                using (var output = new FileStream(from, FileMode.CreateNew, FileAccess.Write, FileShare.None))
                {
                    var buffer = new byte[128 * 1024];
                    long remaining = row.Size;
                    int count;
                    while ((count = input.Read(buffer, 0, buffer.Length)) != 0)
                    {
                        if (count > remaining) throw new InvalidOperationException("ZIP 文件长度超出签名清单。");
                        remaining -= count;
                        output.Write(buffer, 0, count);
                    }
                    if (remaining != 0) throw new InvalidOperationException("ZIP 文件不完整。");
                    output.Flush(true);
                }
                if (!Matches(from, row)) throw new InvalidOperationException("ZIP 文件摘要无效：" + row.Path);
                if (row.Path == LauncherName) PythonResourceUpdater.ValidateLauncherPair(from);
                staged.Add(row.Path == LauncherName ? Path.GetFileName(launcher) : row.Path, from);
            }
        }
        if (CanSyncManifest && !ManifestMatches(root))
        {
            var source = PythonUpdateTrust.Within(staging, PythonUpdateTrust.ManifestName);
            PythonUpdateTransaction.Durable(source, ManifestBytes());
            staged.Add(PythonUpdateTrust.ManifestName, source);
        }
        // Keep the journal open until both the file set and the new process have been confirmed.
        PythonUpdateTransaction.ApplyLocked(root, cache, staged, () =>
        {
            RequireSingleLauncher(root, launcher);
            if (Differences(root, launcher).Count != 0 || (CanSyncManifest && !ManifestMatches(root)))
                throw new InvalidOperationException("安装后的文件或清单仍需修复。");
            validateInstalled();
        }, () => PythonResourceUpdater.ClientIsRunning(root), expectedBefore: expected, releaseOrder: delivery is null ? null : OrderRecord);
        // A cache cleanup failure after commit must not be reported as an installation failure.
        try
        {
            if (delivery is null) File.Delete(package);
            else foreach (var row in changes) File.Delete(Blob(cache,row));
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException) { }
    }
}
#endif
