#if PYTHON90
using System.Globalization;
using System.IO;
using System.Net;
using System.Net.Http;
using System.Text.Json;
using System.Windows;
using System.Windows.Media;
using DNFLogin.Services;

namespace DNFLogin;
public partial class LoginWindow
{
    private CancellationTokenSource? pythonNotifications;
    private bool pythonNoticesLoading;
    private PythonLauncherApi? pythonPublicApi;
    private PythonLauncherApi PublicPythonApi() => pythonPublicApi ??= PythonClientLauncher.CreateApi();

    private sealed class GameAnnouncementConnection(CancellationToken owner)
    {
        public readonly CancellationTokenSource Source = CancellationTokenSource.CreateLinkedTokenSource(owner);
        public long Cursor = -1;
        public PythonAnnouncementOverlay? Overlay;
    }

    private readonly Dictionary<int, GameAnnouncementConnection> gameAnnouncementConnections = new();

    private static JsonElement PythonData(JsonElement doc) => doc.TryGetProperty("data", out var data) ? data : doc;

    private void StartPythonNotifications()
    {
        if (pythonNotifications is not null) return;
        pythonNotifications = new CancellationTokenSource();
        Closed += (_, _) =>
        {
            pythonNotifications.Cancel();
            pythonPublicApi?.Dispose();
            foreach (var slot in gameAnnouncementConnections.Keys.ToArray()) StopGameAnnouncementStream(slot);
        };
        _ = LoadPythonNoticesAsync(pythonNotifications.Token);
    }

    private async Task LoadPythonNoticesAsync(CancellationToken cancel)
    {
        if (cancel.IsCancellationRequested || pythonNoticesLoading || _serverNotices is not null)
            return;
        pythonNoticesLoading = true;
        try
        {
            var result = await PublicPythonApi().NoticesAsync(cancel);
            if (cancel.IsCancellationRequested) return;
            var rows = new List<PlayerNotice>();
            foreach (var row in PythonData(result).GetProperty("notices").EnumerateArray())
            {
                var title = NoticeText(row, "title");
                if (!string.IsNullOrWhiteSpace(title))
                    rows.Add(PlayerNotice.FromTitle(title, NoticeText(row, "notice_date"), NoticeText(row, "body")));
            }
            ApplyNoticesToPanel(rows);
        }
        catch (OperationCanceledException) when (cancel.IsCancellationRequested) { }
        catch
        {
            if (!cancel.IsCancellationRequested) ServerNoticeStatus.Text = "暂时无法获取公告，点击公告页重试";
        }
        finally
        {
            pythonNoticesLoading = false;
        }
    }

    private static string NoticeText(JsonElement row, string key) =>
        row.ValueKind == JsonValueKind.Object && row.TryGetProperty(key, out var value) && value.ValueKind == JsonValueKind.String
            ? value.GetString() ?? "" : "";

    private void StartGameAnnouncementStream(int slot)
    {
        if (pythonNotifications is null || pythonNotifications.IsCancellationRequested ||
            !GameProcessManager.IsRunning(slot) || !pythonSessions.TryGetValue(slot, out var owner)) return;
        StopGameAnnouncementStream(slot);
        var connection = new GameAnnouncementConnection(pythonNotifications.Token);
        gameAnnouncementConnections.Add(slot, connection);
        _ = FollowGameAnnouncementsAsync(slot, owner.Api, owner.Session.AccessToken, connection);
    }

    private void StopGameAnnouncementStream(int slot)
    {
        if (!gameAnnouncementConnections.Remove(slot, out var connection)) return;
        connection.Source.Cancel();
        connection.Overlay?.Close();
    }

    private async Task FollowGameAnnouncementsAsync(int slot, PythonLauncherApi api, string token,
        GameAnnouncementConnection connection)
    {
        var cancellation = connection.Source.Token;
        int retryDelaySeconds = 2;
        try
        {
            while (!cancellation.IsCancellationRequested && GameProcessManager.IsRunning(slot))
            {
                long connectedAt = Environment.TickCount64;
                try
                {
                    await foreach (var data in api.StreamAnnouncementsAsync(token, connection.Cursor, cancellation))
                        await DisplayGameAnnouncementAsync(slot, api, token, connection, data, cancellation);
                }
                catch (OperationCanceledException) when (cancellation.IsCancellationRequested) { break; }
                catch (HttpRequestException error) when (error.StatusCode is
                    HttpStatusCode.Unauthorized or HttpStatusCode.Forbidden or HttpStatusCode.NotFound or HttpStatusCode.Gone)
                {
                    // No polling fallback on an older gateway. A new game session will subscribe again.
                    break;
                }
                catch (Exception error) when (error is HttpRequestException or IOException or InvalidDataException
                    or JsonException or OperationCanceledException)
                {
                    // Reconnect with the last displayed cursor. Do not log tokens or notice payloads.
                }

                if (Environment.TickCount64 - connectedAt >= 30_000) retryDelaySeconds = 2;
                await Task.Delay(TimeSpan.FromSeconds(retryDelaySeconds), cancellation);
                retryDelaySeconds = Math.Min(retryDelaySeconds * 2, 30);
            }
        }
        catch (OperationCanceledException) when (cancellation.IsCancellationRequested) { }
        finally
        {
            if (gameAnnouncementConnections.TryGetValue(slot, out var current) && ReferenceEquals(current, connection))
                gameAnnouncementConnections.Remove(slot);
            connection.Source.Dispose();
        }
    }

    private async Task DisplayGameAnnouncementAsync(int slot, PythonLauncherApi api, string token,
        GameAnnouncementConnection connection, JsonElement data, CancellationToken cancellation)
    {
        if (data.ValueKind != JsonValueKind.Object || !data.TryGetProperty("cursor", out var cursor) ||
            cursor.ValueKind != JsonValueKind.Number || !cursor.TryGetInt64(out long next) || next <= connection.Cursor ||
            !data.TryGetProperty("announcement", out var notice)) return;
        if (notice.ValueKind == JsonValueKind.Null)
        {
            connection.Cursor = next;
            return;
        }
        if (notice.ValueKind != JsonValueKind.Object) return;
        var content = NoticeText(notice, "content");
        var colorText = NoticeText(notice, "color");
        if (content.Length is < 1 or > 400 || colorText.Length != 10 ||
            !uint.TryParse(colorText.AsSpan(2), NumberStyles.HexNumber, CultureInfo.InvariantCulture, out uint color) ||
            !notice.TryGetProperty("id", out var id) || id.ValueKind != JsonValueKind.Number ||
            !id.TryGetInt64(out long announcementId) || announcementId != next)
        {
            connection.Cursor = next;
            return;
        }

        IntPtr window = IntPtr.Zero;
        while (!cancellation.IsCancellationRequested && GameProcessManager.GetProcess(slot) is { HasExited: false } game)
        {
            game.Refresh();
            window = game.MainWindowHandle;
            if (window != IntPtr.Zero) break;
            await Task.Delay(250, cancellation);
        }
        if (window == IntPtr.Zero || cancellation.IsCancellationRequested) return;

        var overlay = new PythonAnnouncementOverlay(window, content, color);
        connection.Overlay = overlay;
        var closed = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        overlay.Closed += (_, _) =>
        {
            if (ReferenceEquals(connection.Overlay, overlay)) connection.Overlay = null;
            closed.TrySetResult();
        };
        overlay.FirstDisplayed += async () =>
        {
            if (cancellation.IsCancellationRequested) return;
            connection.Cursor = next;
            try { await api.AcknowledgeAnnouncementAsync(token, announcementId, cancellation); } catch { }
        };
        try
        {
            overlay.Begin();
            await closed.Task.WaitAsync(cancellation);
        }
        finally
        {
            if (ReferenceEquals(connection.Overlay, overlay)) overlay.Close();
        }
    }
}
#endif
