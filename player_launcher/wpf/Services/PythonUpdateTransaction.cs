using System.IO;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;

namespace DNFLogin.Services;

// The per-client lock is shared by resource and DLL updates. A durable journal is
// committed before any replacement and recovered before checking client stamps.
public static class PythonUpdateTransaction
{
    public sealed record Entry(string Path,string? Before,string After);
    public sealed record Journal(int Version,string Root,string Job,Entry[] Files,string? ReleaseOrder=null);
    internal static string Canonical(string root) => Path.TrimEndingDirectorySeparator(Path.GetFullPath(root));
    private static string Key(string root)=>Convert.ToHexString(SHA256.HashData(Encoding.UTF8.GetBytes(Canonical(root).TrimEnd('\\').ToUpperInvariant())));
    private static string Pending(string root,string cache)=>System.IO.Path.Combine(cache,Key(root)+".transaction.json");
    public static FileStream Lock(string root,string cache)
    {
        PythonUpdateTrust.NoLinks(root);PythonUpdateTrust.NoLinks(cache);Directory.CreateDirectory(cache);
        var path=System.IO.Path.Combine(cache,Key(root)+".lock");PythonUpdateTrust.NoLinks(path);
        try{return new FileStream(path,FileMode.OpenOrCreate,FileAccess.ReadWrite,FileShare.None);}
        catch(IOException){throw new InvalidOperationException("此客户端正在更新，请等待另一个登录器完成。");}
    }
    public static void Durable(string path,byte[] bytes)
    {
        using var f=new FileStream(path,FileMode.CreateNew,FileAccess.Write,FileShare.None);f.Write(bytes);f.Flush(true);
    }
    private static void CopyDurable(string source,string destination)
    {
        using var input=File.OpenRead(source);using var output=new FileStream(destination,FileMode.CreateNew,FileAccess.Write,FileShare.None);
        input.CopyTo(output);output.Flush(true);
    }
    private static string? Current(string path)=>File.Exists(path)?PythonUpdateTrust.Hash(path):null;
    // A digest alone cannot prove who created a previously absent path. Record
    // the staged file's volume and index before the same-directory move.
    [System.Runtime.InteropServices.StructLayout(System.Runtime.InteropServices.LayoutKind.Sequential)]
    private struct FileIdentity
    {
        public uint Attributes, CreationLow, CreationHigh, AccessLow, AccessHigh,
            WriteLow, WriteHigh, Volume, LengthHigh, LengthLow, Links, IndexHigh, IndexLow;
    }
    [System.Runtime.InteropServices.DllImport("kernel32.dll", SetLastError=true)]
    private static extern bool GetFileInformationByHandle(Microsoft.Win32.SafeHandles.SafeFileHandle handle, out FileIdentity data);
    private static string Identity(string file)
    {
        using var handle = File.OpenHandle(file,FileMode.Open,FileAccess.Read,FileShare.Read);
        if (!GetFileInformationByHandle(handle, out var data) || (data.IndexLow == 0 && data.IndexHigh == 0))
            throw new IOException("无法确认更新文件归属，已停止写入。");
        return $"{data.Volume:X8}{data.IndexHigh:X8}{data.IndexLow:X8}{data.CreationHigh:X8}{data.CreationLow:X8}";
    }
    private static string Proof(string job, Entry item) =>
        Path.Combine(job,"added-"+Convert.ToHexString(SHA256.HashData(Encoding.UTF8.GetBytes(item.Path))));
    private static void CheckNewFile(string job,Entry item,string target)
    {
        if (item.Before is not null) return;
        var proof=Proof(job,item);
        PythonUpdateTrust.NoLinks(proof);
        var info = new FileInfo(proof);
        if (!info.Exists || info.Length!=40 || File.ReadAllText(proof)!=Identity(target))
            throw new InvalidOperationException("新增文件的来源无法确认，已保留文件和恢复记录，请核对："+item.Path);
    }

    internal static bool HasPending(string root, string cache)
    {
        var path = Pending(root, cache);
        PythonUpdateTrust.NoLinks(path);
        try { _ = File.GetAttributes(path); return true; }
        catch (FileNotFoundException) { return false; }
        catch (DirectoryNotFoundException) { return false; }
    }

    // Only the live owner knows which copies it created. Never sweep old transaction
    // directories or use data from a recovery journal to choose deletion targets.
    private static void RetireCopies(string job, List<Entry> owned, bool committed)
    {
        try
        {
            PythonUpdateTrust.NoLinks(job);
            var directories = new HashSet<string>(StringComparer.OrdinalIgnoreCase) { job };
            void Retire(string section, string name, string expected)
            {
                var file = PythonUpdateTrust.Within(Path.Combine(job, section), name);
                PythonUpdateTrust.NoLinks(file);
                if (Current(file) != expected) return;
                File.Delete(file);
                var dir = Path.GetDirectoryName(file);
                while (dir != null && !String.Equals(dir, job, StringComparison.OrdinalIgnoreCase))
                {
                    directories.Add(dir);
                    dir = Path.GetDirectoryName(dir);
                }
            }
            foreach (var item in owned)
            {
                Retire("new", item.Path, item.After);
                if (!committed && item.Before is not null)
                    Retire("previous", item.Path, item.Before);
            }
            foreach (var dir in directories.OrderByDescending(x => x.Length))
            {
                PythonUpdateTrust.NoLinks(dir);
                if (Directory.Exists(dir) && !Directory.EnumerateFileSystemEntries(dir).Any())
                    Directory.Delete(dir, recursive: false);
            }
        }
        catch (Exception e) when (e is IOException or UnauthorizedAccessException or InvalidOperationException)
        {
            // Locked, externally changed or linked cache files are left for manual review.
        }
    }

    internal static string CursorPath(string root, string cache) =>
        CursorFor(Canonical(root), cache);

    // Old builds used the raw spelling of the same installation. Read both
    // forms, never choosing an older order merely because of a trailing slash.
    internal static string LegacyCursorPath(string root, string cache)
    {
        var canonical = Canonical(root);
        return CursorFor(Path.EndsInDirectorySeparator(canonical) ? canonical : canonical + Path.DirectorySeparatorChar,cache);
    }

    private static string CursorFor(string root, string cache)
    {
        var hash = System.Security.Cryptography.SHA256.HashData(System.Text.Encoding.UTF8.GetBytes(root.ToUpperInvariant()));
        return Path.Combine(cache, "applied-client-release-" + Convert.ToHexString(hash) + ".txt");
    }

    // Keep ID and sequence together so an interrupted cursor write cannot split them.
    internal static string[]? ReadOrder(string root,string cache)
    {
        var primary=ReadOrderFile(CursorPath(root,cache)+".order");
        var other=ReadOrderFile(LegacyCursorPath(root,cache)+".order");
        if (primary is null) return other;
        if (other is null) return primary;
        long Sequence(string[] entry)=>long.Parse(entry[0],System.Globalization.CultureInfo.InvariantCulture);
        if (Sequence(primary)==Sequence(other) && !primary.SequenceEqual(other))
            throw new InvalidOperationException("同一安装目录存在冲突的更新记录，请保留缓存并核对。");
        return Sequence(primary)>=Sequence(other)?primary:other;
    }

    private static string[]? ReadOrderFile(string path)
    {
        PythonUpdateTrust.NoLinks(path);
        string text;
        try
        {
            using var file=File.OpenRead(path);
            if (file.Length>128) throw new InvalidOperationException("发布序号记录异常。");
            using var reader=new StreamReader(file,System.Text.Encoding.ASCII);
            text=reader.ReadToEnd();
        }
        catch (FileNotFoundException) { return null; }
        catch (DirectoryNotFoundException) { return null; }
        return ParseOrder(text);
    }

    private static string[] ParseOrder(string text)
    {
        var fields=text.Split(' ');
        if (fields.Length!=3 || fields[1].Length!=64 || !fields[1].All(Uri.IsHexDigit) ||
            fields[2].Length!=24 || !fields[2].All(Uri.IsHexDigit) ||
            !long.TryParse(fields[0],System.Globalization.NumberStyles.None,System.Globalization.CultureInfo.InvariantCulture,out var seq) || seq<1)
            throw new InvalidOperationException("发布序号记录异常。");
        return fields;
    }
    internal static void CommitOrder(string root,string cache,string record)
    {
        var next=ParseOrder(record);
        var previous=ReadOrder(root,cache);
        if (previous is not null && !previous.SequenceEqual(next) &&
            long.Parse(previous[0],System.Globalization.CultureInfo.InvariantCulture)>=long.Parse(next[0],System.Globalization.CultureInfo.InvariantCulture))
            throw new InvalidOperationException("恢复记录的发布序号与现有版本冲突，请核对。");
        var path=CursorPath(root,cache)+".order";
        if (File.Exists(path) && File.ReadAllText(path)==record) return;
        var tmp=path+"."+Guid.NewGuid().ToString("N");
        try
        {
            Durable(tmp,System.Text.Encoding.ASCII.GetBytes(record));
            File.Move(tmp,path,true);
        }
        finally { if (File.Exists(tmp)) File.Delete(tmp); }
    }

    public static void Recover(string root,string cache)
    {
        using var gate=Lock(root,cache);RecoverLocked(root,cache);
    }
    public static void RecoverLocked(string root,string cache)
    {
        root=Canonical(root);cache=Canonical(cache);
        var pending=Pending(root,cache);PythonUpdateTrust.NoLinks(pending);
        if(!HasPending(root,cache))return;
        if(new FileInfo(pending).Length>PythonUpdateTrust.MaxManifestBytes)throw new InvalidOperationException("更新恢复记录异常，请保留缓存并联系管理员。");
        var journal=JsonSerializer.Deserialize<Journal>(File.ReadAllBytes(pending))??throw new InvalidOperationException("更新恢复记录缺失。");
        if(journal.Version is not (1 or 2)||(journal.Version==2)!=(journal.ReleaseOrder is not null)||!Path.IsPathFullyQualified(journal.Root)||!string.Equals(root,Canonical(journal.Root),StringComparison.OrdinalIgnoreCase)||!string.Equals(System.IO.Path.GetDirectoryName(journal.Job),cache,StringComparison.OrdinalIgnoreCase)||!System.IO.Path.GetFileName(journal.Job).StartsWith("transaction-",StringComparison.Ordinal)||journal.Files.Length>100000)
            throw new InvalidOperationException("更新恢复记录不匹配，未修改客户端。");
        PythonUpdateTrust.NoLinks(journal.Job);
        if(PythonResourceUpdater.ClientIsRunning(root))throw new InvalidOperationException("有未完成的更新，请先退出游戏后恢复。");
        var names=new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        // Validate every backup and target before restoring any file.
        foreach(var entry in journal.Files)
        {
            var target=PythonUpdateTrust.Within(root,entry.Path);PythonUpdateTrust.NoLinks(target);
            if(!names.Add(entry.Path)||!IsHash(entry.After)||(entry.Before is not null&&!IsHash(entry.Before)))throw new InvalidOperationException("更新恢复记录无效。");
            var current=Current(target);
            if(journal.Version==2)
            {
                if (current!=entry.After)throw new InvalidOperationException("待提交的更新已被改动，请保留恢复记录并核对。");
                continue;
            }
            if(current!=entry.Before&&current!=entry.After)throw new InvalidOperationException("更新文件发生外部修改，已保留旧文件备份："+journal.Job);
            if(current==entry.After)CheckNewFile(journal.Job,entry,target);
            if(entry.Before is not null)
            {
                var backup=PythonUpdateTrust.Within(System.IO.Path.Combine(journal.Job,"previous"),entry.Path);PythonUpdateTrust.NoLinks(backup);
                if(Current(backup)!=entry.Before)throw new InvalidOperationException("更新备份校验失败，未继续写入："+journal.Job);
            }
        }
        if (journal.Version==2)
        {
            CommitOrder(root,cache,journal.ReleaseOrder!);
            File.Delete(pending);
            return;
        }
        foreach(var entry in journal.Files.Reverse())
        {
            var target=PythonUpdateTrust.Within(root,entry.Path);PythonUpdateTrust.NoLinks(target);
            var current=Current(target);if(current==entry.Before)continue;
            if(current!=entry.After)throw new InvalidOperationException("恢复期间文件发生变化，已保留备份。");
            if(entry.Before is null){CheckNewFile(journal.Job,entry,target);File.Delete(target);}
            else
            {
                var temporary=System.IO.Path.Combine(System.IO.Path.GetDirectoryName(target)!,".py90-restore-"+Guid.NewGuid().ToString("N"));
                try{CopyDurable(PythonUpdateTrust.Within(System.IO.Path.Combine(journal.Job,"previous"),entry.Path),temporary);File.Move(temporary,target,true);}
                finally{if(File.Exists(temporary))File.Delete(temporary);}
                if(Current(target)!=entry.Before)throw new InvalidOperationException("旧文件恢复校验失败，已保留备份。");
            }
        }
        File.Delete(pending);
    }
    private static bool IsHash(string v)=>v.Length==64&&v.All(c=>c is >= '0' and <= '9' or >= 'a' and <= 'f');
    public static PythonUpdateResult ApplyLocked(string root,string cache,IReadOnlyDictionary<string,string> files,Action validate,Func<bool> running,Action<int>? afterReplacement=null, IReadOnlyDictionary<string,string?>? expectedBefore=null, string? releaseOrder=null)
    {
        root=Canonical(root);cache=Canonical(cache);RecoverLocked(root,cache);
        if(running())throw new InvalidOperationException("请先退出游戏再更新。");
        var job=System.IO.Path.Combine(cache,"transaction-"+Guid.NewGuid().ToString("N"));Directory.CreateDirectory(job);
        var entries=new List<Entry>();var seen=new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        var proofs = new Dictionary<string,string>();
        var committingOrder = false;
        var committed = false;
        var safeToRetire = true;
        try
        {
            foreach(var pair in files)
            {
                var target=PythonUpdateTrust.Within(root,pair.Key);PythonUpdateTrust.NoLinks(target);PythonUpdateTrust.NoLinks(pair.Value);
                if(!seen.Add(pair.Key)||Directory.Exists(target))throw new InvalidOperationException("更新目标重名或与目录冲突。");
                var before=Current(target);var after=PythonUpdateTrust.Hash(pair.Value);
                if(expectedBefore is not null && expectedBefore.TryGetValue(pair.Key,out var baseline) && before!=baseline)
                    throw new InvalidOperationException("文件与更新前的版本不一致，已停止覆盖。");
                entries.Add(new(pair.Key,before,after));
                var staged=PythonUpdateTrust.Within(System.IO.Path.Combine(job,"new"),pair.Key);Directory.CreateDirectory(System.IO.Path.GetDirectoryName(staged)!);CopyDurable(pair.Value,staged);
                if(PythonUpdateTrust.Hash(staged)!=after)throw new InvalidOperationException("待安装文件发生变化。");
                if(before is not null)
                {
                    var backup=PythonUpdateTrust.Within(System.IO.Path.Combine(job,"previous"),pair.Key);Directory.CreateDirectory(System.IO.Path.GetDirectoryName(backup)!);CopyDurable(target,backup);
                    if(PythonUpdateTrust.Hash(backup)!=before)throw new InvalidOperationException("备份期间文件发生变化。");
                }
            }
            var pending=Pending(root,cache);var temporaryJournal=System.IO.Path.Combine(job,"journal.json");
            Durable(temporaryJournal,JsonSerializer.SerializeToUtf8Bytes(new Journal(1,root,job,entries.ToArray())));File.Move(temporaryJournal,pending);
            safeToRetire = false;
            try
            {
                int index=0;
                foreach(var entry in entries)
                {
                    if(running())throw new InvalidOperationException("游戏已启动，更新已停止。");
                    var target=PythonUpdateTrust.Within(root,entry.Path);PythonUpdateTrust.NoLinks(target);
                    if(Current(target)!=entry.Before)throw new InvalidOperationException("客户端文件已变化，未覆盖外部修改。");
                    Directory.CreateDirectory(System.IO.Path.GetDirectoryName(target)!);PythonUpdateTrust.NoLinks(target);
                    var temporary=System.IO.Path.Combine(System.IO.Path.GetDirectoryName(target)!,".py90-update-"+Guid.NewGuid().ToString("N"));
                    try
                    {
                        CopyDurable(PythonUpdateTrust.Within(System.IO.Path.Combine(job,"new"),entry.Path),temporary);
                        if (entry.Before is null)
                        {
                            var proof = Proof(job,entry);
                            var id = Identity(temporary);
                            Durable(proof, Encoding.ASCII.GetBytes(id));
                            proofs.Add(proof,id);
                        }
                        if(Current(target)!=entry.Before)throw new InvalidOperationException("复制期间客户端文件已变化，未覆盖外部修改。");
                        File.Move(temporary,target,entry.Before is not null);
                    }
                    finally{if(File.Exists(temporary))File.Delete(temporary);}
                    if(Current(target)!=entry.After)throw new InvalidOperationException("安装后的文件校验失败。");
                    afterReplacement?.Invoke(++index);
                }
                validate();
                if (releaseOrder is not null)
                {
                    // V1 rolls back. Once all files and the new launcher are verified,
                    // replace it atomically with a roll-forward record. A busy order
                    // file or a restart can no longer expose a lower release.
                    var ready = new Journal(2,root,job,entries.ToArray(),releaseOrder);
                    Durable(temporaryJournal,JsonSerializer.SerializeToUtf8Bytes(ready));
                    File.Move(temporaryJournal,pending,true);
                    committingOrder = true;
                    CommitOrder(root,cache,releaseOrder);
                }
                File.Delete(pending);
                committed = safeToRetire = true;
                return new(System.IO.Path.Combine(job,"previous"),entries.Count);
            }
            catch
            {
                if (committingOrder) throw;
                RecoverLocked(root,cache);
                safeToRetire = entries.All(item => Current(PythonUpdateTrust.Within(root, item.Path)) == item.Before);
                throw;
            }
        }
        finally
        {
            if (safeToRetire)
            {
                foreach (var proof in proofs)
                {
                    try
                    {
                        PythonUpdateTrust.NoLinks(proof.Key);
                        if (new FileInfo(proof.Key).Length==40 && File.ReadAllText(proof.Key)==proof.Value)
                            File.Delete(proof.Key);
                    }
                    catch (Exception e) when (e is IOException or UnauthorizedAccessException or InvalidOperationException) { }
                }
                RetireCopies(job, entries, committed);
            }
        }
    }
}
