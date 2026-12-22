using System.IO;
using System.Text.Json;

namespace DNFLogin.Services;

// The diagnostic launcher accepts an optional, short-lived request for its
// current authenticated worker. This file never holds a relay authorization.
internal static class LocalNativeAckMarker
{
    internal const string FileName = ".90us-local-ack.json";

    internal static object? Read(string path, string boot, uint member, string endpointDigest,
        long nowUnixMs, long lastWindow, out long acceptedWindow)
    {
        acceptedWindow = 0;
        if (member == 0 || boot.Length != 32 || endpointDigest.Length != 64 || !File.Exists(path))
            return null;

        try
        {
            using var stream = new FileStream(path, FileMode.Open, FileAccess.Read, FileShare.Read | FileShare.Delete);
            if (stream.Length is < 2 or > 1024)
                return null;

            using var doc = JsonDocument.Parse(stream, new JsonDocumentOptions { MaxDepth = 4 });
            var row = doc.RootElement;
            if (row.ValueKind != JsonValueKind.Object ||
                !row.TryGetProperty("boot", out var bootValue) || bootValue.ValueKind != JsonValueKind.String ||
                !string.Equals(boot, bootValue.GetString(), StringComparison.Ordinal) ||
                !row.TryGetProperty("pair", out var pair) || pair.ValueKind != JsonValueKind.Array ||
                pair.GetArrayLength() != 2 ||
                !pair[0].TryGetUInt32(out uint first) || !pair[1].TryGetUInt32(out uint second) ||
                first == 0 || second == 0 || first == second || (member != first && member != second) ||
                !row.TryGetProperty("start_unix_ms", out var start) || !start.TryGetInt64(out long window) ||
                window <= lastWindow || window < nowUnixMs || window > nowUnixMs + 5000 ||
                !row.TryGetProperty("duration_ms", out var duration) || !duration.TryGetInt32(out int durationMs) ||
                durationMs < 250 || durationMs > 30000)
                return null;

            acceptedWindow = window;
            return new {
                boot,
                pair = new[] { first, second },
                relay_url_sha256 = endpointDigest,
                start_unix_ms = window,
                duration_ms = durationMs,
                auto_slots = true
            };
        }
        catch (IOException) { return null; }
        catch (UnauthorizedAccessException) { return null; }
        catch (JsonException) { return null; }
        catch (InvalidOperationException) { return null; }
    }
}
