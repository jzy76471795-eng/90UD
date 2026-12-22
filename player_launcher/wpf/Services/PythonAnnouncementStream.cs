using System.IO;
using System.Runtime.CompilerServices;
using System.Text;
using System.Text.Json;

namespace DNFLogin.Services;

internal static class PythonAnnouncementStream
{
    private const int MaxEventCharacters = 8192;

    internal static async IAsyncEnumerable<JsonElement> ReadAsync(
        Stream stream, [EnumeratorCancellation] CancellationToken cancellation = default)
    {
        using var reader = new StreamReader(stream, Encoding.UTF8, false, 1024, leaveOpen: true);
        using var timeout = CancellationTokenSource.CreateLinkedTokenSource(cancellation);
        var buffer = new char[1024];
        var line = new StringBuilder();
        var data = new StringBuilder();
        bool afterCarriageReturn = false;
        while (true)
        {
            timeout.CancelAfter(TimeSpan.FromSeconds(75));
            int count = await reader.ReadAsync(buffer.AsMemory(), timeout.Token).ConfigureAwait(false);
            timeout.CancelAfter(Timeout.InfiniteTimeSpan);
            if (count == 0) yield break;
            for (int i = 0; i < count; i++)
            {
                char value = buffer[i];
                bool skipLineFeed = afterCarriageReturn && value == '\n';
                afterCarriageReturn = value == '\r';
                if (skipLineFeed) continue;
                if (value is not ('\r' or '\n'))
                {
                    if (line.Length >= MaxEventCharacters) throw new InvalidDataException("滚屏公告消息过长。");
                    line.Append(value);
                    continue;
                }

                if (line.Length == 0)
                {
                    if (data.Length == 0) continue;
                    using var document = JsonDocument.Parse(data.ToString());
                    data.Clear();
                    yield return document.RootElement.Clone();
                    continue;
                }

                string field = line.ToString();
                line.Clear();
                if (!field.StartsWith("data:", StringComparison.Ordinal)) continue;
                int start = field.Length > 5 && field[5] == ' ' ? 6 : 5;
                if (data.Length + field.Length - start + 1 > MaxEventCharacters)
                    throw new InvalidDataException("滚屏公告消息过长。");
                data.Append(field, start, field.Length - start).Append('\n');
            }
        }
    }
}
