using System.Globalization;
using System.Text;
using System.Text.Json;

sealed class FeaturePanels
{
    internal const uint FirstAction = 32;
    internal const int MaxReplyBytes = 65536;
    private const int SupervisionPageSize = 100;
    private string? collectionSession;
    private string? buffSession;
    private string? supervisionSession;
    private sealed record PreparedBox(Args Request, string Target);
    private PreparedBox? preparedBox;
    private sealed record PreparedUpgrade(Args Request, string Target);
    private PreparedUpgrade? preparedUpgrade;

    internal const int MaxReasonBytes = 240;

    internal readonly record struct Args(uint Action, uint A, uint B, uint C, uint D, ulong Instance)
    {
        internal static Args Read(Request head, ReadOnlySpan<byte> tail) => new(
            head.Action, head.Pickup, head.Mask, BitConverter.ToUInt32(tail),
            BitConverter.ToUInt32(tail[4..]), BitConverter.ToUInt64(tail[8..]));

        private bool ValidRange => C > 0 && Instance <= uint.MaxValue && Instance >= C && Instance - C <= 6;

        internal bool Valid => Action switch
        {
            32 or 35 => A == 0 && B == 0 && C == 0 && D == 0 && Instance == 0,
            33 => A > 0 && B == 0 && C == 0 && D == 0 && Instance == 0,
            34 => A > 0 && B < 4096 && C > 0 && D == 0 && Instance == 0,
            36 => A is 1 or 2 && B <= ushort.MaxValue && C == 0 && D == 0 && Instance == 0,
            37 => A is 1 or 2 && (B < 27 || B == uint.MaxValue) && C == 0 && D == 0 && Instance == 0,
            39 => A is 1 or 2 && B < 27 && C == 0 && D == 0 && Instance == 0,
            38 => A is 1 or 2 && (B is 0 or 1 or 3 or 7) && C < 4096 && D > 0
                      && (B == 3 ? Instance == 0 : Instance is > 0 and <= long.MaxValue),
            40 or 41 => A <= 0x7fff && B > 0 && D > 0 && (C == 0xffff || C <= 0x7fff && C != A)
                        && (Instance >> 8) != 0 && (Action == 40 ? (Instance & 255) == 0 : (Instance & 255) is 1 or 10),
            42 or 43 => A < 4 && (B <= (A == 2 ? 48u : 64u) || Action == 42 && A != 2 && B == 255)
                        && C == 0 && D == 0 && Instance is > 0 and <= uint.MaxValue,
            44 or 48 => A == 0 && B == 0 && C == 0 && D == 0 && Instance == 0,
            45 => A <= 1 && B <= 9999 && D <= 128 && ValidRange,
            46 => A == 0 && B <= 9999 && D == 0 && ((C == 0 && Instance == 0) || ValidRange),
            47 => A == 0 && B == 0 && C == 0 && D is > 0 and <= MaxReasonBytes && Instance is > 0 and <= long.MaxValue,
            _ => false,
        };
    }

    internal async Task<byte[]> Run(Args args, Func<object, Task<JsonElement>> post, string query = "")
    {
        if (!args.Valid)
            throw new InvalidDataException("无效的收集箱或 BUFF 登记请求");
        if (args.Action is 40 or 41) return await OpenBox(args, post);
        if (args.Action is 42 or 43) return await Upgrade(args, post);
        if (args.Action is >= 44 and <= 48) return await Supervision(args, query, post);
        bool collection = args.Action < 35;
        string action = args.Action switch
        {
            32 => "collectbox-status", 33 => "collectbox-select", 34 => "collectbox-insert",
            35 => "buff-register-status", 36 => "buff-register-select", 37 => "buff-register-items",
            38 => "buff-register-insert", 39 => "buff-register-clear",
            _ => throw new InvalidDataException(),
        };
        string request_id = Guid.NewGuid().ToString("N");
        JsonElement state;
        if (args.Action is 32 or 35)
        {
            state = await post(new { action, request_id });
        }
        else
        {
            string session = (collection ? collectionSession : buffSession)
                ?? throw new InvalidOperationException("请重新打开当前角色的功能面板");
            string suffix = args.Action switch
            {
                33 => FormattableString.Invariant($"{args.A}"),
                34 => FormattableString.Invariant($"{args.A}/{args.B}/{args.C}"),
                38 => FormattableString.Invariant($"{args.A}/{args.B}/{args.C}/{args.D}/{args.Instance}"),
                _ => FormattableString.Invariant($"{args.A}/{args.B}"),
            };
            state = await post(new { action, request_id, target = $"{session}/{suffix}" });
        }
        string connection = state.GetProperty("target").GetString()
            ?? throw new InvalidDataException("游戏角色未就绪");
        byte[] payload = Encode(state, collection);
        if (collection) collectionSession = connection;
        else buffSession = connection;
        return payload;
    }

    private async Task<byte[]> Supervision(Args args, string query, Func<object, Task<JsonElement>> post)
    {
        string request_id = Guid.NewGuid().ToString("N");
        JsonElement result;
        if (args.Action == 44)
        {
            supervisionSession = null;
            result = await post(new { action = "supervision-status", request_id });
        }
        else
        {
            string bound = supervisionSession ?? throw new InvalidOperationException("请重新打开监督窗口");
            string action = args.Action switch
            {
                45 => "supervision-query",
                46 => "supervision-mine",
                47 => "supervision-submit",
                _ => "supervision-balance",
            };
            string encoded = Convert.ToBase64String(Encoding.UTF8.GetBytes(query))
                .TrimEnd('=').Replace('+', '-').Replace('/', '_');
            string parameters = args.Action switch
            {
                45 => FormattableString.Invariant($"{args.A}/{args.B}/{args.C}/{args.Instance}/{encoded}"),
                46 when args.C == 0 => args.B.ToString(CultureInfo.InvariantCulture),
                46 => FormattableString.Invariant($"{args.B}/{args.C}/{args.Instance}"),
                47 => FormattableString.Invariant($"{args.Instance}/{encoded}"),
                _ => "wallet",
            };
            result = await post(new { action, request_id, target = $"{bound}/{parameters}" });
        }
        supervisionSession = Field(result, "target").GetString() ??
            throw new InvalidDataException("当前角色未就绪");
        using var stream = new MemoryStream();
        using var output = new BinaryWriter(stream, Encoding.UTF8, leaveOpen: true);
        output.Write(0x31535055u); // UPS1
        output.Write(Number(result, "character_id"));
        output.Write(Field(result, "gold").GetUInt64());
        Text(output, Field(result, "character").GetString());
        if (args.Action == 47)
        {
            output.Write(Field(result, "report_id").GetUInt64());
            output.Write(Field(result, "already").GetBoolean());
        }
        else if (args.Action != 48)
        {
            output.Write(Number(result, "today"));
            output.Write(Number(result, "page"));
            output.Write(Number(result, "pages"));
            output.Write(Number(result, "total"));
            foreach (var row in Array(output, Field(result, "rows"), SupervisionPageSize))
            {
                output.Write(Field(row, "id").GetUInt64());
                output.Write(Number(row, "character_id"));
                Text(output, Field(row, "name").GetString());
                var power = Field(row, "power");
                Text(output, power.ValueKind == JsonValueKind.Number ? power.GetRawText() : "");
                Text(output, Field(row, "dungeon").GetString());
                Text(output, Field(row, "difficulty").GetString());
                var cleared = Field(row, "cleared").GetBoolean();
                var verified = Field(row, "exit_verified").GetBoolean();
                output.Write((byte)(cleared ? (verified ? 1 : 2) : 0));
                output.Write(Number(row, "rooms"));
                output.Write(Number(row, "duration_ms"));
                Text(output, Field(row, "run_time").GetString());
                Text(output, Field(row, "report_time").GetString());
                Text(output, Field(row, "status").GetString());
                output.Write(Field(row, "reward_gold").GetUInt64());
            }
        }
        output.Flush();
        if (stream.Length > MaxReplyBytes - 12)
            throw new InvalidDataException("监督记录超过单页传输上限");
        return stream.ToArray();
    }

    private async Task<byte[]> OpenBox(Args args, Func<object, Task<JsonElement>> post)
    {
        string request_id = Guid.NewGuid().ToString("N");
        if (args.Action == 40)
        {
            preparedBox = null;
            var target = FormattableString.Invariant($"{args.A}/{args.B}/{args.C}/{args.D}");
            var result = await post(new { action = "randombox-prepare", request_id, target });
            string bound = result.GetProperty("target").GetString()
                ?? throw new InvalidDataException("游戏角色未就绪");
            preparedBox = new(args, bound);
            return BitConverter.GetBytes(0u);
        }
        var prepared = preparedBox;
        preparedBox = null;
        if (prepared is null || prepared.Request != (args with { Action=40, Instance=args.Instance & ~255ul }))
            throw new InvalidOperationException("礼盒状态已变化，请重新选择");
        uint count = (uint)(args.Instance & 255);
        string destination = FormattableString.Invariant($"{prepared.Target}/{count}");
        var opened = await post(new { action = "randombox-open", request_id, target = destination });
        if (opened.GetProperty("opened").GetUInt32() != count)
            throw new InvalidDataException("服务器未确认礼盒开启");
        return BitConverter.GetBytes(count);
    }

    private async Task<byte[]> Upgrade(Args args, Func<object, Task<JsonElement>> post)
    {
        string request_id = Guid.NewGuid().ToString("N");
        using var stream = new MemoryStream();
        using var output = new BinaryWriter(stream, Encoding.UTF8, leaveOpen: true);
        if (args.Action == 42)
        {
            // Reading the inventory mask preserves the quote for a selected item.
            if (args.B != 255)
                preparedUpgrade = null;
            string target = FormattableString.Invariant($"{args.A}/{args.B}");
            var preview = await post(new { action = "upgrade-window-prepare", request_id, target });
            if (args.B == 255)
            {
                output.Write(Field(preview, "protection_held").GetUInt64());
                output.Write(Field(preview, "occupied_slots").GetUInt64());
                output.Write(Field(preview, "eligible_slots").GetUInt64());
            }
            else
                preparedUpgrade = new(args, WriteUpgradePreview(output, preview));
        }
        else
        {
            var prepared = preparedUpgrade;
            preparedUpgrade = null;
            if (prepared is null || prepared.Request != (args with { Action = 42 }))
                throw new InvalidOperationException("装备状态已变化，请重新选择");
            var result = await post(new { action = "upgrade-window-apply", request_id, target = prepared.Target });
            output.Write(Number(result, "before"));
            output.Write(Number(result, "after"));
            output.Write(Number(result, "outcome"));
            output.Write(Field(result, "retained").GetBoolean());
            bool hasNext = result.TryGetProperty("next", out var next);
            output.Write(hasNext);
            if (hasNext)
                preparedUpgrade = new(args with { Action = 42 }, WriteUpgradePreview(output, next));
            else
                Text(output, result.TryGetProperty("preview_error", out var error) ? error.GetString() : null);
        }
        output.Flush();
        return stream.ToArray();
    }

    private static string WriteUpgradePreview(BinaryWriter output, JsonElement preview)
    {
        string bound = Field(preview, "target").GetString()
            ?? throw new InvalidDataException("装备状态未确认");
        output.Write(Number(preview, "item"));
        output.Write(Number(preview, "level"));
        output.Write(Number(preview, "material"));
        output.Write(Number(preview, "cost"));
        output.Write(Number(preview, "gold"));
        output.Write(Field(preview, "available").GetBoolean() ? 1u : 0u);
        output.Write(Field(preview, "material_held").GetUInt64());
        output.Write(Field(preview, "protection_held").GetUInt64());
        foreach (string property in new[] { "equipment_type", "equipment_grade", "equipment_rarity", "weapon_job", "weapon_subtype" })
            output.Write(preview.TryGetProperty(property, out var integer) ? integer.GetUInt32() : 0u);
        Text(output, Field(preview, "name").GetString());
        Text(output, Field(preview, "material_name").GetString());
        foreach (var stat in Array(output, Field(preview, "stats"), 5))
        {
            Text(output, Field(stat, "label").GetString());
            output.Write(Field(stat, "before").GetInt32());
            output.Write(Field(stat, "after").GetInt32());
            output.Write(stat.TryGetProperty("percent_digits", out var digits) ? digits.GetByte() : (byte)0);
        }
        return bound;
    }

    private static JsonElement Field(JsonElement e, string name) => e.GetProperty(name);
    private static uint Number(JsonElement e, string name) => Field(e, name).GetUInt32();

    private static void Text(BinaryWriter writer, string? value)
    {
        byte[] data = Encoding.UTF8.GetBytes(value ?? "");
        if (data.Length > 512) throw new InvalidDataException("面板文字过长");
        writer.Write((ushort)data.Length);
        writer.Write(data);
    }

    private static JsonElement.ArrayEnumerator Array(BinaryWriter writer, JsonElement e, int limit)
    {
        int count = e.GetArrayLength();
        if (count > limit) throw new InvalidDataException("面板条目过多");
        writer.Write((ushort)count);
        return e.EnumerateArray();
    }

    internal static byte[] Encode(JsonElement state, bool collection)
    {
        using var bytes = new MemoryStream();
        using var w = new BinaryWriter(bytes);
        w.Write(0x31465055u); // UPF1
        w.Write(collection ? 1u : 2u);
        if (collection)
        {
            w.Write(Number(state, "selected"));
            foreach (var box in Array(w, Field(state, "boxes"), 64))
            {
                w.Write(Number(box, "id"));
                w.Write(Field(box, "expires").GetUInt64());
                w.Write(Number(box, "registered"));
                w.Write(Number(box, "total"));
                Text(w, Field(box, "title").GetString());
            }
            foreach (var item in Array(w, Field(state, "items"), 256))
            {
                w.Write(Number(item, "item_id"));
                w.Write(Number(item, "row"));
                w.Write(Number(item, "column"));
                w.Write(Field(item, "registered").GetBoolean() ? 1u : 0u);
                w.Write(Field(item, "inventory_slot").ValueKind == JsonValueKind.Null
                    ? uint.MaxValue : Number(item, "inventory_slot"));
                Text(w, Field(item, "name").GetString());
            }
            var bonus = Field(state, "bonuses");
            foreach (string key in new[] { "physical attack", "magical attack", "physical defense",
                "magical defense", "equipment physical attack", "equipment magical attack", "separate attack" })
                w.Write(bonus.TryGetProperty(key, out var value) ? value.GetInt32() : 0);
        }
        else
        {
            foreach (var skill in Array(w, Field(state, "skills"), 256))
            {
                w.Write(Number(skill, "id"));
                Text(w, Field(skill, "name").GetString());
            }
            foreach (var page in Array(w, Field(state, "pages"), 2))
            {
                w.Write(Number(page, "page"));
                w.Write(Field(page, "skill").ValueKind == JsonValueKind.Null ? 0u : Number(page, "skill"));
                foreach (var item in Array(w, Field(page, "items"), 27))
                {
                    w.Write(Number(item, "target_slot"));
                    w.Write(Number(item, "item_id"));
                    Text(w, Field(item, "name").GetString());
                }
            }
            if (state.TryGetProperty("choices", out var choices))
            {
                w.Write(Number(choices, "page"));
                w.Write(Number(choices, "slot"));
                foreach (var item in Array(w, Field(choices, "items"), 4096))
                {
                    w.Write(Number(item, "list_type"));
                    w.Write(Number(item, "source_slot"));
                    w.Write(Number(item, "item_id"));
                    w.Write(Field(item, "source_uid").GetUInt64());
                    Text(w, Field(item, "name").GetString());
                }
            }
            else
            {
                w.Write(0u); w.Write(0u); w.Write((ushort)0);
            }
            if (state.TryGetProperty("job", out var job) && state.TryGetProperty("grow", out var grow))
            {
                w.Write(job.GetUInt32());
                w.Write(grow.GetUInt32());
                foreach (var skill in Field(state, "skills").EnumerateArray())
                    w.Write(Number(skill, "level"));
                if (state.TryGetProperty("role_level", out var roleLevel))
                {
                    w.Write(roleLevel.GetUInt32());
                    foreach (var skill in Field(state, "skills").EnumerateArray())
                        w.Write(Field(skill, "level_delta").GetInt32());
                    foreach (var skill in Field(state, "skills").EnumerateArray())
                        w.Write(skill.TryGetProperty("level_bonus", out var bonus) ? bonus.GetInt32() : int.MinValue);
                }
            }
        }
        if (bytes.Length > MaxReplyBytes - 12)
            throw new InvalidDataException("面板内容过多");
        return bytes.ToArray();
    }
}
