#pragma once

// Native XUI controls for the player-facing dungeon supervision window.
namespace NativeSupervision {
constexpr unsigned Kind = 4, RunRows = 9, HistoryRows = 10, PageSize = 100;
constexpr unsigned StatusAction = 44, QueryAction = 45, MineAction = 46;
constexpr unsigned SubmitAction = 47, BalanceAction = 48;
constexpr unsigned ReasonLength = 60, MaxReasonBytes = 4 * ReasonLength;
constexpr uint64_t ReportFee = 1000000;
constexpr UINT ReplyMessage = WM_APP + 0x680;
constexpr uint32_t ReplyMagic = 0x31535055;

struct Row {
    uint64_t id = 0, reward = 0;
    uint32_t character = 0, rooms = 0, milliseconds = 0;
    BYTE clearState = 0;
    std::wstring name, power, dungeon, difficulty, when, reportedAt, status;
};
struct Result {
    uint32_t character = 0, page = 0, pages = 1, total = 0, today = 0;
    uint64_t gold = 0, report = 0;
    bool duplicate = false;
    std::wstring name, error;
    std::vector<Row> rows;
};

static FeatureRequest pending;
static std::string pendingText;
static Result delivered;
static Result model;
static void* currentRoot;
static unsigned epoch, deliveredEpoch, deliveredAction, queryKind;
static bool busy, mine, refreshAfterReport, walletReady, checkingWallet, paying;
static std::wstring message, reportMessage, reportTarget, confirmMessage;
static std::string previousReason;
static std::string query;
static uint64_t confirmId;
static unsigned pressed, firstVisible;
static int wheelRemainder;
static unsigned queryDays, queryEndDay;
static int serverDayOffset;
constexpr unsigned DefaultQueryDays = 7;
constexpr uint64_t FileTimeEpoch = 116444736000000000ULL, TicksPerDay = 864000000000ULL;
struct DayPreset {
    unsigned days;
    const wchar_t* normal;
    const wchar_t* selected;
};
constexpr DayPreset DayPresets[] = {
    {1, L"days_1", L"days_1_selected"},
    {3, L"days_3", L"days_3_selected"},
    {7, L"days_7", L"days_7_selected"},
};
constexpr unsigned FirstReportHit = 10, FirstDayHit = 20;
static_assert(FirstReportHit + HistoryRows <= FirstDayHit);

static bool Enabled() {
    return NativeFeatureWindows::Enabled();
}

static void Label(const wchar_t* label, const std::wstring& value) {
    NativeFeatureWindows::SetCatalogText(currentRoot, label, value.c_str());
}

static void Visible(const wchar_t* label, bool visible) {
    AdventureUI::Visible(AdventureUI::Child(currentRoot, label), visible);
}

static std::wstring Number(uint64_t number) {
    auto digits = std::to_wstring(number);
    for (size_t left = digits.size(); left > 3;) {
        left -= 3;
        digits.insert(left, 1, L',');
    }
    return digits;
}

static unsigned ChinaToday() {
    FILETIME utc{};
    GetSystemTimeAsFileTime(&utc);
    const uint64_t ticks = (static_cast<uint64_t>(utc.dwHighDateTime) << 32) | utc.dwLowDateTime;
    return static_cast<unsigned>((ticks - FileTimeEpoch + TicksPerDay / 3) / TicksPerDay);
}

static std::wstring DurationText(uint32_t milliseconds) {
    if (!milliseconds) return L"—";
    const unsigned seconds = milliseconds / 1000;
    wchar_t text[24]{};
    if (seconds >= 3600)
        swprintf_s(text, L"%u:%02u:%02u.%02u", seconds / 3600, seconds / 60 % 60,
                   seconds % 60, milliseconds / 10 % 100);
    else
        swprintf_s(text, L"%02u:%02u.%02u", seconds / 60, seconds % 60, milliseconds / 10 % 100);
    return text;
}

static std::wstring StatusText(const Row& row) {
    if (row.status == L"pending") return L"待复核";
    if (row.status == L"rejected") return L"未核实";
    if (row.status == L"rewarded") return L"已发奖";
    if (row.status == L"self") return L"本账号";
    if (row.status == L"duplicate") return L"已举报";
    return L"";
}

static unsigned VisibleRowCount() {
    return mine ? HistoryRows : RunRows;
}

static unsigned LastOffset() {
    const auto rows = static_cast<unsigned>(model.rows.size());
    const auto visible = VisibleRowCount();
    return rows > visible ? rows - visible : 0;
}

static const Row* VisibleRow(unsigned slot) {
    const unsigned top = HistoryRows - VisibleRowCount();
    if (slot < top || slot >= HistoryRows) return nullptr;
    const unsigned index = firstVisible + slot - top;
    return index < model.rows.size() ? &model.rows[index] : nullptr;
}

static void Paint() {
    if (!currentRoot) return;
    Label(L"who", model.character ? L"当前角色：" + model.name +
          L"（ID：" + std::to_wstring(model.character) + L"）" : L"正在获取当前角色…");
    Label(L"gold", model.character ? L"当前金币：" + Number(model.gold) : L"");
    Label(L"rules", L"举报介绍：确认举报需消耗 100 万金币；如核实作弊，将发放奖励");
    Label(L"active_tab", mine ? L"当前页：我的举报记录" : L"当前页：通关记录查询");
    for (const auto* field : {L"query_board", L"term", L"by_dungeon", L"by_character"})
        Visible(field, !mine);
    for (const auto& preset : DayPresets) {
        Visible(preset.normal, !mine && preset.days != queryDays);
        Visible(preset.selected, !mine && preset.days == queryDays);
    }

    const wchar_t* headers[] = {
        L"角色名 / ID", L"战力", L"副本名称 / 难度", L"是否通关", L"通关房间", L"通关时间", mine ? L"举报状态" : L"操作",
    };
    Visible(L"header_board", !mine);
    Visible(L"list_board", !mine);
    Visible(L"history_header_board", mine);
    Visible(L"history_list_board", mine);
    wchar_t key[32]{}, historyKey[32]{};
    for (unsigned i = 0; i < _countof(headers); ++i) {
        swprintf_s(key, L"header_%u", i);
        swprintf_s(historyKey, L"history_header_%u", i);
        Visible(key, !mine);
        Visible(historyKey, mine);
        Label(mine ? historyKey : key, headers[i]);
    }
    for (unsigned i = 0; i < HistoryRows; ++i) {
        const Row* row = confirmId ? nullptr : VisibleRow(i);
        std::array<std::wstring, 6> fields{};
        if (row) {
            fields[0] = row->name + L" / " + std::to_wstring(row->character);
            fields[1] = row->power.empty() ? L"—" : row->power;
            fields[2] = row->dungeon + L" / " + row->difficulty;
            fields[3] = row->clearState == 1 ? L"已通关" : row->clearState == 2 ? L"未核验" : L"未通关";
            fields[4] = std::to_wstring(row->rooms) + L" 间";
            fields[5] = DurationText(row->milliseconds);
        }
        for (unsigned column = 0; column < fields.size(); ++column) {
            swprintf_s(key, L"cell_%u_%u", i, column);
            Label(key, fields[column]);
        }
        if (i) {
            swprintf_s(key, L"report_%u", i);
            Visible(key, row && !mine && row->status.empty());
        }
        swprintf_s(key, L"outcome_%u", i);
        Label(key, row ? StatusText(*row) : L"");
    }
    std::wstring status = message;
    if (status.empty() && model.rows.empty()) {
        status = mine ? L"暂无举报记录" : L"暂无符合条件的逐局记录";
    } else if (status.empty()) {
        status = L"共 " + std::to_wstring(model.total) + L" 条";
    }
    Label(L"status", status);
    Label(L"page", std::to_wstring(model.page + 1) + L" / " + std::to_wstring(model.pages));
    Visible(L"previous", model.page > 0);
    Visible(L"next", model.page + 1 < model.pages);
    const bool prompt = confirmId != 0;
    for (const auto* control : {L"confirm_board", L"confirm_title", L"confirm_fee",
                                L"confirm_balance", L"reason_label", L"confirm_state"})
        Visible(control, prompt);
    Visible(L"reason", prompt && !paying);
    Visible(L"confirm", prompt && !busy && walletReady && model.gold >= ReportFee);
    Visible(L"cancel", prompt && !paying);
    if (prompt) {
        Label(L"confirm_title", L"确认举报  " + reportTarget);
        Label(L"confirm_fee", L"需支付 100 万金币（1,000,000 金币）");
        Label(L"confirm_balance", walletReady ? L"当前金币：" + Number(model.gold) : L"正在核对当前金币…");
        Label(L"reason_label", L"举报原因");
        Label(L"confirm_state", paying ? L"正在扣款并提交举报…" :
            checkingWallet ? L"" : !walletReady ? L"余额读取失败，请取消后重试" :
            model.gold < ReportFee ? L"当前金币不足，无法提交举报" : confirmMessage);
        if (!walletReady && !checkingWallet) Label(L"confirm_balance", L"");
    }
}

static bool Queue(unsigned action, unsigned a = 0, unsigned b = 0, uint64_t id = 0,
                  const std::string& term = {}) {
    const size_t textLimit = action == SubmitAction ? MaxReasonBytes : 128;
    if (busy || !FeatureTown() || term.size() > textLimit) return false;
    const bool dated = action == QueryAction;
    {
        Lock lock;
        pending = {action, a, b, dated ? queryEndDay - (queryDays - 1) : 0,
                   static_cast<uint32_t>(term.size()), dated ? uint64_t(queryEndDay) : id, epoch};
        pendingText = term;
    }
    busy = true;
    checkingWallet = action == BalanceAction;
    paying = action == SubmitAction;
    if (paying)
        message = L"正在提交举报…";
    else if (action != BalanceAction)
        message = refreshAfterReport ? reportMessage : L"正在读取记录…";
    SetEvent(wake);
    Paint();
    return true;
}

static void QueryRuns() {
    queryEndDay = static_cast<unsigned>(static_cast<int>(ChinaToday()) + serverDayOffset);
    Queue(QueryAction, queryKind, 0, 0, query);
}

static bool Take(FeatureRequest& request, std::string& text) {
    if (!pending.action) return false;
    request = std::exchange(pending, {});
    text = std::exchange(pendingText, {});
    return true;
}

static bool Decode(const BYTE* bytes, size_t length, unsigned action, Result& output) {
    FeatureReader reader(bytes, length);
    if (reader.number<uint32_t>() != ReplyMagic) return false;
    output.character = reader.number<uint32_t>();
    output.gold = reader.number<uint64_t>();
    output.name = reader.text();
    if (action == SubmitAction) {
        output.report = reader.number<uint64_t>();
        output.duplicate = reader.number<BYTE>() != 0;
        if (!output.report) return false;
    } else if (action != BalanceAction) {
        output.today = reader.number<uint32_t>();
        output.page = reader.number<uint32_t>();
        output.pages = reader.number<uint32_t>();
        output.total = reader.number<uint32_t>();
        const unsigned count = reader.count(PageSize);
        for (unsigned i = 0; i < count; ++i) {
            Row row{};
            row.id = reader.number<uint64_t>();
            row.character = reader.number<uint32_t>();
            row.name = reader.text();
            row.power = reader.text();
            row.dungeon = reader.text();
            row.difficulty = reader.text();
            row.clearState = reader.number<BYTE>();
            row.rooms = reader.number<uint32_t>();
            row.milliseconds = reader.number<uint32_t>();
            row.when = reader.text();
            row.reportedAt = reader.text();
            row.status = reader.text();
            row.reward = reader.number<uint64_t>();
            if (!row.id || !row.character || row.clearState > 2) return false;
            output.rows.push_back(std::move(row));
        }
        if (output.today < DefaultQueryDays || !output.pages || output.page >= output.pages ||
            output.total < output.rows.size()) return false;
    }
    return output.character && reader.done();
}

static void Reply(const FeatureRequest& request, BOOL completed, const BYTE* wire, DWORD bytes) {
    Result out;
    uint32_t header[3]{};
    if (completed && bytes >= sizeof(header))
        memcpy(header, wire, sizeof(header));
    if (header[0] != Magic || header[2] != bytes - sizeof(header)) {
        out.error = L"连接未完成，请重新打开窗口";
    } else if (header[1] == 0) {
        if (!Decode(wire + sizeof(header), header[2], request.action, out))
            out.error = L"服务器记录读取失败";
    } else if (header[2] && header[2] <= 512) {
        const auto* text = reinterpret_cast<const char*>(wire + sizeof(header));
        const int n = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, text, header[2], nullptr, 0);
        if (n > 0) {
            out.error.resize(n);
            MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, text, header[2], out.error.data(), n);
        }
    }
    if (header[1] != 0 && out.error.empty()) out.error = L"操作未完成";
    {
        Lock lock;
        delivered = std::move(out);
        deliveredEpoch = request.epoch;
        deliveredAction = request.action;
    }
    PostMessageW(window, ReplyMessage, 0, 0);
}

static void OnReply() {
    Result response;
    unsigned action = 0;
    {
        Lock lock;
        if (deliveredEpoch != epoch || !currentRoot) return;
        action = std::exchange(deliveredAction, 0);
        response = std::move(delivered);
    }
    if (!action) return;
    busy = checkingWallet = paying = false;
    if (action == BalanceAction) {
        walletReady = response.error.empty() && response.character == model.character;
        if (walletReady) {
            model.gold = response.gold;
            Log("NATIVE_SUPERVISION current wallet ready");
        }
        Paint();
        return;
    }
    message = std::move(response.error);
    if (message.empty()) {
        Log(action == SubmitAction ? "NATIVE_SUPERVISION report acknowledged" : "NATIVE_SUPERVISION snapshot ready");
        if (action == SubmitAction) {
            model.gold = response.gold;
            for (auto& row : model.rows)
                if (row.id == confirmId) row.status = response.duplicate ? L"duplicate" : L"pending";
            reportMessage = response.duplicate ? L"已举报过该角色" : L"已支付 100 万金币，举报成功，等待复核";
            refreshAfterReport = true;
            confirmId = 0;
            if (Queue(QueryAction, queryKind, model.page, 0, query)) return;
            message = std::exchange(reportMessage, {});
            refreshAfterReport = false;
        } else {
            model = std::move(response);
            serverDayOffset = static_cast<int>(model.today) - static_cast<int>(ChinaToday());
            if (action == StatusAction) queryEndDay = model.today;
            firstVisible = refreshAfterReport ? std::min(firstVisible, LastOffset()) : 0;
            wheelRemainder = 0;
            if (refreshAfterReport) {
                message = std::exchange(reportMessage, {});
                refreshAfterReport = false;
            }
        }
    } else if (action == SubmitAction) {
        confirmMessage = message;
        if (Queue(BalanceAction)) return;
    } else if (refreshAfterReport) {
        message = std::exchange(reportMessage, {}) + L"。列表刷新失败";
        refreshAfterReport = false;
    }
    Paint();
}

static bool Open() {
    if (!Enabled() || !FeatureTown()) return false;
    if (NativeFeatureWindows::Root(Kind)) {
        NativeFeatureWindows::Close(Kind);
        currentRoot = nullptr;
        ++epoch;
        return true;
    }
    if (!NativeFeatureWindows::Open(Kind)) return false;
    currentRoot = NativeFeatureWindows::Root(Kind);
    if (!currentRoot) return false;
    ++epoch;
    model = {};
    queryEndDay = ChinaToday();
    queryDays = DefaultQueryDays;
    serverDayOffset = 0;
    query.clear();
    message.clear();
    reportMessage.clear();
    busy = mine = refreshAfterReport = walletReady = checkingWallet = paying = false;
    pressed = queryKind = firstVisible = 0;
    wheelRemainder = 0;
    confirmId = 0;
    RECT bounds{};
    if (NativeFeatureWindows::Bounds(currentRoot, bounds, Kind)) {
        AdventureUI::Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0)(
            currentRoot, (static_cast<int>(screenW) - (bounds.right - bounds.left)) / 2,
            (static_cast<int>(screenH) - (bounds.bottom - bounds.top)) / 2 - 7);
    }
    Paint();
    Queue(StatusAction);
    return true;
}

static bool EditMethod(uintptr_t table, unsigned slot, uintptr_t& method) {
    const auto base = NativeFeatureWindows::Base();
    return Read(table + slot, method) && method >= base + 0x00400000 &&
           method < base + 0x03600000;
}

struct EditBuffer {
    void* control = nullptr;
    uintptr_t table = 0;
    unsigned length = 0;
    wchar_t value[ReasonLength + 1]{};
};

static bool ReadEdit(const wchar_t* id, unsigned limit, EditBuffer& input) {
    input.control = AdventureUI::Child(currentRoot, id);
    const auto addr = reinterpret_cast<uintptr_t>(input.control);
    uintptr_t getter{};
    uint32_t maxLength{};
    if (!addr || !Read(addr, input.table) || !Read(addr + 0x3a4, maxLength) ||
        maxLength != limit || !EditMethod(input.table, 0xe0, getter)) return false;
    const auto* value = reinterpret_cast<const wchar_t*(__thiscall*)(void*)>(getter)(input.control);
    if (!value) return false;
    for (; input.length <= limit; ++input.length) {
        auto& unit = input.value[input.length];
        if (!Read(reinterpret_cast<uintptr_t>(value + input.length), unit)) return false;
        if (!unit) return true;
    }
    return false;
}

static void ClearReason() {
    EditBuffer reason;
    if (!ReadEdit(L"reason", ReasonLength, reason) || !reason.length) return;
    uintptr_t searchType{}, erase{};
    const auto search = reinterpret_cast<uintptr_t>(AdventureUI::Child(currentRoot, L"term"));
    if (!search || !Read(search, searchType) || reason.table != searchType ||
        !EditMethod(reason.table, 0xf8, erase)) return;

    // CNEdit uses this virtual to erase a UTF-16 range on native Delete.
    using Erase = void(__thiscall*)(void*, unsigned, unsigned);
    reinterpret_cast<Erase>(erase)(reason.control, 0, reason.length);
    auto* control = static_cast<BYTE*>(reason.control);
    *reinterpret_cast<unsigned*>(control + 0x390) = 0;
    *reinterpret_cast<unsigned*>(control + 0x3b0) = 0;
    *reinterpret_cast<unsigned*>(control + 0x3b4) = 0;
    *(control + 0x389) = 0;
    AdventureUI::Function<void(__thiscall*)(void*, int)>(0x02cb8060)(reason.control, 0);
}

static std::string EditText(const wchar_t* id, unsigned limit) {
    EditBuffer input;
    if (!ReadEdit(id, limit, input)) return {};
    const auto& text = input.value;
    unsigned end = input.length;
    unsigned start = 0;
    while (start < end && std::iswspace(text[start])) ++start;
    while (end > start && std::iswspace(text[end - 1])) --end;
    if (start == end) return {};
    const int length = static_cast<int>(end - start);
    const int bytes = WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, text + start, length, nullptr, 0, nullptr, nullptr);
    if (bytes <= 0 || bytes > static_cast<int>(4 * limit)) return {};
    std::string out(bytes, '\0');
    WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, text + start, length, out.data(), bytes, nullptr, nullptr);
    return out;
}

static bool In(const wchar_t* label, POINT point, LONG maxWidth = 400) {
    RECT bounds{};
    return NativeFeatureWindows::ControlBounds(AdventureUI::Child(currentRoot, label), bounds, maxWidth) &&
           Inside(bounds, point.x, point.y);
}

static unsigned Hit(POINT point) {
    if (confirmId) {
        if (!busy && walletReady && model.gold >= ReportFee && In(L"confirm", point)) return 7;
        if (!paying && In(L"cancel", point)) return 8;
        return 0;
    }
    if (In(L"runs", point)) return 1;
    if (In(L"mine", point)) return 2;
    if (!mine) {
        if (In(L"by_dungeon", point)) return 3;
        if (In(L"by_character", point)) return 4;
        for (unsigned i = 0; i < _countof(DayPresets); ++i) {
            const auto& preset = DayPresets[i];
            if (In(preset.days == queryDays ? preset.selected : preset.normal, point))
                return FirstDayHit + i;
        }
    }
    if (model.page && In(L"previous", point)) return 5;
    if (model.page + 1 < model.pages && In(L"next", point)) return 6;
    if (!mine) {
        for (unsigned i = HistoryRows - RunRows; i < HistoryRows; ++i) {
            const Row* row = VisibleRow(i);
            if (!row || !row->status.empty()) continue;
            wchar_t key[32]{};
            swprintf_s(key, L"report_%u", i);
            if (In(key, point)) return FirstReportHit + i;
        }
    }
    return 0;
}

static void ResetRows() {
    model.rows.clear();
    firstVisible = 0;
    wheelRemainder = 0;
    model.page = model.total = 0;
    model.pages = 1;
}

static void Action(unsigned hit) {
    if (hit == 8 && confirmId && !paying) {
        confirmId = 0;
        Paint();
        return;
    }
    if (busy) return;
    if (hit == 1 || hit == 2) {
        mine = hit == 2;
        ResetRows();
        if (!model.character) {
            mine = false;
            Queue(StatusAction);
        } else if (mine) {
            Queue(MineAction);
        } else {
            QueryRuns();
        }
    } else if (hit >= FirstDayHit && hit < FirstDayHit + _countof(DayPresets)) {
        const unsigned days = DayPresets[hit - FirstDayHit].days;
        if (days == queryDays) return;
        queryDays = days;
        ResetRows();
        message = L"已选近 " + std::to_wstring(days) + L" 天，请点击查询";
        Paint();
    } else if (hit == 3 || hit == 4) {
        queryKind = hit == 4;
        query = EditText(L"term", 32);
        QueryRuns();
    } else if (hit == 5 || hit == 6) {
        const unsigned page = hit == 5 ? model.page - 1 : model.page + 1;
        Queue(mine ? MineAction : QueryAction, mine ? 0 : queryKind, page, 0, mine ? "" : query);
    } else if (hit == 7 && confirmId && walletReady && model.gold >= ReportFee) {
        const auto reason = EditText(L"reason", ReasonLength);
        if (reason.empty() || reason == previousReason) {
            confirmMessage = L"请填写本次举报的原因";
            Paint();
        } else if (!Queue(SubmitAction, 0, 0, confirmId, reason)) {
            confirmMessage = L"请在当前角色的城镇中使用";
            Paint();
        }
    } else if (hit >= FirstReportHit) {
        const Row* row = VisibleRow(hit - FirstReportHit);
        if (!row || !row->status.empty()) return;
        ClearReason();
        previousReason = EditText(L"reason", ReasonLength);
        confirmMessage.clear();
        confirmId = row->id;
        reportTarget = row->name + L"（ID：" + std::to_wstring(row->character) + L"）";
        walletReady = false;
        if (!Queue(BalanceAction)) Paint();
    }
}

static bool Scroll(HWND hwnd, WPARAM wp, LPARAM lp) {
    POINT point{short(LOWORD(lp)), short(HIWORD(lp))};
    if (!ScreenToClient(hwnd, &point) || !ClientToCanvas(hwnd, point) ||
        !In(mine ? L"history_list_board" : L"list_board", point, 750)) return false;
    pressed = 0;
    if (busy || confirmId) return true;
    wheelRemainder += GET_WHEEL_DELTA_WPARAM(wp);
    const int steps = wheelRemainder / WHEEL_DELTA;
    wheelRemainder %= WHEEL_DELTA;
    const auto offset = static_cast<unsigned>(std::clamp(
        static_cast<int>(firstVisible) - steps * 3, 0, static_cast<int>(LastOffset())));
    if (offset != firstVisible) {
        firstVisible = offset;
        message.clear();
        Paint();
    }
    return true;
}

static bool Input(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
    if (msg == WM_KEYDOWN && wp == VK_F8 && (GetKeyState(VK_CONTROL) & 0x8000)) {
        return (lp & (1L << 30)) ? currentRoot != nullptr : Open();
    }
    if (!currentRoot || NativeFeatureWindows::Root(Kind) != currentRoot) return false;
    if (confirmId && msg == WM_KEYDOWN && wp == VK_ESCAPE) {
        Action(8);
        return true;
    }
    if (msg == WM_MOUSEWHEEL) return Scroll(hwnd, wp, lp);
    if (msg == WM_CANCELMODE || msg == WM_KILLFOCUS) {
        pressed = 0;
        wheelRemainder = 0;
    }
    if (msg != WM_LBUTTONDOWN && msg != WM_LBUTTONUP) return false;
    POINT point{short(LOWORD(lp)), short(HIWORD(lp))};
    if (!ClientToCanvas(hwnd, point)) return false;
    const unsigned hit = Hit(point);
    if (msg == WM_LBUTTONDOWN) pressed = hit;
    else if (hit && std::exchange(pressed, 0) == hit) Action(hit);
    else pressed = 0;
    return false;
}

static void Tick() {
    if (!currentRoot) return;
    if (NativeFeatureWindows::Root(Kind) != currentRoot || !FeatureTown()) {
        if (NativeFeatureWindows::Root(Kind) == currentRoot)
            NativeFeatureWindows::Close(Kind);
        currentRoot = nullptr;
        confirmId = 0;
        busy = false;
        ++epoch;
    }
}
}
