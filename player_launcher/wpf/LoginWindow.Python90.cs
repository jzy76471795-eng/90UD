#if PYTHON90
using System.Windows;
using System.Windows.Controls;
using System.Windows.Media;
using DNFLogin.Services;

namespace DNFLogin;

public partial class LoginWindow
{
    // A peer route can recover without restarting the game. Never take focus,
    // block the worker's stderr reader or turn a path notice into a login error.
    internal static void NotifyPeerPath(string code, string message, int gamePid, object? noticeSource = null)
    {
        var app = Application.Current;
        if (app == null || app.Dispatcher.HasShutdownStarted) return;
        try
        {
            app.Dispatcher.BeginInvoke(new Action(() =>
            {
                try
                {
                    if (app.MainWindow is not LoginWindow window || window.pythonRestarting) return;
                    if (code == "peer_exhausted_retired")
                    {
                        // Only drop this reader's deferred exhausted warning. Do not close
                        // visible notices or imply that a failed old path recovered.
                        if (gamePid > 0 && noticeSource != null &&
                            window.pendingPeerNotice is { } pending && pending.Exhausted &&
                            pending.Pid == gamePid && ReferenceEquals(pending.Source, noticeSource))
                        {
                            window.pendingPeerNotice = null;
                            window.Activated -= window.ShowPendingPeerNotice;
                        }
                        return;
                    }
                    bool recovered = code == "peer_recovered";
                    bool transient = recovered || code == "peer_reconnecting";
                    // An old warning must not reappear when the launcher is restored.
                    if (window.pendingPeerNotice?.Pid == gamePid)
                    {
                        window.pendingPeerNotice = null;
                        window.Activated -= window.ShowPendingPeerNotice;
                    }
                    if (window.ShowPeerNoticeInGame(message, gamePid, recovered)) return;
                    if (window._trayIcon is { Visible: true } tray)
                        tray.ShowBalloonTip(6000, "90US 组队直连", message, recovered
                            ? System.Windows.Forms.ToolTipIcon.Info : System.Windows.Forms.ToolTipIcon.Warning);
                    else if (window.IsActive && window.WindowState != WindowState.Minimized)
                        window.ShowToast(message, recovered ? Brushes.LightGreen : Brushes.Orange);
                    else if (!transient)
                    {
                        // Login minimizes the launcher even when it is not in the tray.
                        window.pendingPeerNotice = (message, Environment.TickCount64 + PartyPeerPolicy.NoticeIntervalMs, gamePid,
                            code == "peer_retry_exhausted", noticeSource);
                        window.Activated -= window.ShowPendingPeerNotice;
                        window.Activated += window.ShowPendingPeerNotice;
                    }
                }
                catch (InvalidOperationException) { }
                catch (System.ComponentModel.Win32Exception) { }
                catch (ArgumentException) { }
            }));
        }
        catch (InvalidOperationException) { }
    }

    private (string Text,long Expires,int Pid,bool Exhausted,object? Source)? pendingPeerNotice;
    private readonly Dictionary<int,PythonAnnouncementOverlay> peerBanners = new();
    private void ShowPendingPeerNotice(object? sender, EventArgs e)
    {
        Activated -= ShowPendingPeerNotice;
        var notice = pendingPeerNotice;
        pendingPeerNotice = null;
        if (notice is { } value && !pythonRestarting && Environment.TickCount64 < value.Expires)
            ShowToast(value.Text, Brushes.Orange);
    }

    private bool ShowPeerNoticeInGame(string message, int gamePid, bool recovered)
    {
        // Reuse the existing non-activating display only for the bound foreground
        // game. Never hide or close any other notification or report a receipt.
        if (gamePid <= 0) return false;
        // Replace only this game's previous peer banner (e.g. on fast recovery).
        if (peerBanners.Remove(gamePid, out var previous)) previous.Close();
        if (Application.Current.Windows.OfType<PythonAnnouncementOverlay>().Any(w => w.IsVisible))
            return false;
        for (var slot = 0; slot < GameProcessManager.SlotCount; slot++)
        {
            var game = GameProcessManager.GetProcess(slot);
            if (game is not { HasExited: false } || game.Id != gamePid) continue;
            game.Refresh();
            var target = game.MainWindowHandle;
            if (target == IntPtr.Zero) return false;
            var banner = new PythonAnnouncementOverlay(target, message, recovered ? 0x0090EE90u : 0x00ACDFFFu);
            if (banner.Begin())
            {
                peerBanners[gamePid] = banner;
                banner.Closed += (_, _) => peerBanners.Remove(gamePid);
                return true;
            }
            // Begin starts its timer even when the game is in the background.
            banner.Close();
            return false;
        }
        return false;
    }

    private readonly Dictionary<int,(PythonLauncherApi Api,PythonSession Session,string Runtime,string Account)> pythonSessions=new();
    private bool pythonChecking;
    private bool pythonInitialCheckDone;
    private bool pythonUpdating;
    private bool pythonRestarting;
    private Border? pythonUpdateProgress;
    private TextBlock? pythonUpdateProgressText;
    private void ShowPythonUpdateProgress(string message)
    {
        if(!pythonUpdating)return;
        if(pythonUpdateProgressText is not null){pythonUpdateProgressText.Text=message;return;}
        pythonUpdateProgressText=new TextBlock{Text=message,Foreground=Brushes.White,FontSize=13,
            TextWrapping=TextWrapping.Wrap,VerticalAlignment=VerticalAlignment.Center,Margin=new Thickness(12,10,14,10)};
        var grid=new Grid();grid.ColumnDefinitions.Add(new ColumnDefinition{Width=new GridLength(3)});
        grid.ColumnDefinitions.Add(new ColumnDefinition());
        var bar=new Border{Background=Brushes.LightGray,CornerRadius=new CornerRadius(1.5)};
        Grid.SetColumn(pythonUpdateProgressText,1);grid.Children.Add(bar);grid.Children.Add(pythonUpdateProgressText);
        pythonUpdateProgress=new Border{Background=new SolidColorBrush(Color.FromArgb(0xF2,0x18,0x18,0x1C)),
            CornerRadius=new CornerRadius(10),Margin=new Thickness(0,0,0,8),Child=grid};
        ToastContainer.Children.Add(pythonUpdateProgress);
    }
    private void ClearPythonUpdateProgress()
    {
        if(pythonUpdateProgress is not null)ToastContainer.Children.Remove(pythonUpdateProgress);
        pythonUpdateProgress=null;pythonUpdateProgressText=null;
    }

    private readonly System.Threading.SemaphoreSlim pythonResourceGate=new(1,1);
    private string pythonLastUpdateAttempt="";
    private DateTime pythonNextUpdateAttempt;
    private string pythonLastReadyResourceStamp="";
    private Uri? pythonRepairUri;
    private PythonCdkRedeemControl? _pythonCdkPage;
    private void ApplyPythonUi()
    {
        Title=LauncherPackage.Current?.DisplayName??"90US Python HTTPS 登录器";



        NavCdk.Visibility=Visibility.Visible;

        RegisterButton.Visibility=Visibility.Visible;
        ForgotPasswordButton.Visibility=Visibility.Visible;
        ForgotPasswordButton.Content="找回密码";
        ForgotPasswordButton.ToolTip="通过注册时设置的密保问题和答案重设密码";
        ConnectionStatusPanel.Visibility=Visibility.Collapsed;
        RememberCheckBox.IsEnabled=true;
        RememberCheckBox.ToolTip="在本机加密保存账号密码；取消勾选会删除保存的信息。";
        RestorePythonLogin();
        ModeStatusText.Text="Python HTTPS";

        StartPythonNotifications();

        if (_pythonCdkPage is null)
        {
            _pythonCdkPage = new PythonCdkRedeemControl(() => pythonSessions.Select(pair => new PythonCdkAccount(pair.Key, pair.Value.Account, pair.Value.Session.AccessToken)).ToArray()) { Margin = CdkHost.Margin, Visibility = Visibility.Collapsed };
            CdkHost.Children.Add(_pythonCdkPage);
        }
    }
    private bool pythonRememberEventsAttached;
    private void RestorePythonLogin()
    {
        if(pythonRememberEventsAttached)return;
        try
        {
            var saved=PythonRememberedLogin.Current().Read();
            foreach(var row in saved)
                { AccountTextBox.Text=row.Account; PasswordBox.Password=row.Password; }
            RememberCheckBox.IsChecked=saved.Count>0;
        }
        catch { ShowStatus("保存的密码无法读取，请重新输入账号和密码。",Brushes.OrangeRed); }
        RememberCheckBox.Unchecked+=(_,_)=>ClearPythonLogin();
        pythonRememberEventsAttached=true;
    }
    private void ClearPythonLogin()
    {
        try{PythonRememberedLogin.Current().Clear();}
        catch { ShowStatus("清除已保存密码失败，请检查登录器数据目录权限。",Brushes.OrangeRed); }
    }
    private async Task CheckPythonStartupAsync()
    {
        if (pythonChecking || pythonInitialCheckDone) return;
        pythonChecking = true;
        RefreshLoginButtons();
        try
        {
            ShowStatus("正在检查客户端更新…", Brushes.LightGray);
            var api = PublicPythonApi();
            var stage = await api.MetaAsync();
            SetPythonLoginStatus(true, "Python 登录服务就绪");
            try
            {
                await EnsurePythonResourcesAsync(api, stage, false);
                if (!pythonRestarting) ShowStatus("客户端检查完成，可以登录。", Brushes.LightGreen);
            }
            catch (InvalidOperationException error)
            {
                ShowStatus(error.Message, Brushes.OrangeRed);
            }
        }
        catch (Exception error)
        {
            SetPythonLoginStatus(false, PythonLoginStatusError(error));
            ShowStatus(OnlineStatusText.Text.TrimEnd('。', '，') + "，可点击登录重试。", Brushes.OrangeRed);
        }
        finally
        {
            pythonChecking = false;
            pythonInitialCheckDone = true;
            if (!pythonUpdating) ModeStatusText.Text = "Python HTTPS";
            RefreshLoginButtons();
        }
    }

    private void SetPythonLoginStatus(bool online, string message)
    {
        _isOnline = online;
        OnlineStatusText.Text = message;
        OnlineStatusText.Foreground = online ? Brushes.LightGreen : Brushes.OrangeRed;
    }

    private static string PythonLoginStatusError(Exception error) =>
        error is InvalidOperationException ? error.Message : "Python HTTPS 配置或证书不可用";

    private async Task<bool> EnsurePythonResourcesAsync(PythonLauncherApi api,PythonStage3 stage,bool force)
    {
        // Manual logins share the client directory and must each finish their resource check.
        if (!await pythonResourceGate.WaitAsync(force ? Timeout.Infinite : 0)) return false;
        try
        {
            if (pythonRestarting || _forceClose) return true;
            return await EnsurePythonResourcesCoreAsync(api, stage, force);
        }
        finally { pythonResourceGate.Release(); }
    }
    private async Task<bool> EnsurePythonResourcesCoreAsync(PythonLauncherApi api,PythonStage3 stage,bool force)
    {
        if(pythonUpdating)throw new InvalidOperationException("客户端正在更新，请稍候。");
        var root=PythonLauncherPaths.LauncherDirectory;
        PythonManagedRelease.RequireSingleLauncher(root, Environment.GetEnvironmentVariable("PY90_LAUNCHER_EXE") ?? Environment.ProcessPath ?? "");
        await Task.Run(()=>PythonUpdateTransaction.Recover(root,PythonResourceUpdater.CacheDirectory));
        var exe=System.IO.Path.Combine(root,"DFO.exe");var pvf=System.IO.Path.Combine(root,"Script.pvf");
        var cache = PythonResourceUpdater.CacheDirectory;
        var cursor = await Task.Run(() => PythonManagedRelease.ReadApplied(root, cache));
        var managed = await api.CurrentClientReleaseAsync(stage, cursor);
        pythonRepairUri = managed?.Repair;
        ClientRepairButton.Visibility = pythonRepairUri is null ? Visibility.Collapsed : Visibility.Visible;
        if (managed is not null)
        {
            if (await TryUseInstalledReleaseAsync(api, stage, managed, root, exe)) return false;
            var visited = new HashSet<string>(StringComparer.Ordinal);
            while (visited.Add(managed.ID) && visited.Count <= 64)
            {
                if (await EnsureManagedReleaseAsync(api, stage, managed, root, exe, force)) return true;
                if (managed.IsLatest) return false;
                managed = await api.CurrentClientReleaseAsync(stage, managed.ID)
                    ?? throw new InvalidOperationException("客户端发布顺序发生变化，请重新检查。");
            }
            throw new InvalidOperationException("客户端发布顺序异常，请重新检查。");
        }
        string Stamp(string path){var info=new System.IO.FileInfo(path);return info.Exists?$"{info.Length}:{info.LastWriteTimeUtc.Ticks}":"missing";}
        var original=Environment.GetEnvironmentVariable("PY90_LAUNCHER_EXE")??Environment.ProcessPath??"";
        var installed = await Task.Run(() =>
        {
            using var updateLock = PythonUpdateTransaction.Lock(root, cache);
            if (!PythonManagedRelease.TryValidateManualPackage(root, original, api.UpdateCertificatePem, stage))
                return false;
            PythonClientLauncher.ValidateClient(exe, stage);
            return true;
        });
        if (installed) return false;
        PythonManagedRelease.RequireConfiguredIfOrdered(root, cache);
        var release=await api.PvfLatestAsync();
        if(release.FileSha256!=stage.PvfSha256)
            throw new InvalidOperationException("服务器发布版本刚发生变化，请稍后重新检查。");
        var resourceStamp=release.Version+"|"+stage.PvfSha256+"|"+Stamp(pvf)+"|"+release.LauncherSha256+"|"+Stamp(original);
        // A repeated startup check can reuse an unchanged, already checked PVF.
        // An explicit login always hashes the PVF again before authentication.
        var retained = PythonClientLauncher.IsRetainedProfile(stage.PvfSha256);
        if(!retained&&!force&&pythonLastReadyResourceStamp==resourceStamp&&System.IO.File.Exists(exe))return false;
        var validExe=await Task.Run(()=>System.IO.File.Exists(exe));
        var localPvf=await Task.Run(()=>System.IO.File.Exists(pvf)?PythonClientLauncher.Sha256(pvf):"");
        bool needsRepair = false;
        var needsLauncher = release.LauncherSha256 is string expectedLauncher &&
            await Task.Run(() => PythonUpdateTrust.Hash(original) != expectedLauncher);
        if (validExe && localPvf == stage.PvfSha256 && !needsLauncher)
        {
            if (retained)
            {
                needsRepair = await Task.Run(() =>
                {
                    using var gate = PythonUpdateTransaction.Lock(root, cache);
                    if (PythonUpdateTransaction.HasPending(root, cache))
                        throw new InvalidOperationException("客户端有待恢复的更新，请重开登录器后重试。");
                    if (System.IO.File.Exists(System.IO.Path.Combine(root, PythonUpdateTrust.ManifestName)))
                        throw new InvalidOperationException("现有手动清单未通过验证，请先核对登录器与完整签名更新包。");
                    return PythonClientLauncher.NeedsRetainedRepair(root, stage.Patches);
                });
                if (!needsRepair)
                {
                    if (release.LauncherSha256 is null)
                        ShowStatus("未找到安装清单，已核对 13 件原版资源，请检查登录器版本与快捷方式。", Brushes.OrangeRed);
                    return false;
                }
                if (string.IsNullOrWhiteSpace(release.ClientDownloadUrl))
                    throw new InvalidOperationException("客户端缺少必要文件，当前没有完整修复包，请使用完整签名安装包补齐。");
            }
            else
            {
                try { await Task.Run(() => PythonClientLauncher.ValidateComponents(root, stage.Patches)); }
                catch (InvalidOperationException) { needsRepair = true; }
                if (!needsRepair) { pythonLastReadyResourceStamp=resourceStamp; return false; }
            }
        }
        pythonLastReadyResourceStamp="";
        var signature=release.Version+"|"+release.DownloadUrl+"|"+release.ClientDownloadUrl+"|"+localPvf+"|"+release.LauncherSha256;
        if (!force && release.LauncherSha256 is string target &&
            PythonLauncherSelfUpdate.RecentlyFailed(root, target))
            throw new InvalidOperationException("上次签名更新未完成，已恢复原文件。可点击登录重试。");
        if(!force && pythonLastUpdateAttempt==signature && DateTime.UtcNow < pythonNextUpdateAttempt)
            throw new InvalidOperationException("客户端等待重试，可点击登录重新检查。");
        pythonNextUpdateAttempt=DateTime.UtcNow.AddSeconds(30);
        pythonLastUpdateAttempt=signature;
        // Missing members of an otherwise current client require a complete signed resource package.
        var retainedRepair = retained && needsRepair;
        var repairLauncher = retainedRepair ? (release.LauncherSha256 ?? await Task.Run(() => PythonUpdateTrust.Hash(original))) : null;
        var address=PythonResourceUpdater.DownloadAddress(release,!retainedRepair && validExe &&
            (release.LauncherSha256 is not null || !needsRepair || string.IsNullOrWhiteSpace(release.ClientDownloadUrl)));
        if(GameProcessManager.AnyRunning||PythonResourceUpdater.ClientIsRunning(root))throw new InvalidOperationException("请先退出游戏，再更新客户端。");
        // Validate restart location before changing any client files.
        var restart=PythonResourceUpdater.RestartPlan(original,root,Environment.ProcessId);
        pythonUpdating=true;RefreshLoginButtons();
        ShowStatus("客户端版本不匹配，正在自动下载更新；完成后会重新打开登录器。",Brushes.LightGray);
        try
        {
            var progress=new Progress<string>(ShowPythonUpdateProgress);
            using var downloadClient=api.DownloadClient(address);
            var result=await PythonResourceUpdater.UpdateAsync(address,root,stage.PvfSha256,stage.ExeSha256,original,
                () =>
                {
                    if (retainedRepair)
                    {
                        if (PythonUpdateTrust.Hash(original) != repairLauncher)
                            throw new InvalidOperationException("补齐资源期间登录器已变更，请重新检查。");
                        PythonClientLauncher.ValidateRetainedFiles(root);
                    }
                    PythonClientLauncher.ValidateClient(exe,stage);
                },progress,suppliedClient:downloadClient,
                trustedCertificatePem:api.UpdateCertificatePem,expectedVersion:release.Version,
                preservedRelativePaths:PythonClientLauncher.PairedComponentsForUpdate(root, allowRepair:true),
                expectedLauncher:validExe && !retainedRepair ? release.LauncherSha256 : null);
            if (!result.LauncherRestartScheduled)
            {
                using var helper=System.Diagnostics.Process.Start(restart)
                    ??throw new InvalidOperationException("更新已完成，自动重开失败，请手动重新打开登录器。");
            }
            pythonRestarting=true;_forceClose=true;System.Windows.Application.Current.Shutdown();return true;
        }
        catch(InvalidOperationException error)
        {
            ClientDiagnostics.Append(LauncherPackage.ConfigurationDirectory,"launcher-update.log", "资源验收未完成 " + error.Message);
            throw;
        }
        catch(Exception error)
        {
            ClientDiagnostics.Append(LauncherPackage.ConfigurationDirectory,"launcher-update.log",
                "资源更新未完成 " + error.GetType().Name + " HResult=" + error.HResult + " " + error.Message + " " + error.StackTrace);
            throw new InvalidOperationException("客户端自动更新未完成，请检查下载链接、网络或文件占用后重试。",error);
        }
        finally{pythonUpdating=false;ClearPythonUpdateProgress();RefreshLoginButtons();}
    }

    private void OpenClientRepair_Click(object sender, RoutedEventArgs e)
    {
        if (pythonRepairUri is not Uri address) return;
        try { System.Diagnostics.Process.Start(new System.Diagnostics.ProcessStartInfo(address.AbsoluteUri) { UseShellExecute = true }); }
        catch (Exception) { ShowStatus("无法打开完整修复包地址。", Brushes.OrangeRed); }
    }

    private async Task<bool> TryUseInstalledReleaseAsync(PythonLauncherApi api, PythonStage3 stage,
        PythonManagedRelease selected, string root, string exe)
    {
        if (!PythonManagedRelease.SupportsManualInstall) return false;
        var latest = selected.IsLatest ? selected : await api.CurrentClientReleaseAsync(stage);
        if (latest is null || !latest.IsLatest) return false;
        latest.CheckOrder(root, PythonResourceUpdater.CacheDirectory);
        // A signed, ordered L target explicitly requests restoration. An ordinary legacy
        // channel without delivery metadata must still preserve a valid manual installation.
        var manual = latest.IsManualPredecessor && !latest.IsOrderedRestore;
        if (!manual && selected.IsLatest) return false;
        var launcher = Environment.GetEnvironmentVariable("PY90_LAUNCHER_EXE") ?? Environment.ProcessPath ?? "";
        var cache = PythonResourceUpdater.CacheDirectory;
        return await Task.Run(() =>
        {
            using var updateLock = PythonUpdateTransaction.Lock(root, cache);
            if (manual)
                latest.ValidateManualInstall(root, launcher, api.UpdateCertificatePem, stage);
            else if (latest.Differences(root, launcher).Count != 0)
                return false;
            PythonClientLauncher.ValidateClient(exe, stage);
            if (!manual && latest.Status != "paused") latest.MarkVerifiedCurrent(root, cache, launcher);
            return true;
        });
    }

    private async Task<bool> EnsureManagedReleaseAsync(PythonLauncherApi api, PythonStage3 stage,
        PythonManagedRelease update, string root, string exe, bool force)
    {
        var launcher = Environment.GetEnvironmentVariable("PY90_LAUNCHER_EXE") ?? Environment.ProcessPath ?? "";
        var cache = PythonResourceUpdater.CacheDirectory;
        var changes = await Task.Run(() => update.Differences(root, launcher, onlyPackaged: true));
        if (changes.Count == 0)
        {
            changes = await Task.Run(() =>
            {
                using var updateLock = PythonUpdateTransaction.Lock(root, cache);
                var pending = update.Differences(root, launcher);
                if (pending.Count != 0) return pending;
                if (update.IsLatest) PythonClientLauncher.ValidateClient(exe, stage);
                if (update.Status != "paused") update.MarkVerifiedCurrent(root, cache, launcher);
                return pending;
            });
            if (changes.Count == 0) return false;
        }
        update.CheckCoverage(root, launcher, changes);
        if (!force && (PythonLauncherSelfUpdate.RecentlyFailed(root, update.ID) ||
            pythonLastUpdateAttempt == update.ID && DateTime.UtcNow < pythonNextUpdateAttempt))
            throw new InvalidOperationException("客户端更新等待重试，可点击登录重新检查。");
        if (GameProcessManager.AnyRunning || PythonResourceUpdater.ClientIsRunning(root))
            throw new InvalidOperationException("请先退出游戏，再更新客户端。");
        pythonLastUpdateAttempt = update.ID;
        pythonNextUpdateAttempt = DateTime.UtcNow.AddSeconds(30);
        pythonUpdating = true;
        RefreshLoginButtons();
        ShowStatus(update.PendingCount > 1
            ? $"按发布顺序更新，剩余 {update.PendingCount} 个更新包。"
            : "正在准备下载更新包…", Brushes.LightGray);
        var job = System.IO.Path.Combine(cache, Guid.NewGuid().ToString("N"));
        bool handedOff = false;
        try
        {
            var progress = new Progress<string>(ShowPythonUpdateProgress);
            using var download = api.DownloadClient(update.ZIP);
            handedOff = await Task.Run(async () =>
            {
                using var updateLock = PythonUpdateTransaction.Lock(root, cache);
                await update.EnsureDownloadedAsync(root, cache, download, progress, launcher, api.DownloadClient).ConfigureAwait(false);
                var cursor = PythonManagedRelease.ReadApplied(root, cache);
                var latest = await api.CurrentClientReleaseAsync(stage, cursor).ConfigureAwait(false);
                if (latest is null || !latest.SamePlan(update) || latest.Status == "paused")
                    throw new InvalidOperationException("发布已变更，请重新检查更新。");
                var pending = latest.Differences(root, launcher);
                if (pending.Count == 0)
                {
                    if (latest.IsLatest) PythonClientLauncher.ValidateClient(exe, stage);
                    latest.MarkVerifiedCurrent(root, cache, launcher);
                    return false;
                }
                latest.CheckCoverage(root, launcher, pending);
                System.IO.Directory.CreateDirectory(job);
                if (pending.Any(row => row.Path == PythonManagedRelease.LauncherName))
                {
                    PythonLauncherSelfUpdate.Schedule(root, launcher, cache, job, update.LauncherSHA,
                        update.Version, update.Pvf, update.Exe, update.ID, update.PlanId);
                    return true;
                }
                latest.InstallLocked(root, launcher, cache, job, mayReplaceLauncher: false,
                    validateInstalled: () => { if (latest.IsLatest) PythonClientLauncher.ValidateClient(exe, stage); });
                latest.MarkApplied(root, cache, launcher);
                return false;
            });
            if (!handedOff) return false;
            pythonRestarting = true;
            _forceClose = true;
            System.Windows.Application.Current.Shutdown();
            return true;
        }
        catch (System.IO.IOException error)
        {
            ClientDiagnostics.Append(LauncherPackage.ConfigurationDirectory, "launcher-update.log", error.Message);
            throw new InvalidOperationException("更新未完成，下次检查会继续补齐。", error);
        }
        finally
        {
            if (!handedOff) PythonResourceUpdater.CleanDownload(job);
            pythonUpdating = false;
            ClearPythonUpdateProgress();
            RefreshLoginButtons();
        }
    }

    private bool EnsurePartyPeerChoice()
    {
        var settings = AppConfig.Settings;
        if (!PartyPeerPolicy.NeedsChoice(settings.PartyPeerMode, settings.PartyPeerChoiceConfirmed, settings.PartyPeerIPv6Confirmed))
            return true;

        var panel = new StackPanel { Margin = new Thickness(24, 20, 24, 20) };
        var dialog = new Window
        {
            Owner = this, WindowStartupLocation = WindowStartupLocation.CenterOwner,
            Title = "90US · 组队方式", ShowInTaskbar = false, ResizeMode = ResizeMode.NoResize,
            Width = 576, SizeToContent = SizeToContent.Height, Background = new SolidColorBrush(Color.FromRgb(32,34,42)),
            Content = panel
        };
        void Paragraph(string text, bool title = false) => panel.Children.Add(new TextBlock
        {
            Text = text, Foreground = title ? Brushes.White : Brushes.Gainsboro,
            TextWrapping = TextWrapping.Wrap, FontSize = title ? 18 : 14,
            FontWeight = title ? FontWeights.SemiBold : FontWeights.Normal,
            Margin = new Thickness(0, 0, 0, 12)
        });
        Paragraph("选择组队方式", true);
        Paragraph("正式服处理组队信令。组队同步数据只通过玩家间的 UDP 或 WSS 直传。直连失败时，服务器不会代转。单人游戏不受影响。");
        Paragraph("仅同机　只与本机其他游戏窗口直连，不向其他设备共享组队地址。");
        Paragraph("自动 IPv4　支持同机、局域网和跨网。跨设备时向获授权的队友共享 IPv4 地址和端口，包括公网地址，可能临时监听公网端口。");
        Paragraph("自动 IPv4+IPv6　包含自动 IPv4。选择此项即同意额外向获授权的队友共享可用的 IPv6 地址和端口，可能包含公网 IPv6 地址。");
        Paragraph("选择后继续启动。以后可在登录器「设置」中更改，下次启动游戏时生效。");
        var actions = new WrapPanel { HorizontalAlignment = HorizontalAlignment.Right };
        panel.Children.Add(actions);
        string? choice = null;
        void AddAction(string label, string? mode)
        {
            var button = new Button
            {
                Content = label, IsCancel = mode == null, IsDefault = false, MinWidth = 92,
                Padding = new Thickness(12, 8, 12, 8), Margin = new Thickness(8, 0, 0, 0), FontSize = 14
            };
            if (mode != null)
                button.Click += (_, _) => { choice = mode; dialog.DialogResult = true; };
            actions.Children.Add(button);
        }
        AddAction("取消启动", null);
        AddAction("仅同机", "local");
        AddAction("自动 IPv4", "auto4");
        AddAction("自动 IPv4+IPv6", "auto46");
        // Neither Enter nor closing the dialog can opt the player into sharing.
        if (dialog.ShowDialog() != true || choice == null) return false;
        SettingsPage.ConfirmPeerMode(choice);
        return true;
    }

    private async Task LoginPythonAsync(string account,string password)
    {
        if (pythonUpdating || !pythonInitialCheckDone || _isLoggingIn || !HasFreeLoginSlot) return;
        var slot = GameProcessManager.MainSlot;
        _isLoggingIn = true;
        RefreshLoginButtons();
        PythonLauncherApi? api=null;PythonSession? session=null;string? runtime=null;
        try
        {
            if(string.IsNullOrWhiteSpace(account)||string.IsNullOrEmpty(password))throw new InvalidOperationException("请填写账号和密码。");
            if (!EnsurePartyPeerChoice()) return;
            api=PythonClientLauncher.CreateApi();
            ShowStatus("正在校验 Python 登录服务和客户端…",Brushes.LightGray);
            PythonStage3 meta;
            try
            {
                meta = await api.MetaAsync();
                SetPythonLoginStatus(true, "Python 登录服务就绪");
            }
            catch (Exception error)
            {
                SetPythonLoginStatus(false, PythonLoginStatusError(error));
                throw;
            }
            if (!HasFreeLoginSlot) return;
            if(await EnsurePythonResourcesAsync(api,meta,true))return;
            var clientExe=PythonClientLocation.RequireExecutable();
            await Task.Run(() =>
            {
                if (PythonClientLauncher.IsRetainedProfile(meta.PvfSha256))
                    PythonClientLauncher.CheckLegacyLauncherCopy(PythonLauncherPaths.LauncherDirectory,
                        Environment.GetEnvironmentVariable("PY90_LAUNCHER_EXE") ?? Environment.ProcessPath ?? "");
                PythonClientLauncher.ValidateClient(clientExe,meta);
            });
            ShowStatus("正在通过 HTTPS 验证账号…",Brushes.LightGray);
            session=await api.LoginAsync(account,password,meta);
            var plan=await Task.Run(()=>PythonClientLauncher.ValidateClient(clientExe,session.Stage));
            var key=session.Stage.PvfProfile=="keyset96"?await api.KeyAsync(session):null;
            ShowStatus("认证成功，正在校验 PVF 并挂起启动客户端…",Brushes.LightGray);
            var relay=await api.PartyRelayAsync(session);
            var launched=await PythonClientLauncher.LaunchAsync(plan,session,key,relay);runtime=launched.RuntimeDirectory;key=null;
            pythonSessions[slot]=(api,session,runtime,account);api=null;session=null;
            GameProcessManager.RegisterProcess(slot,launched.Process,account);
            _pythonCdkPage?.RefreshAccounts();
            AccountTextBox.Clear();
            PasswordBox.Clear();
            StartGameAnnouncementStream(slot);
            ShowStatus("客户端已启动",Brushes.LightGreen);
            if (slot == GameProcessManager.MainSlot)
            {
                if(RememberCheckBox.IsChecked==true)
                {
                    try{PythonRememberedLogin.Current().Save(slot,account,password);}
                    catch { ShowStatus("游戏已启动，但密码未能保存，请检查数据目录权限。",Brushes.OrangeRed); }
                }
                else ClearPythonLogin();
            }
            WindowState=WindowState.Minimized;
        }
        catch(InvalidOperationException ex){ShowStatus(ex.Message,Brushes.OrangeRed);}
        catch{ShowStatus("Python 客户端启动未完成，请核对 HTTPS 配置、证书和完整客户端。",Brushes.OrangeRed);}
        finally
        {
            if(api is not null){if(session is not null)try{await api.LogoutAsync(session);}catch{}api.Dispose();if(runtime is not null)PythonClientLauncher.Cleanup(runtime);}
            _isLoggingIn = false;
            RefreshLoginButtons();
        }
    }
    private async void RemovePythonSession(int slot)
    {
        if(!pythonSessions.Remove(slot,out var saved))return;
        _releasingLoginSlot = true;
        try
        {
            StopGameAnnouncementStream(slot);
            _pythonCdkPage?.RefreshAccounts();
            RefreshLoginButtons();
            try { await saved.Api.LogoutAsync(saved.Session); } catch { }
        }
        finally
        {
            try { saved.Api.Dispose(); PythonClientLauncher.Cleanup(saved.Runtime); }
            finally
            {
                _releasingLoginSlot = false;
                if (!_forceClose && !pythonRestarting) RefreshLoginButtons();
            }
        }
    }
}
#endif
