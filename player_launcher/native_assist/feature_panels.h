// Included inside namespace Assist after the shared GDI helpers.
#include "cn_style_layout.h"
constexpr int FeatureWidth = 438, FeatureHeight = 382;
constexpr unsigned FeatureReplyCapacity = 65536;
constexpr uint32_t FeatureSnapshotMagic = 0x31465055;
constexpr uint32_t NoInventorySlot = 0xffffffffu;

struct FeatureRequest {
    uint32_t action = 0, a = 0, b = 0, c = 0, d = 0;
    uint64_t instance = 0;
    unsigned epoch = 0, equipmentRevision = 0;
    bool nativeBuff = false;
};

struct FeatureBox {
    uint32_t id, registered, total;
    uint64_t expires;
    std::wstring name;
};
struct FeatureBead {
    uint32_t id, row, column, registered, source;
    std::wstring name;
};
struct FeatureSkill {
    uint32_t id;
    std::wstring name;
    uint32_t level = 0;
    int32_t levelDelta = 0;
    int32_t levelBonus = INT32_MIN;
};
struct FeatureEquip { uint32_t slot, item; std::wstring name; };
struct FeaturePage { uint32_t page, skill; std::vector<FeatureEquip> registered; };
struct FeatureChoice { uint32_t list, source, item; uint64_t instance; std::wstring name; };
struct FeatureSnapshot {
    uint32_t kind = 0, box = 0, job = 0, grow = 0, roleLevel = 0;
    std::vector<FeatureBox> boxes;
    std::vector<FeatureBead> beads;
    std::array<int32_t, 7> collectionBonus{};
    std::vector<FeatureSkill> skills;
    std::array<FeaturePage, 2> pages{};
    uint32_t choicePage = 0, choiceSlot = 0;
    std::vector<FeatureChoice> choices;
};

class FeatureReader {
public:
    FeatureReader(const BYTE* data, size_t size) : next(data), size(size) {}

    template<class T> T number() {
        if (size < sizeof(T)) { valid = false; return T{}; }
        T out{};
        memcpy(&out, next, sizeof(T));
        next += sizeof(T);
        size -= sizeof(T);
        return out;
    }

    unsigned count(unsigned limit) {
        unsigned n = number<uint16_t>();
        if (n > limit) { valid = false; return 0; }
        return n;
    }

    std::wstring text() {
        unsigned n = count(512);
        if (n > size) { valid = false; return {}; }
        const char* bytes = reinterpret_cast<const char*>(next);
        next += n; size -= n;
        if (!n) return {};
        int chars = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, bytes, n, nullptr, 0);
        if (!chars) { valid = false; return {}; }
        std::wstring result(chars, L'\0');
        if (!MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, bytes, n, result.data(), chars)) valid = false;
        return result;
    }

    bool done() const { return valid && size == 0; }
private:
    const BYTE* next;
    size_t size;
    bool valid = true;
};

static bool DecodeFeature(const BYTE* data, size_t size, FeatureSnapshot& out) {
    FeatureReader read(data, size);
    if (read.number<uint32_t>() != FeatureSnapshotMagic) return false;
    out.kind = read.number<uint32_t>();
    if (out.kind == 1) {
        out.box = read.number<uint32_t>();
        unsigned boxes = read.count(64);
        for (unsigned i = 0; i < boxes; ++i) {
            FeatureBox box{};
            box.id = read.number<uint32_t>(); box.expires = read.number<uint64_t>();
            box.registered = read.number<uint32_t>(); box.total = read.number<uint32_t>();
            box.name = read.text();
            out.boxes.push_back(std::move(box));
        }
        unsigned beads = read.count(256);
        for (unsigned i = 0; i < beads; ++i) {
            FeatureBead bead{read.number<uint32_t>(), read.number<uint32_t>(), read.number<uint32_t>(),
                             read.number<uint32_t>(), read.number<uint32_t>(), read.text()};
            if (!bead.row || !bead.column || bead.row > 128 || bead.column > 20) return false;
            out.beads.push_back(std::move(bead));
        }
        if (!read.done()) {
            for (int32_t& bonus : out.collectionBonus) bonus = read.number<int32_t>();
        }
        return out.box >= 1 && out.box <= std::size(cnCollectGrids) && read.done();
    }
    if (out.kind != 2) return false;
    unsigned skills = read.count(256);
    for (unsigned i = 0; i < skills; ++i)
        out.skills.push_back({read.number<uint32_t>(), read.text()});
    if (read.count(2) != 2) return false;
    for (unsigned p = 0; p < 2; ++p) {
        auto& page = out.pages[p];
        page.page = read.number<uint32_t>(); page.skill = read.number<uint32_t>();
        if (page.page != p + 1) return false;
        unsigned supplies = read.count(27);
        for (unsigned i = 0; i < supplies; ++i)
            page.registered.push_back({read.number<uint32_t>(), read.number<uint32_t>(), read.text()});
    }
    out.choicePage = read.number<uint32_t>(); out.choiceSlot = read.number<uint32_t>();
    unsigned choices = read.count(4096);
    for (unsigned i = 0; i < choices; ++i) {
        FeatureChoice choice{read.number<uint32_t>(), read.number<uint32_t>(), read.number<uint32_t>(),
                             read.number<uint64_t>(), read.text()};
        out.choices.push_back(std::move(choice));
    }
    if (!read.done()) {
        out.job = read.number<uint32_t>();
        out.grow = read.number<uint32_t>();
        for (auto& skill : out.skills) skill.level = read.number<uint32_t>();
    }
    if (!read.done()) {
        out.roleLevel = read.number<uint32_t>();
        for (auto& skill : out.skills) skill.levelDelta = read.number<int32_t>();
        if (!read.done()) {
            for (auto& skill : out.skills) skill.levelBonus = read.number<int32_t>();
        }
    }
    return read.done();
}

struct FeatureControl {
    RECT bounds;
    std::wstring title, detail;
    FeatureRequest command;
    int local = 0;
    bool highlighted = false;
};
struct FeatureView {
    unsigned kind = 0, page = 1, epoch = 0, offset = 0;
    unsigned equipmentRevision = 0, snapshotEquipmentRevision = 0;
    bool chooseSkill = false, busy = false, dirty = false, captured = false;
    bool scrollDragging = false;
    int scrollGrabY = 0;
    std::wstring status;
    FeatureSnapshot snapshot;
    FeatureRequest pending;
    RECT bounds{};
    IDirect3DTexture9* texture = nullptr;
};
static FeatureView feature, buffFeature;

static void QueueFeature(FeatureRequest command, FeatureView& view=feature) {
    if (view.busy || !command.action) return;
    command.epoch = view.epoch;
    command.equipmentRevision = view.equipmentRevision;
    command.nativeBuff = &view==&buffFeature;
    view.pending = command;
    view.busy = view.dirty = true;
    view.status = L"正在读取…";
    SetEvent(wake);
}

static void CloseFeature(FeatureView& view=feature) {
    ++view.epoch;
    view.kind = 0;
    view.busy = false;
    view.scrollDragging = false;
    view.pending = {};
    view.dirty = true;
}

static void OpenFeature(unsigned kind) {
    if (feature.kind == kind) { CloseFeature(); return; }
    CloseFeature();
    feature.kind = kind;
    feature.page = 1;
    feature.offset = 0;
    feature.chooseSkill = false;
    feature.snapshot = {};
    if (kind == 1) QueueFeature({32});
}

static RECT FeatureBounds(unsigned width, unsigned height) {
    if (feature.kind == 2) return {44, 18, 400, 336};
    const int x = (int(width) - 371) / 2, y = (int(height) - 411) / 2;
    return {x, y, x + 371, y + 411};
}

static bool CollectionReady() {
    return feature.snapshot.kind == 1 && feature.snapshot.box == feature.page
        && feature.page >= 1 && feature.page <= std::size(cnCollectGrids);
}

static RECT CollectionCard(const FeatureBead& bead) {
    const auto& grid = cnCollectGrids[feature.page - 1];
    const int x = grid.x + (int(bead.column) - 1) * grid.pitchX + grid.frameX;
    const int y = grid.y + (int(bead.row) - 1) * grid.pitchY + grid.frameY - grid.scroll[feature.offset];
    return {x, y, x + grid.frameW, y + grid.frameH};
}

static const FeatureBead* CollectionHit(POINT mouse) {
    if (!CollectionReady() || !Inside(cnCollectGrids[feature.page - 1].clip, mouse.x, mouse.y))
        return nullptr;
    for (const auto& bead : feature.snapshot.beads) {
        if (Inside(CollectionCard(bead), mouse.x, mouse.y)) return &bead;
    }
    return nullptr;
}

static void CollectionTheme(unsigned theme) {
    if (theme == feature.page) QueueFeature({32});
    else QueueFeature({33, theme});
}

static void CollectionScroll(int direction) {
    const int maxStep = int(cnStyleScrollCounts[feature.page - 1]) - 1;
    feature.offset = unsigned(std::clamp(int(feature.offset) + direction, 0, maxStep));
}

static constexpr int CollectThumbTop = 106;
static constexpr int CollectThumbTravel = 227;

static int CollectionThumbY() {
    const auto& offsets = cnCollectGrids[feature.page - 1].scroll;
    const int limit = offsets[cnStyleScrollCounts[feature.page - 1] - 1];
    return CollectThumbTop + (limit ? CollectThumbTravel * offsets[feature.offset] / limit : 0);
}

static void CollectionScrollTo(int thumbY) {
    const auto& offsets = cnCollectGrids[feature.page - 1].scroll;
    const unsigned count = cnStyleScrollCounts[feature.page - 1];
    const int target = MulDiv(std::clamp(thumbY - CollectThumbTop, 0, CollectThumbTravel),
                              offsets[count - 1], CollectThumbTravel);
    feature.offset = 0;
    for (unsigned step = 1; step < count; ++step) {
        if (abs(offsets[step] - target) < abs(offsets[feature.offset] - target))
            feature.offset = step;
    }
}

static void CollectionOrStyleClick(POINT inside) {
    if (feature.kind == 2) {
        if (Inside({337, 4, 356, 20}, inside.x, inside.y)
            || Inside({174, 289, 234, 312}, inside.x, inside.y)) CloseFeature();
        return;
    }
    if (Inside({337, 86, 361, 99}, inside.x, inside.y)) {
        CollectionScroll(-1);
        return;
    }
    if (Inside({337, 349, 361, 362}, inside.x, inside.y)) {
        CollectionScroll(1);
        return;
    }
    if (Inside({337, 99, 361, 349}, inside.x, inside.y)) {
        const int top = CollectionThumbY();
        if (cnStyleScrollCounts[feature.page - 1] > 1 && inside.y >= top && inside.y < top + 16) {
            feature.scrollGrabY = inside.y - top;
            feature.scrollDragging = true;
        } else {
            CollectionScrollTo(inside.y - 8);
        }
        return;
    }
    const bool firstPage = feature.page < 5;
    if (Inside({140, 377, 168, 397}, inside.x, inside.y) && !firstPage) {
        CollectionTheme(1);
        return;
    }
    if (Inside({196, 377, 226, 397}, inside.x, inside.y) && firstPage) {
        CollectionTheme(5);
        return;
    }
    if (inside.x >= 0 && inside.x < 102 && inside.y >= 88 && inside.y < (firstPage ? 376 : 158)) {
        const unsigned within = unsigned(inside.y - 88);
        if (within % 72 < 70) CollectionTheme(firstPage ? 1 + within / 72 : 5);
        return;
    }
    if (const auto* bead = CollectionHit(inside)) {
        if (!bead->registered && bead->source != NoInventorySlot)
            QueueFeature({34, feature.page, bead->source, bead->id});
    }
}

static const wchar_t* WearSlot(unsigned slot) {
    static const wchar_t* names[] = {
        L"帽子",L"头部",L"脸部",L"上衣",L"下装",L"鞋",L"胸部",L"腰部",L"皮肤",L"光环",L"武器装扮",L"",
        L"武器",L"称号",L"上衣",L"头肩",L"下装",L"鞋",L"腰带",L"项链",L"手镯",L"戒指",L"辅助装备",
        L"魔法石",L"",L"耳环",L"宠物"
    };
    return slot < _countof(names) ? names[slot] : L"";
}

static const wchar_t* InventoryName(unsigned list) {
    switch (list) {
        case 0: return L"物品栏";
        case 1: return L"装扮栏";
        case 3: return L"已穿戴";
        case 7: return L"宠物栏";
        default: return L"";
    }
}

static std::wstring DateInChina(uint64_t seconds) {
    if (seconds > 4102444800ull) return {};
    ULARGE_INTEGER ticks{};
    ticks.QuadPart = (seconds + 28800 + 11644473600ull) * 10000000ull;
    FILETIME file{ticks.LowPart, ticks.HighPart};
    SYSTEMTIME date{};
    if (!FileTimeToSystemTime(&file, &date)) return {};
    wchar_t text[28]{};
    swprintf_s(text, L"%u-%02u-%02u %02u:%02u", date.wYear, date.wMonth, date.wDay, date.wHour, date.wMinute);
    return text;
}

static std::vector<FeatureControl> FeatureControls() {
    std::vector<FeatureControl> controls;
    auto add = [&](int x, int y, int width, int height, std::wstring title, std::wstring detail = {},
                   FeatureRequest command = {}, int local = 0, bool highlighted = false) {
        controls.push_back({{x, y, x + width, y + height}, std::move(title), std::move(detail),
                            command, local, highlighted});
    };
    add(397, 10, 26, 23, L"×", {}, {}, -1);
    if (feature.snapshot.kind != feature.kind) {
        if (!feature.busy) add(159, 100, 120, 24, L"重新读取", {}, {feature.kind == 1 ? 32u : 35u});
        return controls;
    }

    const auto& data = feature.snapshot;
    if (feature.kind == 1) {
        for (size_t i = 0; i < data.boxes.size() && i < 5; ++i) {
            const auto& box = data.boxes[i];
            add(15 + int(i) * 82, 47, 78, 29, box.name, {}, {33, box.id}, 0, box.id == data.box);
        }
        for (size_t i = feature.offset; i < std::min(data.beads.size(), size_t(feature.offset + 12)); ++i) {
            const auto& item = data.beads[i];
            int pos = int(i - feature.offset);
            const bool available = !item.registered && item.source != NoInventorySlot;
            std::wstring detail = item.registered ? L"已登记" : available ? L"点击登记" : L"未收集";
            FeatureRequest request{};
            if (available) request = {34, data.box, item.source, item.id};
            add(15 + (pos % 3) * 138, 116 + (pos / 3) * 48, 132, 42,
                item.name, detail, request, 0, item.registered || available);
        }
        if (feature.offset) add(15, 326, 66, 24, L"上一页", {}, {}, -4);
        if (feature.offset + 12 < data.beads.size()) add(87, 326, 66, 24, L"下一页", {}, {}, -5);
        return controls;
    }

    add(15, 47, 77, 24, L"登记组 1", {}, {}, 1, feature.page == 1);
    add(96, 47, 77, 24, L"登记组 2", {}, {}, 2, feature.page == 2);
    const auto& page = data.pages[feature.page - 1];
    auto skill = std::find_if(data.skills.begin(), data.skills.end(),
                              [&](const FeatureSkill& value) { return value.id == page.skill; });
    std::wstring skillLabel = skill == data.skills.end() ? L"选择要强化的技能" : skill->name;
    add(186, 47, 234, 24, std::move(skillLabel), {}, {}, -2, skill != data.skills.end());

    if (feature.chooseSkill) {
        add(15, 85, 90, 23, L"返回装备", {}, {}, -3);
        add(112, 85, 90, 23, L"清除技能", {}, {36, feature.page, 0});
        for (size_t i = feature.offset; i < std::min(data.skills.size(), size_t(feature.offset + 8)); ++i)
            add(15, 117 + int(i - feature.offset) * 26, 407, 24, data.skills[i].name, {},
                {36, feature.page, data.skills[i].id});
        if (feature.offset) add(287, 85, 64, 23, L"上一页", {}, {}, -4);
        if (feature.offset + 8 < data.skills.size()) add(355, 85, 64, 23, L"下一页", {}, {}, -5);
        return controls;
    }
    if (data.choicePage == feature.page) {
        add(15, 85, 88, 23, L"返回部位", {}, {}, -3);
        auto old = std::find_if(page.registered.begin(), page.registered.end(), [&](const FeatureEquip& entry) {
            return entry.slot == data.choiceSlot;
        });
        if (old != page.registered.end())
            add(110, 85, 86, 23, L"移除登记", {}, {39, feature.page, data.choiceSlot});
        for (size_t i = feature.offset; i < std::min(data.choices.size(), size_t(feature.offset + 8)); ++i) {
            const auto& choice = data.choices[i];
            std::wstring name = std::wstring(InventoryName(choice.list)) + L" · " + choice.name;
            add(15, 117 + int(i - feature.offset) * 26, 407, 24, std::move(name), {},
                {38, feature.page, choice.list, choice.source, choice.item, choice.instance});
        }
        if (feature.offset) add(287, 85, 64, 23, L"上一页", {}, {}, -4);
        if (feature.offset + 8 < data.choices.size()) add(355, 85, 64, 23, L"下一页", {}, {}, -5);
        return controls;
    }

    static const unsigned equipment[] = {12,13,14,15,16,17,18,19,20,21,22,23,25};
    static const unsigned avatar[] = {0,1,2,3,4,5,6,7,8,9,10};
    auto slots = [&](const unsigned* begin, size_t count, int x) {
        for (size_t i = 0; i < count; ++i) {
            unsigned slot = begin[i];
            auto found = std::find_if(page.registered.begin(), page.registered.end(),
                                      [&](const FeatureEquip& value) { return value.slot == slot; });
            const bool registered = found != page.registered.end();
            FeatureRequest request{};
            if (page.skill) request = {37, feature.page, slot};
            add(x, 105 + int(i) * 18, 132, 17, WearSlot(slot), registered ? found->name : L"",
                request, 0, registered);
        }
    };
    slots(equipment, _countof(equipment), 15);
    slots(avatar, _countof(avatar), 153);
    const unsigned pet = 26;
    slots(&pet, 1, 291);
    return controls;
}

static void FeatureLocal(int action) {
    if (action == -1) { CloseFeature(); return; }
    if (action == -2) {
        feature.chooseSkill = !feature.chooseSkill;
        feature.offset = 0;
    } else if (action == -3) {
        feature.chooseSkill = false;
        feature.snapshot.choicePage = 0;
        feature.offset = 0;
    } else if (action == -4 || action == -5) {
        unsigned step = feature.kind == 1 ? 12 : 8;
        feature.offset = action == -4 ? (feature.offset > step ? feature.offset - step : 0)
                                      : feature.offset + step;
    } else if (action == 1 || action == 2) {
        feature.page = action;
        feature.chooseSkill = false;
        feature.offset = 0;
    }
    feature.dirty = true;
}

// Equipment window 0xaf owns the draggable inventory root and the selected
// top-level tab. The 90US item tab is index 0; the CN book follows its two stock buttons.
static bool FeatureInventoryOrigin(POINT& origin, int requiredTab=0, uintptr_t* rootAddress=nullptr, int* currentTab=nullptr) {
#if defined(ASSIST_TEST) || defined(ASSIST_HARNESS)
    return false;
#else
    const uintptr_t base = reinterpret_cast<uintptr_t>(GetModuleHandleW(nullptr)) - 0x00400000;
    uintptr_t manager = 0, begin = 0, end = 0, owner = 0, vtable = 0, root = 0;
    uint8_t shown = 0;
    int tab = -1;
    constexpr uintptr_t slot = (0xaf * 5 + 0x37) * 4;
    const bool found = Read(base + 0x04189ac0, manager) && manager
        && Read(manager + slot + 4, begin) && Read(manager + slot + 8, end)
        && begin && end == begin + sizeof(uintptr_t) && Read(begin, owner) && owner
        && Read(owner, vtable) && vtable == base + 0x0397c1b4
        && Read(owner + 0x100, shown) && shown
        && Read(owner + 0x1c0, tab) && (requiredTab<0 || tab==requiredTab)
        && Read(owner + 0x30, root) && root
        && Read(root, vtable) && vtable == base + 0x03cee0ec
        && Read(root + 0x30, shown) && shown && Read(root + 0x4c, origin);
    if (found && rootAddress) *rootAddress=root;
    if (found && currentTab) *currentTab=tab;
    return found;
#endif
}

static bool FeatureTown() {
#if defined(ASSIST_TEST) || defined(ASSIST_HARNESS) || defined(ASSIST_INPUT_REGRESSION)
    return true;
#else
    const uintptr_t base = reinterpret_cast<uintptr_t>(GetModuleHandleW(nullptr)) - 0x00400000;
    int scene = 0;
    return Read(base + 0x0411787c, scene) && scene == 1;
#endif
}

static unsigned FeatureEntry(bool menu, unsigned width, unsigned height, RECT& bounds) {
    if (!FeatureTown() || width < 640 || height < 440) return 0;
    if (menu) {
        if (NativeMenuBindingReady()) return 0;
        const int x = int(width) / 2 - 172, y = int(height) / 2 + 42;
        bounds = {x - 27, y - 15, x + 27, y + 35};
        return 1;
    }
    POINT origin{};
    if (!FeatureInventoryOrigin(origin)) return 0;
    bounds = {origin.x + 66, origin.y + 144, origin.x + 99, origin.y + 176};
    return 2;
}

static unsigned FeatureEntryHit(POINT position, bool menu) {
#ifdef ASSIST_TEST
    const auto* key = menu ? L"FeatureHarnessCollect" : L"FeatureHarnessBuff";
    const auto* bounds = reinterpret_cast<const RECT*>(GetPropW(window, key));
    return bounds && Inside(*bounds, position.x, position.y) ? (menu ? 1 : 2) : 0;
#else
    RECT bounds{};
    const unsigned kind = FeatureEntry(menu, screenW, screenH, bounds);
    return kind && Inside(bounds, position.x, position.y) ? kind : 0;
#endif
}

#include "native_feature_windows.h"

static bool FeatureInput(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
    if (msg == WM_KEYDOWN && wp == VK_ESCAPE) {
        if (NativeFeatureWindows::Enabled() && FeatureTown() && NativeFeatureWindows::Escape())
            return true;
        Lock lock;
        if (feature.kind) { CloseFeature(); return true; }
        return false;
    }
    if (msg != WM_LBUTTONDOWN && msg != WM_LBUTTONDBLCLK && msg != WM_LBUTTONUP &&
        msg != WM_MOUSEWHEEL && msg != WM_MOUSEMOVE && msg != WM_RBUTTONDOWN && msg != WM_RBUTTONUP)
        return false;
    if (msg==WM_LBUTTONUP) {
        Lock lock;
        feature.scrollDragging=false;
        if (std::exchange(feature.captured,false)) return true;
    }
    POINT point{short(LOWORD(lp)), short(HIWORD(lp))};
    if ((msg==WM_MOUSEWHEEL && !ScreenToClient(hwnd,&point)) || !ClientToCanvas(hwnd,point)) return false;
    if (NativeFeatureWindows::Enabled()) {
        if (msg==WM_RBUTTONDOWN) return NativeFeatureWindows::BuffRightClick(point);
        if (msg!=WM_LBUTTONDOWN && msg!=WM_LBUTTONDBLCLK) return false;
        const bool menu=NativeMenuVisible();
        const unsigned kind=FeatureEntryHit(point,menu);
        if (!NativeFeatureWindows::ClickWindow(point) &&
            !NativeFeatureWindows::ClickBuffInventory(point)) {
            if (!kind || msg==WM_LBUTTONDBLCLK) return false;
            NativeFeatureWindows::Toggle(kind,menu);
        }
        Lock lock;
        feature.captured=true;
        return true;
    }
    {
        Lock lock;
        if (msg == WM_MOUSEMOVE) {
            if (!(wp & MK_LBUTTON)) feature.scrollDragging = false;
            if (!feature.scrollDragging) return false;
            CollectionScrollTo(point.y - feature.bounds.top - feature.scrollGrabY);
            return true;
        }
        if (msg == WM_MOUSEWHEEL) {
            if (feature.kind != 1 || !Inside(feature.bounds, point.x, point.y)) return false;
            CollectionScroll(GET_WHEEL_DELTA_WPARAM(wp) < 0 ? 1 : -1);
            return true;
        }
        if (msg != WM_LBUTTONDOWN) return false;
        if (feature.kind && Inside(feature.bounds, point.x, point.y)) {
            feature.captured = true;
            CollectionOrStyleClick({point.x - feature.bounds.left, point.y - feature.bounds.top});
            return true;
        }
    }
    const unsigned kind = FeatureEntryHit(point, NativeMenuVisible());
    if (!kind) return false;
    Lock lock;
    if (feature.kind == kind) CloseFeature();
    else {
        OpenFeature(kind);
        feature.bounds = FeatureBounds(screenW, screenH);
        Log(kind == 1 ? "FEATURE entry collection" : "FEATURE entry buff");
    }
    feature.captured = true;
    return true;
}

static void FeatureReply(const FeatureRequest& request, BOOL complete, const BYTE* bytes, DWORD n) {
    FeatureSnapshot next;
    std::wstring reason = L"操作未确认，请重新打开面板";
    bool received = false;
    if (complete && n >= 12) {
        uint32_t header[3]{};
        memcpy(header, bytes, sizeof(header));
        if (header[0] == Magic && header[2] == n - 12) {
            if (header[1] == 0) received = DecodeFeature(bytes + 12, n - 12, next);
            else if (header[2] && header[2] < 512) {
                int count = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS,
                    reinterpret_cast<const char*>(bytes + 12), header[2], nullptr, 0);
                if (count) {
                    reason.resize(count);
                    MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS,
                        reinterpret_cast<const char*>(bytes + 12), header[2], reason.data(), count);
                }
            }
        }
    }
    Lock lock;
    auto& feature = request.nativeBuff ? buffFeature : Assist::feature;
    if (feature.epoch != request.epoch) return;
    auto notify = [&] {
        if (!window || !NativeFeatureWindows::Enabled()) return;
        if (request.nativeBuff)
            PostMessageW(window,NativeFeatureWindows::CatalogMessage,request.action,request.a);
        else if (feature.kind==1)
            PostMessageW(window,NativeFeatureWindows::CatalogMessage,0,0);
    };
    feature.busy = false;
    feature.dirty = true;
    if (!received || next.kind != feature.kind) {
        feature.status = std::move(reason);
        notify();
        return;
    }
    if (next.kind == 1 && next.box != feature.page) {
        feature.page = next.box;
        feature.offset = 0;
        feature.scrollDragging = false;
    }
    if (request.action == 36 || request.action == 37 ||
        request.action == 38 || request.action == 39) feature.offset = 0;
    if (request.action == 36) feature.chooseSkill = false;
    feature.snapshot = std::move(next);
    feature.snapshotEquipmentRevision = request.equipmentRevision;
    if (request.nativeBuff) feature.status.clear();
    else feature.status = request.action == 34 || request.action == 38 ? L"已登记" :
                          request.action == 39 ? L"已移除登记" : L"";
    Log(request.action == 34 || request.action == 38 ? "FEATURE registration confirmed" : "FEATURE snapshot loaded");
    notify();
}

static HBITMAP FeaturePaint(void** pixels) {
    BITMAPINFO info{};
    auto& header = info.bmiHeader;
    header.biSize = sizeof(header); header.biWidth = FeatureWidth; header.biHeight = -FeatureHeight;
    header.biPlanes = 1; header.biBitCount = 32; header.biCompression = BI_RGB;
    HBITMAP bitmap = CreateDIBSection(nullptr, &info, DIB_RGB_COLORS, pixels, nullptr, 0);
    if (!bitmap) return nullptr;
    HDC dc = CreateCompatibleDC(nullptr);
    HGDIOBJ oldBitmap = SelectObject(dc, bitmap);
    HFONT font = CreateFontW(-13,0,0,0,FW_NORMAL,FALSE,FALSE,FALSE,DEFAULT_CHARSET,
                            OUT_DEFAULT_PRECIS,CLIP_DEFAULT_PRECIS,NONANTIALIASED_QUALITY,DEFAULT_PITCH,L"宋体");
    HGDIOBJ oldFont = SelectObject(dc, font);
    SetBkMode(dc, TRANSPARENT);
    Fill(dc, 0, 0, FeatureWidth, FeatureHeight, RGB(112,89,49));
    Fill(dc, 1, 1, FeatureWidth-2, FeatureHeight-2, RGB(25,25,23));
    Fill(dc, 4, 4, FeatureWidth-8, 32, RGB(21,32,43));
    Text(dc, 17, 10, feature.kind == 1 ? L"收集箱" : L"Buff 强化", RGB(246,225,174), 180);
    const auto& data = feature.snapshot;
    if (feature.kind == 1) {
        auto box = std::find_if(data.boxes.begin(), data.boxes.end(), [&](const FeatureBox& value) {
            return value.id == data.box;
        });
        if (box != data.boxes.end()) {
            std::wstring progress = L"已登记 " + std::to_wstring(box->registered) + L" / " +
                                    std::to_wstring(box->total);
            std::wstring expiry = L"有效期至 " + DateInChina(box->expires);
            Text(dc, 16, 84, progress.c_str(), RGB(233,211,163), 150);
            Text(dc, 190, 84, expiry.c_str(), RGB(171,161,137), 230);
        }
    } else if (data.kind == 2 && !feature.chooseSkill && data.choicePage != feature.page) {
        Text(dc, 16, 81, L"装备", RGB(232,211,164), 125);
        Text(dc, 154, 81, L"装扮", RGB(232,211,164), 125);
        Text(dc, 292, 81, L"宠物", RGB(232,211,164), 125);
    } else if (data.kind == 2 && feature.chooseSkill && data.skills.empty()) {
        Text(dc, 19, 127, L"没有已学习且可登记的 Buff 技能", RGB(207,191,154), 388);
    } else if (data.kind == 2 && data.choicePage == feature.page && data.choices.empty()) {
        Text(dc, 19, 127, L"没有可登记到这个部位的装备", RGB(207,191,154), 388);
    }
    for (const auto& item : FeatureControls()) {
        const RECT& rect = item.bounds;
        int width = rect.right - rect.left, height = rect.bottom - rect.top;
        COLORREF edge = item.highlighted ? RGB(154,128,75) : RGB(74,65,48);
        Fill(dc, rect.left, rect.top, width, height, edge);
        Fill(dc, rect.left + 1, rect.top + 1, width - 2, height - 2,
             item.highlighted ? RGB(48,43,31) : RGB(32,33,31));
        Text(dc, rect.left + 4, rect.top + (height <= 17 ? -1 : 1), item.title.c_str(),
             RGB(235,224,194), height <= 17 ? 61 : width - 7);
        if (!item.detail.empty())
            Text(dc, rect.left + (height <= 17 ? 61 : 5), rect.top + (height <= 17 ? -1 : 19),
                 item.detail.c_str(), RGB(191,175,129), width - (height <= 17 ? 64 : 9));
    }
    if (!feature.status.empty())
        Text(dc, 16, 354, feature.status.c_str(), RGB(230,199,140), FeatureWidth - 34);
    SelectObject(dc, oldFont); DeleteObject(font); SelectObject(dc, oldBitmap); DeleteDC(dc);
    auto* rgba = static_cast<uint32_t*>(*pixels);
    for (int i = 0; i < FeatureWidth * FeatureHeight; ++i) rgba[i] |= 0xff000000;
    return bitmap;
}
