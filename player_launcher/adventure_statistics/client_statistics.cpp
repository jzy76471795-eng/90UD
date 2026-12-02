#define WIN32_LEAN_AND_MEAN
#define NOMINMAX
#include <windows.h>
#include <commctrl.h>
#include <bcrypt.h>
#include <intrin.h>

#include <algorithm>
#include <array>
#include <bitset>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include <cwchar>

static_assert(sizeof(void*) == 4, "The 90US client uses x86.");

namespace {
constexpr uintptr_t kImageBase = 0x00400000;
constexpr uintptr_t kBind = 0x0092de00;
constexpr uintptr_t kRefresh = 0x0092e620;
constexpr uintptr_t kFindChild = 0x02c84b50;
constexpr uintptr_t kReleaseShared = 0x010a9b90;
constexpr uintptr_t kOwnAdventureCtorCall = 0x0283afe9;
constexpr uintptr_t kOwnAdventureCtor = 0x0093ac80;
constexpr uintptr_t kOwnTabBindCall = 0x0093b121;
constexpr uintptr_t kOwnTabBind = 0x0092ef30;
constexpr uintptr_t kGuildCtorCall = 0x0283a0e9;
constexpr uintptr_t kGuildCtor = 0x009c6bc0;
constexpr uintptr_t kGuildTabBindCall = 0x009c7146;
constexpr uintptr_t kGuildTabBind = 0x009c6ac0;
constexpr uintptr_t kFindWindowControl = 0x01ec4e80;
constexpr uintptr_t kCastTabGroup = 0x007ad3a0;
constexpr uintptr_t kLoadWindowLayout = 0x01ec60a0;
constexpr uintptr_t kParseLayoutFile = 0x02ca28d0;
constexpr uintptr_t kXmlDocumentVtable = 0x039adc94;
constexpr uintptr_t kParseLayoutText = 0x03195320;
constexpr uintptr_t kXmlRootElement = 0x03190d90;
constexpr uintptr_t kAllocateGameWindow = 0x02c72360;
constexpr uintptr_t kDeleteOwnAdventure = 0x0093a6b0;
constexpr uintptr_t kDeleteGuildWindow = 0x009c6970;
constexpr uintptr_t kSelfBind = 0x0092f544;
constexpr uintptr_t kPeerBind = 0x009356b3;
constexpr uintptr_t kSelfCollectionEvent = 0x0093610b;
constexpr uintptr_t kPeerCollectionEvent = 0x0093638b;
constexpr uintptr_t kSelfScrollLookup = 0x00930936;
constexpr uintptr_t kPeerScrollLookup = 0x009356d2;
constexpr uintptr_t kShopScrollLookup = 0x00932bc7;
constexpr uintptr_t kShopScrollEvent = 0x00935336;
constexpr uintptr_t kOwnOpenEvent = 0x00936330;
constexpr uintptr_t kLegacyOwnOpen = 0x00936160;
#if __has_include("expedition_runtime.inc")
constexpr uintptr_t kLegacyExpeditionLayout = 0x00930e63;
constexpr uintptr_t kLegacyExpeditionReadX = 0x00930e71;
constexpr uintptr_t kLegacyExpeditionLayoutEnd = 0x00930e86;
constexpr uintptr_t kLegacyControlX = 0x02c83af0;
constexpr uintptr_t kLegacyAreaSearch = 0x009321d6;
constexpr uintptr_t kLegacyAreaNext = 0x00932762;
constexpr uintptr_t kLegacyMemberSearch = 0x0093281b;
constexpr uintptr_t kLegacyMemberNext = 0x00932b97;
#if __has_include("shop_rows.inc")
constexpr uintptr_t kLegacyShopTooltipInput = 0x00933137;
constexpr uintptr_t kLegacySetControlInput = 0x02c99000;
constexpr uintptr_t kLegacyShopItemSearch = 0x009331e9;
constexpr uintptr_t kLegacyShopItemNext = 0x00933767;
#endif
constexpr std::array<uint8_t, 35> kLegacyExpeditionLayoutCode{
    0x8b, 0xb3, 0x40, 0x10, 0x00, 0x00, 0x8b, 0xbb, 0x48, 0x10, 0x00, 0x00,
    0x8b, 0xce, 0xe8, 0x7a, 0x2c, 0x35, 0x02, 0x50, 0x8b, 0xce, 0xe8, 0x52,
    0x09, 0xe3, 0x01, 0x50, 0x8b, 0xcf, 0xe8, 0x0a, 0x2e, 0x35, 0x02,
};
#endif
constexpr uintptr_t kLegacyShopRefresh = 0x009344c0;
constexpr uintptr_t kLegacySelfCollection = 0x009343e0;
constexpr uintptr_t kLegacyPeerCollection = 0x00935d90;
constexpr uintptr_t kScrollPosition = 0x02cbbc80;
constexpr uintptr_t kSetScrollPosition = 0x02cbbc70;
constexpr uintptr_t kSetScrollMax = 0x02ceba10;
constexpr uintptr_t kSetLocalPosition = 0x02c83fc0;
constexpr uintptr_t kSetImageIndex = 0x02cac7c0;
constexpr uintptr_t kCastImage = 0x00530350;
constexpr uintptr_t kSetVisible = 0x02c9abf0;
constexpr uintptr_t kGameWindowManager = 0x04189ac0;
constexpr uintptr_t kFindGameWindow = 0x02788740;
constexpr int kOwnAdventureWindowId = 0xc1;
constexpr std::array<uint8_t, 14> kFindGameWindowCode{
    0x55, 0x8b, 0xec, 0x8b, 0x45, 0x08, 0x8b, 0x55, 0x0c, 0x8d, 0x44, 0x80, 0x37, 0x8d,
};
constexpr uintptr_t kStartClockCall = 0x01603356;
constexpr uintptr_t kReadPacketWord = 0x02c74a80;
constexpr uintptr_t kNativeClock = 0x01ac58d0;
constexpr std::array<uint8_t, 9> kNativeClockCode{0x55, 0x8b, 0xec, 0x51, 0xb8, 0x68, 0x7e, 0x18, 0x04};
#if __has_include("shop_wallet.inc")
constexpr uintptr_t kClipImage = 0x02cac200;
constexpr uintptr_t kSetTextColor = 0x018c9d20;
constexpr uintptr_t kSetShopScrollSteps = 0x02cbbb90;
constexpr uintptr_t kShopSnapshotRefreshCall = 0x0071c7d7;
constexpr uintptr_t kGetContentCount = 0x0071a180;
constexpr std::array<uint8_t, 8> kClipImageSignature{0x55, 0x8b, 0xec, 0x8b, 0x45, 0x08, 0x8b, 0x55};
constexpr std::array<uint8_t, 8> kTextColorSignature{0x55, 0x8b, 0xec, 0x8b, 0x45, 0x08, 0x89, 0x81};
constexpr std::array<uint8_t, 8> kScrollStepsSignature{0x55, 0x8b, 0xec, 0x8b, 0x45, 0x08, 0x8b, 0x55};
constexpr std::array<uint8_t, 8> kContentCountSignature{0x55, 0x8b, 0xec, 0x8d, 0x81, 0xa8, 0x00, 0x00};
#endif
constexpr char kSupportedGameSha256[] =
    "14b85f7e4325ef2d3c7a420740a88ef16bdd1c8f5bcda97044cc630139a56634";

constexpr std::array<uint8_t, 8> kOriginalRefresh{0x55, 0x8b, 0xec, 0x51, 0x80, 0x7d, 0x08, 0x00};
constexpr std::array<uint8_t, 8> kFindSignature{0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0x58, 0xcf};
constexpr std::array<uint8_t, 8> kReleaseSignature{0x56, 0x8b, 0x71, 0x04, 0x85, 0xf6, 0x74, 0x2a};
constexpr std::array<uint8_t, 8> kBindSignature{0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0x60, 0xaf};
constexpr std::array<uint8_t, 8> kScrollSignature{0x8b, 0x89, 0x98, 0x03, 0x00, 0x00, 0xe9, 0x15};
constexpr std::array<uint8_t, 8> kScrollMaxSignature{0x55, 0x8b, 0xec, 0x83, 0xec, 0x08, 0x56, 0x57};
constexpr std::array<uint8_t, 8> kImageSignature{0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0x48, 0x6a};
constexpr std::array<uint8_t, 8> kCastImageSignature{0x55, 0x8b, 0xec, 0x51, 0x56, 0x8b, 0x75, 0x08};
constexpr std::array<uint8_t, 8> kVisibleSignature{0x55, 0x8b, 0xec, 0x53, 0x8b, 0x5d, 0x08, 0x56};
constexpr std::array<uint8_t, 8> kSetScrollSignature{0x55, 0x8b, 0xec, 0x8b, 0x89, 0x98, 0x03, 0x00};
constexpr std::array<uint8_t, 8> kPositionSignature{0x55, 0x8b, 0xec, 0x8b, 0x55, 0x08, 0x83, 0xec};
constexpr std::array<uint8_t, 8> kOpenSignature{0x56, 0x8b, 0xf1, 0xe8, 0x28, 0xfe, 0xff, 0xff};

#include "collection_jobs.inc"
#if __has_include("collection_portraits.inc")
#include "collection_portraits.inc"
static_assert(std::size(kCollectionPortraits) == std::size(kCollectionJobs));
#endif
constexpr int kCollectionVisibleRows = 5;
constexpr int kCollectionMaxPosition = static_cast<int>(std::size(kCollectionJobs)) - kCollectionVisibleRows;

struct Field {
    const wchar_t* id;
    uintptr_t offset;
};

// The fixed 90US state reader stores the S1/0578 counters through +0x84.
// Their order is also visible in the legacy info renderer at 00928F90–00929193.
constexpr Field kFields[] = {
    {L"cn2018_stat_login",   0x70},
    {L"cn2018_stat_dungeon", 0x6c},
    {L"cn2018_stat_arena",   0x7c},
    {L"cn2018_stat_anton",   0x74},
    {L"cn2018_stat_luke",    0x78},
    {L"cn2018_stat_despair", 0x80},
    {L"cn2018_stat_grief",   0x84},
};

struct Shared {
    uintptr_t control;
    uintptr_t counter;
};
using BindFn = void (__thiscall*)(void*, void*, void*);
using RefreshFn = void (__thiscall*)(void*, int);
using FindFn = Shared* (__thiscall*)(void*, Shared*, const wchar_t*);
using ReleaseFn = void (__thiscall*)(Shared*);
using CastImageFn = Shared* (__cdecl*)(Shared*, const Shared*);
using SetTextFn = void (__thiscall*)(void*, const wchar_t*);
using CollectionFn = void (__thiscall*)(void*);
using ScrollPositionFn = int (__thiscall*)(void*);
using SetIndexFn = void (__thiscall*)(void*, int);
using SetVisibleFn = void (__thiscall*)(void*, bool);
using SetScrollFn = void (__thiscall*)(void*, int, bool);
using SetPositionFn = void (__thiscall*)(void*, int, int);
using ShopRefreshFn = void (__thiscall*)(void*, int);

struct StockDigits {
    std::array<void*, 3> images;
    unsigned capacity;
};
StockDigits BindStockDigits(void* root, const wchar_t* prefix, unsigned capacity);
void DrawStockDigits(const StockDigits& digits, uint32_t value, int width, int canvas, int pitch);

struct Page {
    uintptr_t owner;
    void* root;
    uintptr_t experience;
    uintptr_t text_vtable;
    std::array<uintptr_t, std::size(kFields)> controls;
    StockDigits level;
};

HMODULE gModule = nullptr;
uintptr_t gBase = 0;
Page gSelf{}, gPeer{};
RefreshFn gOriginalRefresh = nullptr;
volatile LONG gReady = 0;
volatile LONG gStartMapGeneration = 0;
volatile LONG gUiThread = 0;
wchar_t gLog[MAX_PATH]{};

uintptr_t Address(uintptr_t address) {
    return gBase + address - kImageBase;
}

bool Read(uintptr_t address, void* out, size_t length) {
    if (address < 0x10000 || length > UINTPTR_MAX - address) {
        return false;
    }
    SIZE_T read = 0;
    return ReadProcessMemory(GetCurrentProcess(), reinterpret_cast<const void*>(address), out, length, &read)
        && read == length;
}

template<class T>
bool Read(uintptr_t address, T& result) {
    return Read(address, &result, sizeof(result));
}

void Log(const char* text) {
    if (!gLog[0]) {
        return;
    }
    const auto file = CreateFileW(gLog, FILE_APPEND_DATA, FILE_SHARE_READ | FILE_SHARE_WRITE,
                                  nullptr, OPEN_ALWAYS, FILE_ATTRIBUTE_NORMAL, nullptr);
    if (file == INVALID_HANDLE_VALUE) {
        return;
    }
    DWORD written = 0;
    WriteFile(file, text, static_cast<DWORD>(std::strlen(text)), &written, nullptr);
    WriteFile(file, "\r\n", 2, &written, nullptr);
    CloseHandle(file);
}

bool __cdecl LoadLayoutResource(const wchar_t* path, void* document) {
    struct Layout {
        const wchar_t* path;
        unsigned resource_id;
    };
    constexpr Layout layouts[] = {
        {L"ui/guild2016/reformguildmain.xui", 210},
        {L"ui/adventurer/adventurerwindow.xui", 211},
        {L"ui/adventurer/tabinfo.xui", 212},
        {L"ui/adventurer/tabattribute.xui", 213},
        {L"ui/adventurer/tabhonorexpert.xui", 214},
        {L"ui/adventurer/cn2018expeditionmounted.xui", 215},
        {L"ui/adventurer/tabshop.xui", 216},
        {L"ui/adventurer/90usraidshop.xui", 217},
    };
    using Load = bool (__cdecl*)(const wchar_t*, void*);
    const auto native = reinterpret_cast<Load>(Address(kParseLayoutFile));
    if (!path) return native(path, document);

    wchar_t name[96]{};
    const size_t length = wcsnlen_s(path, std::size(name));
    if (length >= std::size(name)) return native(path, document);
    for (size_t index = 0; index < length; ++index) {
        name[index] = path[index] == L'\\' ? L'/' : path[index];
    }

    for (const auto& layout : layouts) {
        if (_wcsicmp(name, layout.path) != 0) continue;
        uintptr_t vtable = 0;
        if (!Read(reinterpret_cast<uintptr_t>(document), vtable)
            || vtable != Address(kXmlDocumentVtable)) return native(path, document);

        const auto resource = FindResourceW(gModule, MAKEINTRESOURCEW(layout.resource_id), MAKEINTRESOURCEW(10));
        if (!resource) return native(path, document);
        const auto loaded = LoadResource(gModule, resource);
        const auto* text = static_cast<const char*>(loaded ? LockResource(loaded) : nullptr);
        const auto length = SizeofResource(gModule, resource);
        if (!text || length < 4 || text[length - 1] != '\0') return native(path, document);

        // The embedded text is the same layout from the paired PVF, converted to
        // the native XML parser's UTF-8 input format.
        using Parse = void (__thiscall*)(void*, const char*, void*, int);
        using RootElement = void* (__thiscall*)(void*);
        reinterpret_cast<Parse>(Address(kParseLayoutText))(document, text, nullptr, 0);
        unsigned char error = 1;
        Read(reinterpret_cast<uintptr_t>(document) + 0x48, error);
        const bool ready = !error && reinterpret_cast<RootElement>(Address(kXmlRootElement))(document);
        char message[112]{};
        sprintf_s(message, "Embedded layout %u %s", layout.resource_id, ready ? "ready" : "failed");
        Log(message);
        return ready;
    }
    return native(path, document);
}

bool WindowTabGroupReady(void* window) {
    Shared item{}, tabs{};
    const auto lookup = reinterpret_cast<FindFn>(Address(kFindWindowControl));
    const auto cast = reinterpret_cast<CastImageFn>(Address(kCastTabGroup));
    const auto release = reinterpret_cast<ReleaseFn>(Address(kReleaseShared));
    lookup(window, &item, L"tab_group");
    cast(&tabs, &item);
    const bool ready = tabs.control != 0;
    if (tabs.counter) release(&tabs);
    if (item.counter) release(&item);
    return ready;
}

void BindWindowTabs(void* window, uintptr_t binder, const char* name) {
    const auto bind = reinterpret_cast<CollectionFn>(Address(binder));
    if (WindowTabGroupReady(window)) {
        bind(window);
        return;
    }

    const auto address = reinterpret_cast<uintptr_t>(window);
    uintptr_t root = 0, layout = 0;
    Read(address + 0x30, root);
    Read(address + 0x180, layout);
    using Reload = bool (__thiscall*)(void*);
    const bool reloaded = reinterpret_cast<Reload>(Address(kLoadWindowLayout))(window);
    const bool ready = reloaded && WindowTabGroupReady(window);
    char message[160]{};
    sprintf_s(message, "%s tab_group reload (root=%d, layout=%d, loaded=%d, ready=%d)",
              name, root != 0, layout != 0, reloaded, ready);
    Log(message);
    if (ready) bind(window);
}

void __fastcall BindOwnAdventureTabs(void* window, void*) {
    BindWindowTabs(window, kOwnTabBind, "Own Adventure");
}

void __fastcall BindGuildTabs(void* window, void*) {
    BindWindowTabs(window, kGuildTabBind, "Guild");
}

struct TabbedWindow {
    uintptr_t constructor;
    uintptr_t destructor;
    uintptr_t tab_group_offset;
    size_t size;
    const char* name;
};

void* CreateTabbedWindow(void* storage, void* manager, const TabbedWindow& type) {
    using Create = void* (__thiscall*)(void*, void*);
    using Allocate = void* (__cdecl*)(size_t);
    using Delete = void* (__thiscall*)(void*, unsigned);
    const auto create = reinterpret_cast<Create>(Address(type.constructor));
    const auto allocate = reinterpret_cast<Allocate>(Address(kAllocateGameWindow));
    const auto destroy = reinterpret_cast<Delete>(Address(type.destructor));
    for (unsigned attempt = 0; storage && attempt < 2; ++attempt) {
        auto* window = create(storage, manager);
        if (!window) return nullptr;
        uintptr_t tabs = 0;
        Read(reinterpret_cast<uintptr_t>(window) + type.tab_group_offset, tabs);
        if (tabs) {
            if (attempt != 0) {
                char message[96]{};
                sprintf_s(message, "%s layout ready on retry", type.name);
                Log(message);
            }
            return window;
        }
        // The native manager has yet to register this window.
        destroy(window, 1);
        storage = attempt == 0 ? allocate(type.size) : nullptr;
    }
    char message[96]{};
    sprintf_s(message, "%s open deferred because the layout is unavailable", type.name);
    Log(message);
    return nullptr;
}

void* __fastcall CreateOwnAdventure(void* storage, void*, void* manager) {
    constexpr TabbedWindow type{kOwnAdventureCtor, kDeleteOwnAdventure, 0x298, 0x1a88, "Own Adventure"};
    return CreateTabbedWindow(storage, manager, type);
}

void* __fastcall CreateGuildWindow(void* storage, void*, void* manager) {
    constexpr TabbedWindow type{kGuildCtor, kDeleteGuildWindow, 0x248, 0xef0, "Guild"};
    return CreateTabbedWindow(storage, manager, type);
}

#if __has_include("diagnose_collection.inc")
LONG CALLBACK TraceCollectionException(EXCEPTION_POINTERS* pointers) {
    const auto& record = *pointers->ExceptionRecord;
    if (record.ExceptionCode == EXCEPTION_ACCESS_VIOLATION
        || record.ExceptionCode == EXCEPTION_ILLEGAL_INSTRUCTION) {
        const auto& cpu = *pointers->ContextRecord;
        std::array<unsigned long, 6> stack{};
        std::array<unsigned long, 4> frame{};
        SIZE_T written = 0;
        ReadProcessMemory(GetCurrentProcess(), reinterpret_cast<void*>(cpu.Esp), stack.data(), sizeof(stack), &written);
        ReadProcessMemory(GetCurrentProcess(), reinterpret_cast<void*>(cpu.Ebp), frame.data(), sizeof(frame), &written);
        char details[260]{};
        sprintf_s(details, "QA exception %08lx eip=%08lx fault=%08lx ecx=%08lx ebx=%08lx esi=%08lx edi=%08lx dll=%08lx stack=%08lx,%08lx,%08lx,%08lx frame=%08lx,%08lx,%08lx,%08lx",
                  record.ExceptionCode, cpu.Eip, static_cast<unsigned long>(record.ExceptionInformation[1]),
                  cpu.Ecx, cpu.Ebx, cpu.Esi, cpu.Edi, reinterpret_cast<unsigned long>(gModule),
                  stack[0], stack[1], stack[2], stack[3], frame[0], frame[1], frame[2], frame[3]);
        Log(details);
        if (cpu.Eip == Address(kFindChild + 0x50)) {
            wchar_t name[48]{};
            ReadProcessMemory(GetCurrentProcess(), reinterpret_cast<void*>(cpu.Ebx), name, sizeof(name) - sizeof(wchar_t), &written);
            sprintf_s(details, "QA control name: %.47ls", name);
            Log(details);
        }
    }
    return EXCEPTION_CONTINUE_SEARCH;
}
#endif

bool IsSupportedExecutable() {
    wchar_t path[MAX_PATH]{};
    const auto length = GetModuleFileNameW(nullptr, path, MAX_PATH);
    if (!length || length >= MAX_PATH) {
        return false;
    }
    const auto file = CreateFileW(path, GENERIC_READ, FILE_SHARE_READ, nullptr, OPEN_EXISTING,
                                  FILE_FLAG_SEQUENTIAL_SCAN, nullptr);
    if (file == INVALID_HANDLE_VALUE) {
        return false;
    }
    BCRYPT_ALG_HANDLE algorithm = nullptr;
    BCRYPT_HASH_HANDLE hash = nullptr;
    uint8_t block[32768], digest[32];
    bool ok = BCryptOpenAlgorithmProvider(&algorithm, BCRYPT_SHA256_ALGORITHM, nullptr, 0) == 0
        && BCryptCreateHash(algorithm, &hash, nullptr, 0, nullptr, 0, 0) == 0;
    while (ok) {
        DWORD bytes = 0;
        if (!ReadFile(file, block, sizeof(block), &bytes, nullptr)) {
            ok = false;
            break;
        }
        if (!bytes) {
            break;
        }
        ok = BCryptHashData(hash, block, bytes, 0) == 0;
    }
    if (ok) {
        ok = BCryptFinishHash(hash, digest, sizeof(digest), 0) == 0;
    }
    if (hash) {
        BCryptDestroyHash(hash);
    }
    if (algorithm) {
        BCryptCloseAlgorithmProvider(algorithm, 0);
    }
    CloseHandle(file);
    if (!ok) {
        return false;
    }
    constexpr char hex[] = "0123456789abcdef";
    char result[65]{};
    for (size_t i = 0; i < sizeof(digest); ++i) {
        result[i * 2] = hex[digest[i] >> 4];
        result[i * 2 + 1] = hex[digest[i] & 15];
    }
    return std::strcmp(result, kSupportedGameSha256) == 0;
}

bool OnUiThread() {
    const auto thread = static_cast<LONG>(GetCurrentThreadId());
    const auto owner = InterlockedCompareExchange(&gUiThread, thread, 0);
    return owner == 0 || owner == thread;
}

void BindStatistics(Page& page, void* owner, void* root) {
    page = {};
    uintptr_t experience = 0;
    uintptr_t vtable = 0;
    const auto address = reinterpret_cast<uintptr_t>(owner);
    if (!root || !Read(address + 0x50, experience) || !experience || !Read(experience, vtable)) {
        return;
    }
    const auto find = reinterpret_cast<FindFn>(Address(kFindChild));
    const auto release = reinterpret_cast<ReleaseFn>(Address(kReleaseShared));
    std::array<uintptr_t, std::size(kFields)> controls{};
    for (size_t index = 0; index < std::size(kFields); ++index) {
        Shared item{};
        find(root, &item, kFields[index].id);
        uintptr_t actual = 0;
        if (item.control && Read(item.control, actual) && actual == vtable) {
            controls[index] = item.control;
        }
        if (item.counter) {
            release(&item);
        }
        if (!controls[index]) {
            return;
        }
    }
    // All controls are owned by this page's XUI. The experience control is
    // rechecked on refresh so a later window cannot inherit stale pointers.
    page = {address, root, experience, vtable, controls, BindStockDigits(root, L"cn2018_level_number", 2)};
    Log("Bound 7 Adventure Group statistic fields");
}

void ApplyStatistics(const Page& page) {
    uintptr_t experience = 0;
    uintptr_t data = 0;
    if (!page.owner || !Read(page.owner + 0x50, experience) || experience != page.experience
        || !Read(page.owner, data) || !data) {
        return;
    }
    uintptr_t setter = 0;
    if (!Read(page.text_vtable + 0xe0, setter) || setter < gBase || setter >= Address(0x03500000)) {
        return;
    }
    const auto set = reinterpret_cast<SetTextFn>(setter);
    uint32_t level = 0;
    if (Read(data + 0x20, level) && level >= 1 && level <= 30) {
        DrawStockDigits(page.level, level, 64, 33, 23);
    }
    for (size_t index = 0; index < std::size(kFields); ++index) {
        uintptr_t vtable = 0;
        uint32_t value = 0;
        if (!Read(page.controls[index], vtable) || vtable != page.text_vtable
            || !Read(data + kFields[index].offset, value)) {
            continue;
        }
        wchar_t buffer[16]{};
        if (swprintf_s(buffer, L"%u", value) > 0) {
            set(reinterpret_cast<void*>(page.controls[index]), buffer);
        }
    }
}

void __fastcall BindSelf(void* page, void*, void* root, void* ref) {
    reinterpret_cast<BindFn>(Address(kBind))(page, root, ref);
    if (gReady && OnUiThread()) {
        BindStatistics(gSelf, page, root);
    }
}

void __fastcall BindPeer(void* page, void*, void* root, void* ref) {
    reinterpret_cast<BindFn>(Address(kBind))(page, root, ref);
    if (gReady && OnUiThread()) {
        BindStatistics(gPeer, page, root);
    }
}

#if __has_include("trait_rows.inc")
void BindOwnTraits(void* window);
#endif
#if __has_include("shop_rows.inc")
void BindStockShop(void* window);
#endif
#if __has_include("expedition_rows.inc")
void BindStockExpedition(void* window);
#endif

void __fastcall Refresh(void* page, void*, int reset) {
    gOriginalRefresh(page, reset);
    if (!gReady || !OnUiThread()) {
        return;
    }
    const auto owner = reinterpret_cast<uintptr_t>(page);
    if (owner == gSelf.owner) {
        ApplyStatistics(gSelf);
#if __has_include("trait_rows.inc")
        BindOwnTraits(reinterpret_cast<void*>(owner - 0x2a8));
#endif
#if __has_include("shop_rows.inc")
        BindStockShop(reinterpret_cast<void*>(owner - 0x2a8));
#endif
#if __has_include("expedition_rows.inc")
        BindStockExpedition(reinterpret_cast<void*>(owner - 0x2a8));
#endif
    } else if (owner == gPeer.owner) {
        ApplyStatistics(gPeer);
    }
}

uintptr_t FindControl(void* root, const wchar_t* id) {
    if (!root) {
        return 0;
    }
    Shared item{};
    reinterpret_cast<FindFn>(Address(kFindChild))(root, &item, id);
    const auto control = item.control;
    if (item.counter) {
        reinterpret_cast<ReleaseFn>(Address(kReleaseShared))(&item);
    }
    return control;
}

void* FindImage(void* root, const wchar_t* id) {
    if (!root) {
        return nullptr;
    }
    Shared control{}, image{};
    const auto find = reinterpret_cast<FindFn>(Address(kFindChild));
    const auto cast = reinterpret_cast<CastImageFn>(Address(kCastImage));
    const auto release = reinterpret_cast<ReleaseFn>(Address(kReleaseShared));
    find(root, &control, id);
    if (control.control) {
        cast(&image, &control);
    }
    const auto result = image.control;
    if (image.counter) {
        release(&image);
    }
    if (control.counter) {
        release(&control);
    }
    return reinterpret_cast<void*>(result);
}

bool ApplyScrollRange(uintptr_t scroll, int maximum_position) {
    uintptr_t slider = 0, slider_type = 0, set_max = 0;
    int maximum = 0;
    if (!Read(scroll + 0x398, slider) || !Read(slider, slider_type)
        || !Read(slider_type + 0xe4, set_max) || set_max != Address(kSetScrollMax)
        || !Read(slider + 0x3a8, maximum)) {
        return false;
    }
    if (maximum != maximum_position) {
        auto* control = reinterpret_cast<void*>(scroll);
        // The engine would notify the owner before changing its upper bound
        // if the current position had to be clamped.
        const int top = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition))(control);
        if (top > maximum_position) {
            reinterpret_cast<SetScrollFn>(Address(kSetScrollPosition))(control, maximum_position, false);
        }
        reinterpret_cast<SetIndexFn>(set_max)(reinterpret_cast<void*>(slider), maximum_position);
    }
    return true;
}

Shared* BindStockScroll(void* root, Shared* result, const wchar_t* id,
                        const wchar_t* stock_id, int range, const char* log_message) {
    const auto find = reinterpret_cast<FindFn>(Address(kFindChild));
    const auto release = reinterpret_cast<ReleaseFn>(Address(kReleaseShared));
    find(root, result, id);
    if (!gReady || !OnUiThread() || !result->control) {
        return result;
    }
    Shared stock{};
    find(root, &stock, stock_id);
    uintptr_t legacy_type = 0, stock_type = 0;
    if (stock.control && Read(result->control, legacy_type) && Read(stock.control, stock_type)
        && legacy_type == stock_type && ApplyScrollRange(stock.control, range)) {
        if (result->counter) {
            release(result);
        }
        *result = stock;
        Log(log_message);
    } else if (stock.counter) {
        release(&stock);
    }
    return result;
}

Shared* __fastcall BindCollectionScroll(void* root, void*, Shared* result, const wchar_t* id) {
    return BindStockScroll(root, result, id, L"col_scroll", kCollectionMaxPosition,
                           "Bound native CN collection scrollbar");
}

#if __has_include("shop_rows.inc")
constexpr wchar_t kShopScrollId[] = L"shop_item_scroll";
bool RefreshShopShelf(void* window);
#else
constexpr wchar_t kShopScrollId[] = L"cn2018_shop_0_shop_item_scroll";
#endif
constexpr int kShopMaxPosition = 1;

Shared* __fastcall BindShopScroll(void* root, void*, Shared* result, const wchar_t* id) {
    return BindStockScroll(root, result, id, kShopScrollId, kShopMaxPosition,
                           "Bound native CN shop scrollbar");
}

#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
struct CollectionMember {
    uint32_t character, job, branch, expertise, registered;
    wchar_t name[24];
    uint8_t attributes[3];
    uint8_t reserved;
    uint64_t expertise_exp;
};
static_assert(sizeof(CollectionMember) == 80);
std::array<CollectionMember, 128> gCollectionMembers{};
size_t gCollectionMemberCount = 0;

int CollectionGrade(const CollectionMember& member) {
    // The six stock grades start at levels 1, 10, 20, 30, 40 and 50.
    return static_cast<int>(std::min(member.expertise / 10, 5u));
}

const CollectionMember* CollectionRepresentative(int key) {
    for (size_t index = 0; index < gCollectionMemberCount; ++index) {
        const auto& member = gCollectionMembers[index];
        if (member.registered && member.job * 8 + member.branch == static_cast<uint32_t>(key)) {
            return &member;
        }
    }
    return nullptr;
}

constexpr uint32_t kPeerCollectionMarker = 0x7fcf0200;
constexpr uintptr_t kReadAdventureStatusBlob = 0x02bf4bc0;
constexpr uintptr_t kReadAdventureStatusBlobCall = 0x0071c5f6;
constexpr uintptr_t kOpenPeerAdventureCall = 0x0071cbff;
constexpr uintptr_t kOpenAdventureWindow = 0x0278b220;
constexpr int kPeerAdventureWindow = 0xc2;
using PeerCollectionGrades = std::array<uint8_t, 16 * 8>;
PeerCollectionGrades gPendingPeerGrades{};
bool gPendingPeerData = false;
struct PeerCollectionSnapshot {
    uintptr_t owner;
    PeerCollectionGrades grades;
};
PeerCollectionSnapshot gPeerCollection{};

uint32_t __cdecl ReadAdventureStatusBlob(void* blob) {
    const auto length = reinterpret_cast<uint32_t (__cdecl*)(void*)>(
        Address(kReadAdventureStatusBlob))(blob);
    gPendingPeerData = false;
    constexpr uint32_t status_size = 3340;
    constexpr uintptr_t content_offset = 1292;
    struct ContentRow { uint32_t id, value; };
    std::array<ContentRow, 256> rows{};
    if (length != status_size || !Read(reinterpret_cast<uintptr_t>(blob) + content_offset, rows)) {
        return length;
    }
    const auto marker = std::find_if(rows.begin(), rows.end(), [](const ContentRow& row) {
        return row.id == kPeerCollectionMarker && row.value == 1;
    });
    if (marker == rows.end()) {
        return length;
    }
    gPendingPeerGrades = {};
    for (const auto& row : rows) {
        if (row.id > kPeerCollectionMarker && row.value >= 1 && row.value <= 6) {
            const auto key = row.id - kPeerCollectionMarker - 1;
            if (key < gPendingPeerGrades.size()) {
                gPendingPeerGrades[key] = static_cast<uint8_t>(row.value);
            }
        }
    }
    gPendingPeerData = true;
    return length;
}

int PeerCollectionGrade(uintptr_t owner, int key) {
    if (gPeerCollection.owner != owner || key < 0 || static_cast<size_t>(key) >= gPeerCollection.grades.size()) {
        return -1;
    }
    return static_cast<int>(gPeerCollection.grades[key]) - 1;
}
#endif

bool RefreshCollection(void* window, uintptr_t page_offset, uintptr_t scroll_offset,
                       uintptr_t text_vtable) {
    constexpr int cards_per_row = 5;
    struct Card {
        void* image;
        void* caption;
        void* badge;
    };
    struct Row {
        void* job_icon;
        void* collected_effect;
        std::array<Card, cards_per_row> cards;
    };

    const auto owner = reinterpret_cast<uintptr_t>(window);
    uintptr_t page = 0, scroll = 0;
    if (!Read(owner + page_offset, page) || !page || !Read(owner + scroll_offset, scroll) || !scroll) {
        return false;
    }
    auto* root = reinterpret_cast<void*>(page);
    if (FindControl(root, L"col_scroll") != scroll) {
        return false;
    }
    // The native account refresh sets the legacy roster bound before firing
    // the scroll event. Restore the original CN roster bound here as well.
    if (!ApplyScrollRange(scroll, kCollectionMaxPosition)) {
        return true;
    }
    const int top = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition))(reinterpret_cast<void*>(scroll));
    if (top < 0 || top > kCollectionMaxPosition) {
        return true;
    }
    uintptr_t set_text = 0;
    if (!text_vtable || !Read(text_vtable + 0xe0, set_text)
        || set_text < gBase || set_text >= Address(0x03500000)) {
        return true;
    }
    const auto typed_control = [root](const wchar_t* id, uintptr_t expected) -> void* {
        const auto control = FindControl(root, id);
        uintptr_t vtable = 0;
        return control && Read(control, vtable) && vtable == expected ? reinterpret_cast<void*>(control) : nullptr;
    };
    std::array<Row, kCollectionVisibleRows> slots{};
    for (int row = 0; row < kCollectionVisibleRows; ++row) {
        wchar_t id[32]{};
        swprintf_s(id, L"col_job_%d0", row);
        auto& entry = slots[row];
        entry.job_icon = FindImage(root, id);
        swprintf_s(id, L"col_job_%d0_bg", row);
        entry.collected_effect = reinterpret_cast<void*>(FindControl(root, id));
        if (!entry.job_icon) {
            Log("Collection job icon type mismatch");
            return true;
        }
        for (int column = 0; column < cards_per_row; ++column) {
            auto& card = entry.cards[column];
            swprintf_s(id, L"col_slot_%d%d", row, column);
            card.image = FindImage(root, id);
            swprintf_s(id, L"col_slot_%d%d_job_text", row, column);
            card.caption = typed_control(id, text_vtable);
            swprintf_s(id, L"col_slot_%d%d_icon", row, column);
            card.badge = FindImage(root, id);
            if (!card.image || !card.caption || !card.badge) {
                Log("Collection card type mismatch");
                return true;
            }
        }
    }
    const auto image_index = reinterpret_cast<SetIndexFn>(Address(kSetImageIndex));
    const auto caption = reinterpret_cast<SetTextFn>(set_text);
    const auto visible = reinterpret_cast<SetVisibleFn>(Address(kSetVisible));
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
    const bool own = page_offset == 0x278;
#endif
    for (int row = 0; row < kCollectionVisibleRows; ++row) {
#if __has_include("collection_portraits.inc")
        image_index(slots[row].job_icon, kCollectionGroupFrames[top + row]);
#else
        image_index(slots[row].job_icon, top + row);
#endif
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
        bool collected = own || gPeerCollection.owner == owner;
#endif
        for (int column = 0; column < cards_per_row; ++column) {
            const auto& card = slots[row].cards[column];
            const auto* name = kCollectionJobs[top + row][column];
            visible(card.badge, false);
            if (name) {
                caption(card.caption, name);
#if __has_include("collection_portraits.inc")
                int frame = kCollectionPortraits[top + row][column];
#if __has_include("shop_wallet.inc")
                const auto key = kCollectionKeys[top + row][column];
                const auto* representative = own ? CollectionRepresentative(key) : nullptr;
                const auto rank = own ? (representative ? CollectionGrade(*representative) : -1)
                                      : PeerCollectionGrade(owner, key);
                collected = collected && rank >= 0;
                if (rank >= 0) {
                    --frame;
                    image_index(card.badge, 6 + rank);
                    visible(card.badge, true);
                }
#endif
                image_index(card.image, frame);
#endif
            }
            visible(card.image, name != nullptr);
        }
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
        if (slots[row].collected_effect) {
            visible(slots[row].collected_effect, collected);
        }
#endif
    }
    char message[64]{};
    sprintf_s(message, "Collection scroll rows %d-%d", top + 1, top + kCollectionVisibleRows);
    Log(message);
    return true;
}

void __fastcall ScrollSelfCollection(void* window, void*) {
    if (!gReady || !OnUiThread() || !RefreshCollection(window, 0x278, 0xc84, gSelf.text_vtable)) {
        reinterpret_cast<CollectionFn>(Address(kLegacySelfCollection))(window);
    }
}

void __fastcall ScrollPeerCollection(void* window, void*) {
    if (!gReady || !OnUiThread() || !RefreshCollection(window, 0x1f0, 0x3ec, gPeer.text_vtable)) {
        reinterpret_cast<CollectionFn>(Address(kLegacyPeerCollection))(window);
    }
}

#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
void* __fastcall OpenPeerAdventure(void* manager, void*, int window_id, void* state, unsigned target) {
    const bool have_collection = gPendingPeerData;
    const auto grades = gPendingPeerGrades;
    gPeerCollection = {};
    gPendingPeerData = false;
    using OpenWindow = void* (__thiscall*)(void*, int, void*, unsigned);
    void* window = reinterpret_cast<OpenWindow>(Address(kOpenAdventureWindow))(manager, window_id, state, target);
    const auto owner = reinterpret_cast<uintptr_t>(window);
    if (window && have_collection && window_id == kPeerAdventureWindow && target
        && gPeer.owner == owner + 0x2e8 && OnUiThread()) {
        // The stock peer window receives a scalar copy without the content map.
        gPeerCollection = {owner, grades};
        Log("Original peer collection ranks attached to viewed Adventurer");
        RefreshCollection(window, 0x1f0, 0x3ec, gPeer.text_vtable);
    }
    return window;
}
#endif

#if !__has_include("shop_rows.inc")
bool RefreshShopShelf(void* window) {
    const auto owner = reinterpret_cast<uintptr_t>(window);
    uintptr_t root = 0, scroll = 0;
    if (!Read(owner + 0x288, root) || !root || !Read(owner + 0x1610, scroll) || !scroll
        || FindControl(reinterpret_cast<void*>(root), kShopScrollId) != scroll) {
        return false;
    }
    if (!ApplyScrollRange(scroll, kShopMaxPosition)) {
        return true;
    }
    const int row = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition))(reinterpret_cast<void*>(scroll));
    if (row < 0 || row > kShopMaxPosition) {
        return true;
    }
    // The original shelf is two columns wide with five rows. Its 11th
    // stock product occupies the first slot of the extra row.
    constexpr int columns = 2, visible_rows = 5, products = 11;
    std::array<uintptr_t, products> slots{};
    uintptr_t slot_type = 0;
    for (int i = 0; i < products; ++i) {
        wchar_t id[48]{};
        swprintf_s(id, L"cn2018_shop_0_shop_item_slot_%02d", i);
        slots[i] = FindControl(reinterpret_cast<void*>(root), id);
        uintptr_t type = 0;
        if (!Read(slots[i], type) || (i > 0 && type != slot_type)) {
            return true;
        }
        slot_type = type;
    }
    const auto position = reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition));
    const auto visible = reinterpret_cast<SetVisibleFn>(Address(kSetVisible));
    for (int i = 0; i < products; ++i) {
        auto* slot = reinterpret_cast<void*>(slots[i]);
        const int local_row = i / columns - row;
        const bool on_screen = local_row >= 0 && local_row < visible_rows;
        if (on_screen) {
            position(slot, i % columns * 255, local_row * 61);
        }
        visible(slot, on_screen);
    }
    Log(row ? "Shop scroll rows 2-6" : "Shop scroll rows 1-5");
    return true;
}
#endif

void __fastcall ScrollShop(void* window, void*, int reset) {
#if __has_include("shop_rows.inc") && __has_include("expedition_runtime.inc")
    if (gReady && OnUiThread()) {
        BindStockShop(window);
        RefreshShopShelf(window);
        return;
    }
#endif
    if (!gReady || !OnUiThread() || !RefreshShopShelf(window)) {
        reinterpret_cast<ShopRefreshFn>(Address(kLegacyShopRefresh))(window, reset);
    }
}

#if __has_include("trait_rows.inc")
struct TraitRow {
    const wchar_t* label;
    const wchar_t* value;
};
#include "trait_rows.inc"

struct TraitControls {
    uintptr_t panel, label, value;
};

struct TraitPage {
    uintptr_t owner, root, track, previous, next, now, selector, focus, caption, badge;
    TraitControls rows[3][9];
    int selected, hovered, current, pressed;
    bool button_down;
};

TraitPage gTraits{};
constexpr UINT_PTR kTraitInput = 0x2018;

bool SetStockText(uintptr_t control, const wchar_t* text) {
    uintptr_t type = 0, setter = 0;
    if (!gSelf.text_vtable || !Read(control, type) || type != gSelf.text_vtable
        || !Read(type + 0xe0, setter) || setter < gBase || setter >= Address(0x03500000)) {
        return false;
    }
    reinterpret_cast<SetTextFn>(setter)(reinterpret_cast<void*>(control), text);
    return true;
}

int OwnAdventureLevel(uintptr_t window) {
    // The native overview binds its state pointer at +0x2a8. The S0/0545
    // reader stores its decoded Adventure Group level at +0x20.
    uintptr_t state = 0;
    int level = 0;
    if (!Read(window + 0x2a8, state) || !Read(state + 0x20, level) || level < 1 || level > 30) {
        return 0;
    }
    return level;
}

void ShowCurrentTraitLevel(int level) {
    if (level == gTraits.current) {
        return;
    }
    wchar_t text[8]{};
    if (level) {
        swprintf_s(text, L"%d", level);
        reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition))(
            reinterpret_cast<void*>(gTraits.now), 21 * level - 8, -28);
    }
    SetStockText(gTraits.badge, text);
    reinterpret_cast<SetVisibleFn>(Address(kSetVisible))(reinterpret_cast<void*>(gTraits.now), level != 0);
    gTraits.current = level;
}

void ShowTraitLevel(int level) {
    if (!gTraits.root || level < 1 || level > 30 || level == gTraits.selected) {
        return;
    }
    wchar_t caption[12]{};
    swprintf_s(caption, L"Lv. %d", level);
    if (!SetStockText(gTraits.caption, caption)) {
        return;
    }
    const auto visible = reinterpret_cast<SetVisibleFn>(Address(kSetVisible));
    const auto position = reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition));
    position(reinterpret_cast<void*>(gTraits.selector), 21 * level - 4, -3);
    for (size_t column = 0; column < 3; ++column) {
        for (size_t row = 0; row < 9; ++row) {
            const auto& entry = kTraitLevels[level - 1][column][row];
            const auto& handles = gTraits.rows[column][row];
            const bool populated = entry.label && SetStockText(handles.label, entry.label)
                && SetStockText(handles.value, entry.value);
            visible(reinterpret_cast<void*>(handles.panel), populated);
        }
    }
    gTraits.selected = level;
    char log[48]{};
    sprintf_s(log, "Original trait page selected Lv.%d", level);
    Log(log);
}

bool ControlRect(uintptr_t control, RECT& rect) {
    std::array<int, 2> origin{}, size{};
    if (!Read(control + 0x4c, origin) || !Read(control + 0x3c, size)) {
        return false;
    }
    rect = {origin[0], origin[1], origin[0] + size[0], origin[1] + size[1]};
    return true;
}

RECT StockCanvas(RECT client) {
    constexpr uintptr_t kNativeUiSize = 0x0412da68;
    SIZE size{};
    if (Read(Address(kNativeUiSize), size) &&
        size.cx >= 640 && size.cx <= 8192 && size.cy >= 440 && size.cy <= 8192) {
        return {0, 0, size.cx, size.cy};
    }
    return client;
}

bool StockCanvasRect(HWND target, RECT& canvas) {
    if (!GetClientRect(target, &canvas) || canvas.right <= 0 || canvas.bottom <= 0) return false;
    canvas = StockCanvas(canvas);
    return true;
}

bool StockCursor(HWND target, POINT& cursor) {
    RECT client{};
    if (GetAncestor(GetForegroundWindow(), GA_ROOT) != GetAncestor(target, GA_ROOT)
        || !GetCursorPos(&cursor) || !ScreenToClient(target, &cursor)
        || !GetClientRect(target, &client) || !PtInRect(&client, cursor)) return false;
    const RECT canvas = StockCanvas(client);
    cursor = {MulDiv(cursor.x, canvas.right, client.right),
              MulDiv(cursor.y, canvas.bottom, client.bottom)};
    return true;
}

bool Contains(uintptr_t control, POINT cursor) {
    RECT bounds{};
    return ControlRect(control, bounds) && PtInRect(&bounds, cursor);
}

uintptr_t FindOpenOwnAdventureWindow() {
    uintptr_t manager = 0;
    if (!Read(Address(kGameWindowManager), manager) || !manager) {
        return 0;
    }
    using FindWindow = uintptr_t (__thiscall*)(void*, int, int);
    return reinterpret_cast<FindWindow>(Address(kFindGameWindow))(
        reinterpret_cast<void*>(manager), kOwnAdventureWindowId, 0);
}

bool StockPageActive(uintptr_t owner, int page) {
    // A retained window can still report that it is open after being removed from the manager.
    uint8_t open = 0;
    int selected = -1;
    return owner && Read(owner + 0x100, open) && open
        && Read(owner + 0x2a0, selected) && selected == page
        && FindOpenOwnAdventureWindow() == owner;
}

bool StockVisible(uintptr_t control) {
    uint8_t visible = 0;
    return Read(control + 0x30, visible) && visible;
}

void SetStockVisible(uintptr_t control, bool visible) {
    if (control) {
        reinterpret_cast<SetVisibleFn>(Address(kSetVisible))(reinterpret_cast<void*>(control), visible);
    }
}

void SetStockEnabled(uintptr_t control, bool enabled) {
    // The stock XUI reader dispatches IsEnable through this virtual function.
    constexpr uintptr_t kEnableDispatch = 0x02c86244;
    constexpr std::array<uint8_t, 6> expected{0x8b, 0x40, 0x0c, 0x52, 0xff, 0xd0};
    std::array<uint8_t, expected.size()> code{};
    uintptr_t vtable = 0, setter = 0;
    if (Read(Address(kEnableDispatch), code) && code == expected && Read(control, vtable)
        && Read(vtable + 0x0c, setter) && setter >= gBase && setter < Address(0x03500000)) {
        reinterpret_cast<SetVisibleFn>(setter)(reinterpret_cast<void*>(control), enabled);
    }
}

void SetStockImage(void* control, int index) {
    if (control) {
        reinterpret_cast<SetIndexFn>(Address(kSetImageIndex))(control, index);
    }
}

StockDigits BindStockDigits(void* root, const wchar_t* prefix, unsigned capacity) {
    StockDigits digits{};
    for (unsigned i = 0; i < capacity; ++i) {
        wchar_t id[64]{};
        swprintf_s(id, L"%ls_%u", prefix, i);
        digits.images[i] = FindImage(root, id);
        if (!digits.images[i]) return {};
    }
    digits.capacity = capacity;
    return digits;
}

void DrawStockDigits(const StockDigits& digits, uint32_t value, int width, int canvas, int pitch) {
    wchar_t text[12]{};
    const int length = swprintf_s(text, L"%u", value);
    const bool fits = length > 0 && static_cast<unsigned>(length) <= digits.capacity;
    const int first = (width - canvas - pitch * (length - 1)) / 2;
    const auto position = reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition));
    for (unsigned i = 0; i < digits.capacity; ++i) {
        auto* image = digits.images[i];
        const bool show = fits && i < static_cast<unsigned>(length);
        SetStockVisible(reinterpret_cast<uintptr_t>(image), show);
        if (show) {
            position(image, first + static_cast<int>(i) * pitch, 0);
            SetStockImage(image, text[i] - L'0');
        }
    }
}

int StockAttributeFrame(uint8_t id) {
    if (id >= 1 && id <= 23) {
        return (id - 1) * 2;
    }
    return id == 255 ? 50 : -1;
}

#if __has_include("shop_rows.inc")
struct StockCategory {
    const wchar_t* name;
    const wchar_t* description;
    int count;
};
struct StockProduct {
    const wchar_t* name;
    int icon, level, cost, limit;
    uint32_t item;
    unsigned rarity;
};
#include "shop_rows.inc"
#if __has_include("shop_wallet.inc")
#include "shop_wallet.inc"
#include "raid_shop_rows.inc"

struct BraveWallet {
    uint32_t points;
    uint32_t experience;
};

struct CapsuleBalance {
    uint32_t stored, maximum, count, reward, minimum_level, maximum_level;
};

struct ShopSnapshot {
    uint32_t glory, pure;
    CapsuleBalance capsule;
    std::array<uint32_t, 19> remaining;
    RaidShopSnapshot raid;
    bool present;
};
constexpr uint32_t kShopSnapshotStart = 0x7fcf0100;
constexpr uint32_t kProductUnavailable = 0x80000000;

ShopSnapshot ReadShopSnapshot(uintptr_t owner) {
    // The S1/0578 reader builds the native content-count map at state+0x58.
    // Its regular lookup takes the enclosing adventure manager.
    uintptr_t state = 0;
    if (!Read(owner + 0x2a8, state) || state < 0xa8) {
        return {};
    }
    auto* manager = reinterpret_cast<void*>(state - 0xa8);
    using ContentFn = uint32_t (__thiscall*)(void*, uint32_t);
    const auto content = reinterpret_cast<ContentFn>(Address(kGetContentCount));
    if (content(manager, kShopSnapshotStart) != 1) {
        return {};
    }
    ShopSnapshot snapshot{};
    snapshot.glory = content(manager, kShopSnapshotStart + 1);
    snapshot.pure = content(manager, kShopSnapshotStart + 2);
    snapshot.capsule = {content(manager, kShopSnapshotStart + 5), content(manager, kShopSnapshotStart + 6),
                        content(manager, kShopSnapshotStart + 7), content(manager, kShopSnapshotStart + 8),
                        content(manager, kShopSnapshotStart + 9), content(manager, kShopSnapshotStart + 10)};
    for (uint32_t index = 0; index < snapshot.remaining.size(); ++index) {
        snapshot.remaining[index] = content(manager, kShopSnapshotStart + 16 + index);
    }
    snapshot.raid.present = content(manager, kRaidSnapshot) == 1;
    if (snapshot.raid.present) {
        snapshot.raid.balance = content(manager, kRaidSnapshot + 1);
        snapshot.raid.channel = content(manager, kRaidChannelSnapshot);
        snapshot.raid.price_balances_present = content(manager, kRaidPriceSnapshot) == 1;
        snapshot.raid.weekly_earned = content(manager, kRaidPriceSnapshot + 0x30);
        snapshot.raid.weekly_limit = content(manager, kRaidPriceSnapshot + 0x31);
        snapshot.raid.trophy_used = content(manager, kRaidPriceSnapshot + 0x32);
        snapshot.raid.trophy_limit = content(manager, kRaidPriceSnapshot + 0x33);
        if (snapshot.raid.price_balances_present) {
            for (uint32_t index = 0; index < snapshot.raid.price_balances.size(); ++index) {
                snapshot.raid.price_balances[index] = content(manager, kRaidPriceSnapshot + 1 + index);
            }
        }
        for (size_t index = 0; index < snapshot.raid.available.size(); ++index) {
            snapshot.raid.available[index] = content(manager, kRaidSnapshot + 2 + static_cast<uint32_t>(index)) == 1;
        }
    }
    snapshot.present = true;
    return snapshot;
}

bool ReadBraveWallet(uintptr_t owner, BraveWallet& wallet) {
    // The native 90US renderer reads its point progress and balance at
    // 00934a4c and 00934e64. The builder verifies both accrual policies.
    uintptr_t state = 0;
    std::array<uint32_t, 2> values{};
    if (!OwnAdventureLevel(owner) || !Read(owner + 0x2a8, state) || !Read(state + 0x50, values)
        || values[0] >= kBraveAwardExp || values[1] > kBraveMaxPoints) {
        return false;
    }
    wallet = {values[1], values[0]};
    return true;
}

void SetStockTextColor(uintptr_t control, uint32_t color) {
    using ColorFn = void (__thiscall*)(void*, uint32_t);
    uintptr_t type = 0;
    if (gSelf.text_vtable && Read(control, type) && type == gSelf.text_vtable) {
        reinterpret_cast<ColorFn>(Address(kSetTextColor))(reinterpret_cast<void*>(control), color);
    }
}

uint32_t StockRarityColor(unsigned rarity) {
    // Ordinary item-name colors from the supplied CN DNF.exe (0x01d45894).
    constexpr uint32_t colors[] = {0xffffffff, 0xffedd568, 0xffff6bb3, 0xffff00ff,
                                  0xff00b4ff, 0xff6666ff, 0xff0078ff};
    return rarity < std::size(colors) ? colors[rarity] : colors[0];
}
#endif

#if __has_include("shop_wallet.inc")
using RaidIconControls = std::array<void*, kRaidIconSheetCount>;
struct RaidPriceControl {
    uintptr_t text;
    std::array<uintptr_t, std::size(kRaidMaterials)> materials;
};
#endif

struct ShopSlot {
    uintptr_t panel, hover, name, level, cost, limit;
    void* icon;
    void* currency;
#if __has_include("shop_wallet.inc")
    uintptr_t raid_materials;
    RaidIconControls raid_icons;
    std::array<RaidPriceControl, 2> raid_prices;
#endif
};
#if __has_include("shop_wallet.inc")
struct ShopDialog {
    uintptr_t panel, yes, no, message;
};
#endif
constexpr int kCrystalSlots = 10, kRaidSlots = 12;

struct ShopPage {
    uintptr_t owner, root, shelf, capsule, caption, description, scroll, help, help_panel;
    uintptr_t categories[4], effects[4];
    void* background;
    void* raid_title;
    ShopSlot slots[kRaidSlots];
    int selected, pressed, hover;
    LONG start_generation;
    bool down, help_visible;
#if __has_include("shop_wallet.inc")
    uintptr_t gauge, gauge_label, balloon;
    void* gauge_fill;
    BraveWallet shown_wallet;
    RECT fill_bounds;
    bool wallet_visible;
    ShopSnapshot snapshot;
    ShopDialog buy_dialog, capsule_dialog;
    uintptr_t confirm_name, confirm_cost, capsule_gain;
    void* confirm_icon;
    uintptr_t capsule_button, capsule_button_disabled, capsule_current, capsule_amount,
              capsule_track, capsule_balloon, capsule_percent, capsule_counter, capsule_reward;
    void* capsule_fill;
    uint32_t confirm_action, confirm_item, confirm_request, confirm_character, confirm_generation;
    uintptr_t raid_open, raid_back;
    int raid_rendered_scroll;
    LONG raid_drag_y;
    int raid_drag_position;
    bool raid_dragging, raid_scroll_ready;
    std::array<uintptr_t, 5> raid_sections;
    uintptr_t raid_shortage, raid_shortage_text, raid_shortage_narrow, raid_shortage_narrow_text;
    uintptr_t raid_shortage_gold, raid_shortage_gold_text;
    uintptr_t raid_origin, raid_weekly;
    void* raid_fate_wallet_icon;
    RaidIconControls raid_confirm_icons;
    bool raid_return;
    std::array<uintptr_t, 3> category_label;
    bool raid_mode;
#endif
};
ShopPage gShop{};
constexpr int kCapsuleCategory = 3;
constexpr int kCrystalPageIndex = 4, kRaidPageIndex = 5;

uintptr_t ActiveShopRoot(uintptr_t owner, bool raid_page) {
    uintptr_t root = 0;
    if (!owner) {
        return 0;
    }
    if (!raid_page) {
        return Read(owner + 0x288, root) ? root : 0;
    }
    // The stock Adventurer constructor finds its five content controls under
    // this parent. The sixth tab's named content is owned by the XUI tree.
    if (!Read(owner + 0x298, root) || !root) {
        return 0;
    }
    return FindControl(reinterpret_cast<void*>(root), L"90us_raid_tab_content");
}

int ActiveAdventurerTab(uintptr_t owner) {
    int tab = -1;
    return Read(owner + 0x2a0, tab) ? tab : -1;
}

int ShopScrollMaximum() {
#if __has_include("shop_wallet.inc")
    if (gShop.raid_mode) {
        const auto& page = gShop.raid_return ? kRaidReturnCategories[gShop.selected] : kRaidCategories[gShop.selected];
        return std::max(0, (page.count + 1) / 2 - kRaidSlots / 2);
    }
#endif
    return gShop.selected >= 0 && gShop.selected < kCapsuleCategory
        && kStockCategories[gShop.selected].count > kCrystalSlots ? 1 : 0;
}

#if __has_include("shop_wallet.inc")
bool RefreshShopSnapshot() {
    const auto next = ReadShopSnapshot(gShop.owner);
    const bool changed = next.present != gShop.snapshot.present || next.glory != gShop.snapshot.glory
        || next.pure != gShop.snapshot.pure || next.remaining != gShop.snapshot.remaining
        || next.capsule.stored != gShop.snapshot.capsule.stored
        || next.capsule.maximum != gShop.snapshot.capsule.maximum
        || next.raid.present != gShop.snapshot.raid.present || next.raid.balance != gShop.snapshot.raid.balance
        || next.raid.channel != gShop.snapshot.raid.channel
        || next.raid.price_balances_present != gShop.snapshot.raid.price_balances_present
        || next.raid.price_balances != gShop.snapshot.raid.price_balances
        || next.raid.weekly_earned != gShop.snapshot.raid.weekly_earned
        || next.raid.weekly_limit != gShop.snapshot.raid.weekly_limit
        || next.raid.trophy_used != gShop.snapshot.raid.trophy_used
        || next.raid.trophy_limit != gShop.snapshot.raid.trophy_limit
        || next.raid.available != gShop.snapshot.raid.available;
    if (next.present && !gShop.snapshot.present) {
        Log("CN shop wallet and quotas received from S1/0578");
    }
    gShop.snapshot = next;
    return changed;
}

void RefreshCapsulePanel() {
    const auto& balance = gShop.snapshot.capsule;
    if (!gShop.capsule_fill || !balance.maximum || balance.stored > balance.maximum) {
        return;
    }
    RECT bounds{};
    if (!ControlRect(reinterpret_cast<uintptr_t>(gShop.capsule_fill), bounds) || bounds.right <= bounds.left) {
        return;
    }
    const auto advance = static_cast<int>((static_cast<uint64_t>(bounds.right - bounds.left) * balance.stored) / balance.maximum);
    const auto hundredths = static_cast<unsigned>((static_cast<uint64_t>(balance.stored) * 10000) / balance.maximum);
    using ClipFn = void (__thiscall*)(void*, int, int, int, int);
    reinterpret_cast<ClipFn>(Address(kClipImage))(gShop.capsule_fill, 0, 0, bounds.left + advance, bounds.bottom);
    reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition))(reinterpret_cast<void*>(gShop.capsule_balloon), advance - 24, 9);
    wchar_t text[64]{};
    swprintf_s(text, L"当前累积经验值 %u / %u", balance.stored, balance.maximum);
    SetStockText(gShop.capsule_current, text);
    swprintf_s(text, L"每个成长胶囊可获得 %u EXP", balance.reward);
    SetStockText(gShop.capsule_amount, text);
    swprintf_s(text, L"%u.%02u%%", hundredths / 100, hundredths % 100);
    SetStockText(gShop.capsule_percent, text);
    swprintf_s(text, L"%u", balance.count);
    SetStockText(gShop.capsule_counter, text);
    SetStockVisible(gShop.capsule_track, true);
    SetStockVisible(gShop.capsule_current, true);
    SetStockVisible(gShop.capsule_amount, true);
    SetStockVisible(reinterpret_cast<uintptr_t>(gShop.capsule_fill), advance > 0);
    SetStockVisible(gShop.capsule_button, balance.count > 0);
    SetStockVisible(gShop.capsule_button_disabled, balance.count == 0);
    SetStockVisible(gShop.capsule_reward, balance.count > 0);
}

void RefreshBraveWallet() {
    BraveWallet wallet{};
    RECT bounds{};
    const bool visible = !gShop.raid_mode && gShop.selected == 0 && gShop.gauge && gShop.balloon
        && gShop.gauge_label && ReadBraveWallet(gShop.owner, wallet)
        && ControlRect(reinterpret_cast<uintptr_t>(gShop.gauge_fill), bounds);
    if (!visible) {
        if (gShop.wallet_visible) {
            SetStockVisible(gShop.gauge, false);
            SetStockText(gShop.caption, kStockCategories[0].name);
            gShop.wallet_visible = false;
        }
        return;
    }
    const int width = bounds.right - bounds.left;
    if (width <= 0 || bounds.bottom <= bounds.top) {
        return;
    }
    const int advance = static_cast<int>(static_cast<uint64_t>(width) * wallet.experience / kBraveAwardExp);
    if (!gShop.wallet_visible || wallet.experience != gShop.shown_wallet.experience
        || !EqualRect(&bounds, &gShop.fill_bounds)) {
        using ClipFn = void (__thiscall*)(void*, int, int, int, int);
        reinterpret_cast<ClipFn>(Address(kClipImage))(gShop.gauge_fill, 0, 0, bounds.left + advance, bounds.bottom);
        SetStockVisible(reinterpret_cast<uintptr_t>(gShop.gauge_fill), advance > 0);
        reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition))(
            reinterpret_cast<void*>(gShop.balloon), advance - 22, 9);
        const auto hundredths = static_cast<unsigned>(static_cast<uint64_t>(wallet.experience) * 10000 / kBraveAwardExp);
        wchar_t percent[16]{};
        swprintf_s(percent, L"%u.%02u%%", hundredths / 100, hundredths % 100);
        SetStockText(gShop.gauge_label, percent);
        gShop.fill_bounds = bounds;
    }
    if (!gShop.wallet_visible || wallet.points != gShop.shown_wallet.points) {
        wchar_t caption[64]{};
        swprintf_s(caption, L"%ls    %u / %u", kStockCategories[0].name, wallet.points, kBraveMaxPoints);
        SetStockText(gShop.caption, caption);
        if (gShop.wallet_visible) {
            RefreshShopShelf(reinterpret_cast<void*>(gShop.owner));
        }
    }
    if (!gShop.wallet_visible) {
        SetStockVisible(gShop.gauge, true);
    }
    gShop.wallet_visible = true;
    gShop.shown_wallet = wallet;
}
#endif

#if __has_include("shop_wallet.inc")
constexpr int kShopConfirm = -2, kShopCancel = -3, kShopFirstSlot = 4;
constexpr int kShopScrollUp = 14, kShopScrollDown = 15, kShopCapsuleUse = 16, kRaidShopToggle = 17;
constexpr int kRaidShopMain = 18, kRaidShopReturns = 19;
constexpr uint32_t kAdventurePipeMagic = 0x31564441, kAdventureState = 1, kAdventureBuy = 2, kAdventureUseCapsule = 3;
constexpr uint32_t kAdventureCollectionList = 4, kAdventureCollectionSet = 5, kAdventureCollectionRemove = 6;
constexpr uint32_t kExpeditionStart = 7, kExpeditionCancel = 8, kExpeditionClaim = 9;

struct AdventurePipeRequest {
    uint32_t magic, command, nonce, character, generation, item, quantity;
};

struct AdventurePipeReply {
    uint32_t magic, status, character, generation, level;
};

#pragma pack(push, 1)
struct ExpeditionRunWire {
    uint64_t id, started, finish;
    uint32_t reward;
    std::array<uint32_t, 4> members;
    std::array<uint8_t, 4> attributes;
};
struct ExpeditionStateWire {
    uint64_t server_time;
    uint32_t rotation, credited;
    std::array<ExpeditionRunWire, 4> runs;
};
#pragma pack(pop)
static_assert(sizeof(ExpeditionRunWire) == 48 && sizeof(ExpeditionStateWire) == 208);

struct AdventurePipeWork {
    HANDLE thread;
    AdventurePipeRequest request;
    AdventurePipeReply reply;
#if __has_include("collection_portraits.inc")
    std::array<CollectionMember, 128> members;
    std::array<std::array<uint8_t, 4>, 4> expedition_attributes;
    ExpeditionStateWire expedition;
    std::array<uint32_t, 4> expedition_party;
#endif
};

AdventurePipeWork gAdventureWork{};
static_assert(sizeof(AdventurePipeRequest) == 28 && sizeof(AdventurePipeReply) == 20);

DWORD WINAPI RunAdventureRequest(void* argument) {
    auto& work = *static_cast<AdventurePipeWork*>(argument);
    wchar_t name[96]{};
    const DWORD length = GetEnvironmentVariableW(L"USDOF_ADVENTURE_PIPE", name, _countof(name));
    if (!length || length >= _countof(name)) {
        return 0;
    }
    wchar_t path[128]{};
    swprintf_s(path, L"\\\\.\\pipe\\%ls", name);
    const HANDLE pipe = CreateFileW(path, GENERIC_READ | GENERIC_WRITE, 0, nullptr, OPEN_EXISTING, 0, nullptr);
    if (pipe == INVALID_HANDLE_VALUE) {
        return 0;
    }
    DWORD transferred = 0;
    bool sent = WriteFile(pipe, &work.request, sizeof(work.request), &transferred, nullptr)
        && transferred == sizeof(work.request);
#if __has_include("collection_portraits.inc")
    if (sent && work.request.command == kExpeditionStart) {
        sent = WriteFile(pipe, work.expedition_party.data(), sizeof(work.expedition_party), &transferred, nullptr)
            && transferred == sizeof(work.expedition_party);
    }
#endif
    if (sent) {
        const auto read_exact = [pipe](void* output, DWORD size) {
            auto* bytes = static_cast<unsigned char*>(output);
            DWORD used = 0, count = 0;
            while (used < size && ReadFile(pipe, bytes + used, size - used, &count, nullptr) && count) {
                used += count;
            }
            return used == size;
        };
        if (!read_exact(&work.reply, sizeof(work.reply))) {
            work.reply = {};
        }
#if __has_include("collection_portraits.inc")
        if (work.request.command >= kAdventureCollectionList && work.reply.magic == kAdventurePipeMagic
            && !work.reply.status && (work.reply.level > work.members.size()
                || (work.reply.character != 0 && work.reply.character != sizeof(work.expedition_attributes))
                || (work.reply.generation != 0 && work.reply.generation != sizeof(work.expedition))
                || !read_exact(work.members.data(), work.reply.level * sizeof(CollectionMember))
                || !read_exact(work.expedition_attributes.data(), work.reply.character)
                || !read_exact(&work.expedition, work.reply.generation))) {
            work.reply = {};
        }
#endif
    }
    CloseHandle(pipe);
    return 0;
}

bool QueueAdventureRequest(AdventurePipeRequest request, std::array<uint32_t, 4> party = {}) {
    if (gAdventureWork.thread) {
        return false;
    }
    gAdventureWork.request = request;
    gAdventureWork.reply = {};
#if __has_include("collection_portraits.inc")
    gAdventureWork.expedition = {};
    gAdventureWork.expedition_party = party;
#else
    (void)party;
#endif
    gAdventureWork.thread = CreateThread(nullptr, 0, RunAdventureRequest, &gAdventureWork, 0, nullptr);
    return gAdventureWork.thread != nullptr;
}

uint32_t AdventureRequestId() {
    uint32_t nonce = 0;
    if (BCryptGenRandom(nullptr, reinterpret_cast<PUCHAR>(&nonce), sizeof(nonce),
                        BCRYPT_USE_SYSTEM_PREFERRED_RNG) != 0) {
        return 0;
    }
    return nonce;
}

const ShopDialog& CurrentShopDialog() {
    return gShop.confirm_action == kAdventureUseCapsule ? gShop.capsule_dialog : gShop.buy_dialog;
}

void PollShopConfirmation() {
    if (!gAdventureWork.thread || gAdventureWork.request.command >= kAdventureCollectionList
        || WaitForSingleObject(gAdventureWork.thread, 0) != WAIT_OBJECT_0) {
        return;
    }
    CloseHandle(gAdventureWork.thread);
    gAdventureWork.thread = nullptr;
    const auto& request = gAdventureWork.request;
    const auto& reply = gAdventureWork.reply;
    const auto& dialog = CurrentShopDialog();
    if (gShop.confirm_request != request.nonce || !StockVisible(dialog.panel)) {
        return;
    }
    const bool success = reply.magic == kAdventurePipeMagic && !reply.status && reply.character && reply.generation;
    if (request.command == kAdventureState) {
        gShop.confirm_request = 0;
        bool eligible = success;
        const wchar_t* message = success ? L"购买1个" : L"购买暂不可用";
        if (gShop.confirm_action == kAdventureUseCapsule) {
            const auto& capsule = gShop.snapshot.capsule;
            eligible = success && capsule.count && reply.level >= capsule.minimum_level && reply.level <= capsule.maximum_level;
            message = eligible ? L"使用1个成长胶囊" : L"当前角色暂不可使用";
        }
        gShop.confirm_character = eligible ? reply.character : 0;
        gShop.confirm_generation = eligible ? reply.generation : 0;
        SetStockText(dialog.message, message);
        SetStockVisible(dialog.yes, eligible);
    } else if (success) {
        gShop.confirm_request = 0;
        SetStockVisible(dialog.panel, false);
        Log(request.command == kAdventureBuy ? "Adventure shop purchase confirmed through launcher"
                                             : "Adventure capsule use confirmed through launcher");
    } else {
        SetStockText(dialog.message, L"未收到成功确认，请重试或取消");
        SetStockVisible(dialog.no, true);
        SetStockVisible(dialog.yes, true);
    }
}

void ConfirmShopAction() {
    if (!gShop.confirm_character || !gShop.confirm_generation || gAdventureWork.thread) {
        return;
    }
    if (!gShop.confirm_request) {
        gShop.confirm_request = AdventureRequestId();
    }
    if (gShop.confirm_request && QueueAdventureRequest({kAdventurePipeMagic, gShop.confirm_action, gShop.confirm_request,
            gShop.confirm_character, gShop.confirm_generation, gShop.confirm_item, 1})) {
        const auto& dialog = CurrentShopDialog();
        SetStockText(dialog.message, L"等待服务器确认");
        SetStockVisible(dialog.yes, false);
        SetStockVisible(dialog.no, false);
    }
}

void BeginShopConfirmation(uint32_t action, uint32_t item = 0) {
    gShop.confirm_action = action;
    gShop.confirm_item = item;
    gShop.confirm_character = gShop.confirm_generation = 0;
    gShop.confirm_request = AdventureRequestId();
    const bool checking = gShop.confirm_request && QueueAdventureRequest(
        {kAdventurePipeMagic, kAdventureState, gShop.confirm_request, 0, 0, 0, 0});
    const auto& dialog = CurrentShopDialog();
    SetStockText(dialog.message, checking ? L"正在核对当前角色" : L"暂不可用");
    SetStockVisible(dialog.yes, false);
    SetStockVisible(dialog.no, true);
    SetStockVisible(dialog.panel, true);
}

uint32_t ShopRemaining(int category, int product) {
    int index = product;
    for (int i = 0; i < category; ++i) {
        index += kStockCategories[i].count;
    }
    return gShop.snapshot.remaining[index];
}

bool CanPreviewShopProduct(int category, int index) {
    if (!gShop.snapshot.present || category < 0 || category >= kCapsuleCategory
        || index < 0 || index >= kStockCategories[category].count) {
        return false;
    }
    const auto& product = kStockProducts[category][index];
    const auto remaining = ShopRemaining(category, index);
    BraveWallet brave{};
    if (category == 0 && !ReadBraveWallet(gShop.owner, brave)) {
        return false;
    }
    const auto balance = category == 0 ? brave.points : category == 1 ? gShop.snapshot.glory : gShop.snapshot.pure;
    return product.item && remaining && !(remaining & kProductUnavailable)
        && OwnAdventureLevel(gShop.owner) >= product.level && balance >= static_cast<unsigned>(product.cost);
}

#include "raid_shop_controls.inc"

void OpenShopConfirmation(int slot) {
    const auto category = gShop.selected;
    const int top = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition))(reinterpret_cast<void*>(gShop.scroll));
    const int product_index = top * 2 + slot;
    if (gShop.raid_mode) {
        OpenRaidShopConfirmation(product_index);
        return;
    }
    if (!gShop.buy_dialog.panel || !CanPreviewShopProduct(category, product_index)) {
        return;
    }
    const auto& product = kStockProducts[category][product_index];
    wchar_t cost[48]{};
    swprintf_s(cost, L"%d %ls", product.cost, kStockCategories[category].name);
    SetStockText(gShop.confirm_name, product.name);
    SetStockTextColor(gShop.confirm_name, StockRarityColor(product.rarity));
    SetStockText(gShop.confirm_cost, cost);
    SetStockImage(gShop.confirm_icon, product.icon);
    BeginShopConfirmation(kAdventureBuy, product.item);
    SetStockVisible(reinterpret_cast<uintptr_t>(gShop.confirm_icon), true);
    ShowRaidIcon(gShop.raid_confirm_icons, {-1, 0});
}

void OpenCapsuleConfirmation() {
    const auto& capsule = gShop.snapshot.capsule;
    if (!gShop.capsule_dialog.panel || !capsule.count) {
        return;
    }
    wchar_t experience[20]{};
    swprintf_s(experience, L"%u", capsule.reward);
    SetStockText(gShop.capsule_gain, experience);
    BeginShopConfirmation(kAdventureUseCapsule);
}

int ShopScrollHit(const POINT& cursor) {
    if ((gShop.raid_mode && !gShop.raid_scroll_ready) || !ShopScrollMaximum()) {
        return -1;
    }
    uintptr_t up_button = 0, down_button = 0;
    if (Read(gShop.scroll + 0x388, up_button) && Contains(up_button, cursor)) {
        return kShopScrollUp;
    }
    return Read(gShop.scroll + 0x390, down_button) && Contains(down_button, cursor)
        ? kShopScrollDown : -1;
}
#endif

bool RefreshShopShelf(void* window) {
    const auto owner = reinterpret_cast<uintptr_t>(window);
    if (gShop.start_generation != gStartMapGeneration || !gShop.root || owner != gShop.owner
        || ActiveShopRoot(owner, gShop.raid_mode) != gShop.root) {
        return false;
    }
#if __has_include("shop_wallet.inc")
    RefreshShopSnapshot();
    SetStockVisible(gShop.raid_open, false);
    SetStockVisible(gShop.raid_back, false);
    if (gShop.raid_mode) {
        RefreshRaidShelf();
        return true;
    }
#endif
    const auto visible = gShop.selected != kCapsuleCategory;
    if (!visible) {
#if __has_include("shop_wallet.inc")
        RefreshCapsulePanel();
#endif
        return true;
    }
    const auto& category = kStockCategories[gShop.selected];
    const int maximum = ShopScrollMaximum();
    if (!ApplyScrollRange(gShop.scroll, maximum)) {
        return true;
    }
    int top = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition))(reinterpret_cast<void*>(gShop.scroll));
    top = std::clamp(top, 0, maximum) * 2;
#if __has_include("shop_wallet.inc")
    BraveWallet wallet{};
    const bool have_brave = gShop.selected == 0 && ReadBraveWallet(owner, wallet);
    const bool have_points = have_brave || (gShop.selected != 0 && gShop.snapshot.present);
    const auto balance = gShop.selected == 0 ? wallet.points
        : gShop.selected == 1 ? gShop.snapshot.glory : gShop.snapshot.pure;
    const int adventure_level = OwnAdventureLevel(owner);
    int snapshot_start = 0;
    for (int i = 0; i < gShop.selected; ++i) {
        snapshot_start += kStockCategories[i].count;
    }
    if (gShop.selected != 0) {
        wchar_t header[64]{};
        if (gShop.snapshot.present) {
            swprintf_s(header, L"%ls    %u", category.name, balance);
        }
        SetStockText(gShop.caption, gShop.snapshot.present ? header : category.name);
    }
#endif
    for (int slot_index = 0; slot_index < kCrystalSlots; ++slot_index) {
        const auto& slot = gShop.slots[slot_index];
        const int product_index = top + slot_index;
        SetStockVisible(slot.panel, product_index < category.count);
        SetStockVisible(slot.hover, false);
        if (product_index >= category.count) {
            continue;
        }
#if __has_include("shop_wallet.inc")
        RestoreCrystalSlot(slot);
#endif
        const auto& product = kStockProducts[gShop.selected][product_index];
        wchar_t level[24]{}, cost[24]{}, limit[32]{};
        swprintf_s(level, L"Lv.%d", product.level);
        swprintf_s(cost, L"%d", product.cost);
        if (product.limit > 0) {
            swprintf_s(limit, L"限购 %d 个", product.limit);
        }
#if __has_include("shop_wallet.inc")
        if (gShop.snapshot.present) {
            const auto state = gShop.snapshot.remaining[snapshot_start + product_index];
            const auto remaining = std::min(state & ~kProductUnavailable, static_cast<uint32_t>(product.limit));
            swprintf_s(limit, state & kProductUnavailable ? L"剩余 %u  暂不可购" : L"剩余 %u 个", remaining);
        }
#endif
        SetStockText(slot.name, product.name);
        SetStockText(slot.level, level);
        SetStockText(slot.cost, cost);
        SetStockText(slot.limit, limit);
#if __has_include("shop_wallet.inc")
        SetStockTextColor(slot.name, StockRarityColor(product.rarity));
        SetStockTextColor(slot.level, adventure_level > 0 && adventure_level < product.level ? 0xff3232ffu : 0xffffffffu);
        SetStockTextColor(slot.cost, have_points && balance < static_cast<unsigned>(product.cost) ? 0xff3232ffu : 0xffffffffu);
#endif
        SetStockImage(slot.icon, product.icon);
        SetStockVisible(reinterpret_cast<uintptr_t>(slot.currency), true);
        SetStockImage(slot.currency, gShop.selected + 1);
    }
    gShop.hover = -1;
    char message[64]{};
    sprintf_s(message, "Original shop category %d showing products %d-%d", gShop.selected,
              top + 1, std::min(top + kCrystalSlots, category.count));
    Log(message);
    return true;
}

void SelectStockCategory(int selected) {
    if (gShop.selected == selected) {
        return;
    }
    gShop.selected = selected;
#if __has_include("shop_wallet.inc")
    gShop.raid_return = false;
    SetStockVisible(gShop.gauge, false);
    gShop.wallet_visible = false;
#endif
    for (int i = 0; i < static_cast<int>(std::size(gShop.effects)); ++i) {
        SetStockVisible(gShop.effects[i], i == selected);
    }
    const bool capsule = selected == kCapsuleCategory;
    SetStockVisible(gShop.shelf, !capsule);
    SetStockVisible(gShop.capsule, capsule);
#if __has_include("shop_wallet.inc")
    if (gShop.raid_mode) {
        SetStockImage(gShop.background, 1 + selected);
        if (ApplyScrollRange(gShop.scroll, ShopScrollMaximum())) {
            reinterpret_cast<SetScrollFn>(Address(kSetScrollPosition))(reinterpret_cast<void*>(gShop.scroll), 0, false);
        }
        RefreshShopShelf(reinterpret_cast<void*>(gShop.owner));
        return;
    }
#endif
    if (capsule) {
#if __has_include("shop_wallet.inc")
        RefreshCapsulePanel();
#endif
        return;
    }
    SetStockText(gShop.caption, kStockCategories[selected].name);
    SetStockText(gShop.description, kStockCategories[selected].description);
    SetStockImage(gShop.background, selected + 1);
#if __has_include("shop_wallet.inc")
    RefreshBraveWallet();
#endif
    reinterpret_cast<SetScrollFn>(Address(kSetScrollPosition))(reinterpret_cast<void*>(gShop.scroll), 0, false);
    RefreshShopShelf(reinterpret_cast<void*>(gShop.owner));
}

void BindStockShop(void* window) {
    const auto owner = reinterpret_cast<uintptr_t>(window);
    const bool raid_page = ActiveAdventurerTab(owner) == kRaidPageIndex;
    const uintptr_t root = ActiveShopRoot(owner, raid_page);
    if (!root) {
        return;
    }
    const LONG generation = gStartMapGeneration;
    if (gShop.owner == owner && gShop.root == root && gShop.start_generation == generation) {
#if __has_include("shop_wallet.inc")
        if (RefreshShopSnapshot()) {
            RefreshShopShelf(window);
        }
#endif
        return;
    }
    gShop = {};
    ShopPage page{};
    auto* controls = reinterpret_cast<void*>(root);
    page.shelf = FindControl(controls, L"shop_right_panel");
    page.capsule = FindControl(controls, L"shop_capsule_panel");
    page.caption = FindControl(controls, L"category_name");
    page.description = FindControl(controls, L"category_explain");
    page.background = FindImage(controls, L"shop_category_bg");
    page.raid_title = raid_page ? FindImage(controls, L"90us_raid_page_title") : nullptr;
    page.help = FindControl(controls, L"shop_help");
    page.help_panel = FindControl(controls, L"shop_help_panel");
    page.scroll = FindControl(controls, kShopScrollId);
#if __has_include("shop_wallet.inc")
    page.raid_open = FindControl(controls, L"90us_raid_shop_open");
    page.raid_back = FindControl(controls, L"90us_raid_shop_back");
    if (raid_page) {
        for (size_t i = 0; i < page.raid_sections.size(); ++i) {
            wchar_t id[40]{};
            swprintf_s(id, L"90us_raid_sections_%zu", i);
            page.raid_sections[i] = FindControl(controls, id);
        }
        page.raid_shortage = FindControl(controls, L"90us_raid_shortage_tooltip");
        page.raid_shortage_text = FindControl(controls, L"90us_raid_shortage_text");
        page.raid_shortage_narrow = FindControl(controls, L"90us_raid_shortage_narrow");
        page.raid_shortage_narrow_text = FindControl(controls, L"90us_raid_shortage_narrow_text");
        page.raid_weekly = FindControl(controls, L"90us_raid_fate_weekly");
        page.raid_fate_wallet_icon = FindImage(controls, L"90us_raid_fate_wallet_icon");
        page.raid_shortage_gold = FindControl(controls, L"90us_raid_shortage_gold");
        page.raid_shortage_gold_text = FindControl(controls, L"90us_raid_shortage_gold_text");
        page.raid_origin = FindControl(controls, L"bg_shop");
    }
    page.raid_mode = raid_page;
    page.raid_confirm_icons = BindRaidIcons(controls, L"90us_raid_confirm_icon");
    page.gauge = FindControl(controls, L"category_gauge_bg");
    page.balloon = FindControl(controls, L"shop_category_gauge_balloon");
    page.gauge_label = FindControl(controls, L"shop_category_gauge_text");
    page.gauge_fill = FindImage(controls, L"cn2018_shop_gauge_fill");
    page.buy_dialog = {FindControl(controls, L"cn2018_shop_confirm"),
                       FindControl(controls, L"cn2018_shop_confirm_btn_buy"),
                       FindControl(controls, L"cn2018_shop_confirm_btn_cancel"),
                       FindControl(controls, L"cn2018_shop_confirm_item_count")};
    page.confirm_name = FindControl(controls, L"cn2018_shop_confirm_item_name");
    page.confirm_cost = FindControl(controls, L"cn2018_shop_confirm_need_item");
    page.confirm_icon = FindImage(controls, L"cn2018_shop_confirm_icon");
    if (!page.buy_dialog.yes || !page.buy_dialog.no || !page.confirm_name || !page.buy_dialog.message
        || !page.confirm_cost || !page.confirm_icon) {
        page.buy_dialog = {};
    }
    page.capsule_dialog = {FindControl(controls, L"cn2018_capsule_confirm"),
                           FindControl(controls, L"cn2018_capsule_confirm_btn_ok"),
                           FindControl(controls, L"cn2018_capsule_confirm_btn_cancel"),
                           FindControl(controls, L"cn2018_capsule_confirm_lv_exp_text")};
    page.capsule_gain = FindControl(controls, L"cn2018_capsule_confirm_gain_exp");
    page.capsule_button = FindControl(controls, L"capsule_btn");
    page.capsule_button_disabled = FindControl(controls, L"cn2018_capsule_button_disabled");
    page.capsule_current = FindControl(controls, L"capsule_curr_exp");
    page.capsule_amount = FindControl(controls, L"capsule_get_exp");
    page.capsule_track = FindControl(controls, L"capsule_gauge_bg");
    page.capsule_balloon = FindControl(controls, L"shop_capsule_gauge_balloon");
    page.capsule_percent = FindControl(controls, L"shop_capsule_gauge_text");
    page.capsule_counter = FindControl(controls, L"cn2018_capsule_count");
    page.capsule_reward = FindControl(controls, L"cn2018_capsule_reward");
    page.capsule_fill = FindImage(controls, L"cn2018_capsule_fill");
    if (!page.capsule_dialog.yes || !page.capsule_dialog.no || !page.capsule_dialog.message
        || !page.capsule_gain || !page.capsule_balloon || !page.capsule_button) {
        page.capsule_dialog = {};
        page.capsule_fill = nullptr;
    }
#endif
    // The raid page owns its own wallet labels and product icons.
    // Decorative controls from the crystal shop can be absent on this page.
    const bool crystal_controls_missing = !raid_page && (!page.capsule || !page.background
        || !SetStockText(page.caption, kStockCategories[0].name)
        || !SetStockText(page.description, kStockCategories[0].description));
    if (!page.shelf || !page.scroll || !gSelf.text_vtable || crystal_controls_missing) {
        Log("Original shop panel handles are unavailable");
        return;
    }
    for (int i = 0; i < kCapsuleCategory; ++i) {
        wchar_t id[48]{};
        swprintf_s(id, L"shop_category_%d", i);
        page.categories[i] = FindControl(controls, id);
#if __has_include("shop_wallet.inc")
        swprintf_s(id, L"shop_category_%d_text", i);
        page.category_label[i] = FindControl(controls, id);
#endif
        swprintf_s(id, L"shop_category_%d_effect", i);
        page.effects[i] = FindControl(controls, id);
    }
    page.categories[kCapsuleCategory] = FindControl(controls, L"shop_category_capsule");
    page.effects[kCapsuleCategory] = FindControl(controls, L"shop_category_capsule_eff");
    const int slot_count = raid_page ? kRaidSlots : kCrystalSlots;
    for (int i = 0; i < slot_count; ++i) {
        auto& slot = page.slots[i];
        wchar_t id[48]{};
        swprintf_s(id, L"shop_item_slot_%02d", i);
        slot.panel = FindControl(controls, id);
        swprintf_s(id, L"shop_item_slot_%02d_over", i);
        slot.hover = FindControl(controls, id);
        swprintf_s(id, L"shop_item_slot_%02d_item_name", i);
        slot.name = FindControl(controls, id);
        swprintf_s(id, L"shop_item_slot_%02d_lv", i);
        slot.level = FindControl(controls, id);
        swprintf_s(id, L"shop_item_slot_%02d_cost", i);
        slot.cost = FindControl(controls, id);
        swprintf_s(id, L"shop_item_slot_%02d_limit_cnt", i);
        slot.limit = FindControl(controls, id);
        swprintf_s(id, L"shop_item_slot_%02d_render_icon", i);
        slot.icon = FindImage(controls, id);
        swprintf_s(id, L"shop_item_slot_%02d_cost_icon", i);
        slot.currency = FindImage(controls, id);
#if __has_include("shop_wallet.inc")
        swprintf_s(id, L"90us_raid_slot_%02d_materials", i);
        slot.raid_materials = FindControl(controls, id);
        swprintf_s(id, L"90us_raid_slot_%02d_icon", i);
        slot.raid_icons = BindRaidIcons(controls, id);
        for (size_t price = 0; price < slot.raid_prices.size(); ++price) {
            swprintf_s(id, L"90us_raid_slot_%02d_price_%zu", i, price);
            slot.raid_prices[price].text = FindControl(controls, id);
            if (raid_page) {
                for (size_t k = 0; k < std::size(kRaidMaterials); ++k) {
                    swprintf_s(id, L"90us_raid_slot_%02d_price_%zu_material_%u", i, price, kRaidMaterials[k]);
                    slot.raid_prices[price].materials[k] = FindControl(controls, id);
                }
            }
        }
#endif
        if (!slot.panel || !slot.name || (!raid_page
            && (!slot.icon || !slot.currency || !slot.level || !slot.cost || !slot.limit))) {
            Log("Original shop item handles are unavailable");
            return;
        }
    }
    if (raid_page) {
        for (size_t i = 0; i < page.category_label.size(); ++i) {
            SetStockText(page.category_label[i], kRaidStyleTitles[i]);
        }
        SetStockVisible(page.categories[kCapsuleCategory], false);
        Log("Independent Adventure Group raid tab bound");
    }
    page.owner = owner;
    page.root = root;
    page.start_generation = generation;
    page.selected = page.pressed = page.hover = -1;
    gShop = page;
#if __has_include("shop_wallet.inc")
    SetStockVisible(gShop.buy_dialog.panel, false);
    SetStockVisible(gShop.capsule_dialog.panel, false);
    using ScrollStepsFn = void (__thiscall*)(void*, int, int);
    if (!raid_page) {
        reinterpret_cast<ScrollStepsFn>(Address(kSetShopScrollSteps))(reinterpret_cast<void*>(gShop.scroll), 1, 1);
    }
    RefreshShopSnapshot();
#endif
    SelectStockCategory(0);
}

#if __has_include("shop_wallet.inc")
bool UpdateRaidScrollDrag(const POINT& cursor, bool active, bool down) {
    if (!active || !gShop.raid_mode || !gShop.raid_scroll_ready || ShopScrollMaximum() == 0) {
        gShop.raid_dragging = false;
        return false;
    }
    auto* scroller = reinterpret_cast<void*>(gShop.scroll);
    const auto get_position = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition));
    if (down && !gShop.down && Contains(gShop.scroll, cursor) && ShopScrollHit(cursor) < 0) {
        gShop.raid_dragging = true;
        gShop.raid_drag_y = cursor.y;
        gShop.raid_drag_position = get_position(scroller);
    }
    if (!gShop.raid_dragging) {
        return false;
    }

    // This track's rendered thumb travels 20 client pixels for each shelf step.
    const LONG distance = cursor.y - gShop.raid_drag_y;
    const LONG steps = (distance + (distance < 0 ? -10 : 10)) / 20;
    const int position = std::clamp(gShop.raid_drag_position + static_cast<int>(steps), 0, ShopScrollMaximum());
    if (position != get_position(scroller)) {
        reinterpret_cast<SetScrollFn>(Address(kSetScrollPosition))(scroller, position, false);
        RefreshRaidShelf();
    }
    HideRaidHoverTooltips();
    gShop.raid_dragging = down;
    gShop.pressed = -1;
    gShop.down = down;
    return true;
}
#endif

void HandleShopPointer(const POINT& cursor, bool on_client, bool down) {
    const auto owner = FindOpenOwnAdventureWindow();
    if (gShop.owner && gShop.owner != owner) {
        gShop = {};
    }
    if (!owner) return;
    const int tab = ActiveAdventurerTab(owner);
    if ((tab == kRaidPageIndex || tab == kCrystalPageIndex)
        && (gShop.start_generation != gStartMapGeneration || gShop.owner != owner
            || gShop.raid_mode != (tab == kRaidPageIndex))) {
        // A control lookup can run before the native tab has mounted its children.
        static ULONGLONG retry_at = 0;
        const auto now = GetTickCount64();
        if (now >= retry_at) {
            retry_at = now + 150;
            BindStockShop(reinterpret_cast<void*>(owner));
        }
    }
    if (gShop.start_generation != gStartMapGeneration || !gShop.owner) {
        return;
    }
    const bool page_open = StockPageActive(gShop.owner, gShop.raid_mode ? kRaidPageIndex : kCrystalPageIndex);
    const bool active = on_client && page_open;
    int category = -1, hover = -1;
#if __has_include("shop_wallet.inc")
    if (page_open && gShop.raid_mode && !gShop.raid_scroll_ready
        && ApplyScrollRange(gShop.scroll, ShopScrollMaximum())) {
        RefreshRaidShelf();
    }
    PollShopConfirmation();
    const auto& dialog = CurrentShopDialog();
    const bool confirmation = dialog.panel && StockVisible(dialog.panel);
    if (confirmation && !page_open) {
        gShop.confirm_request = 0;
        gShop.pressed = -1;
        SetStockVisible(dialog.panel, false);
    }
    if (gShop.raid_mode && confirmation) {
        HideRaidHoverTooltips();
    }
    if (!confirmation && UpdateRaidScrollDrag(cursor, active, down)) {
        return;
    }
    if (confirmation && active) {
        gShop.raid_dragging = false;
        int hit = -1;
        if (StockVisible(dialog.no) && Contains(dialog.no, cursor)) {
            hit = kShopCancel;
        } else if (StockVisible(dialog.yes) && Contains(dialog.yes, cursor)) {
            hit = kShopConfirm;
        }
        if (down != gShop.down) {
            if (down) {
                gShop.pressed = hit;
            } else {
                if (hit == gShop.pressed && hit == kShopConfirm) {
                    ConfirmShopAction();
                } else if (hit == gShop.pressed && hit == kShopCancel) {
                    gShop.confirm_request = 0;
                    SetStockVisible(dialog.panel, false);
                }
                gShop.pressed = -1;
            }
            gShop.down = down;
        }
        return;
    }
#endif
    if (active) {
#if __has_include("shop_wallet.inc")
        if (gShop.raid_mode && gShop.scroll) {
            const int scroll = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition))(reinterpret_cast<void*>(gShop.scroll));
            if (scroll != gShop.raid_rendered_scroll) {
                RefreshRaidShelf();
            }
        }
        if (!gShop.raid_mode && gShop.selected == 0) {
            RefreshBraveWallet();
        }
#endif
        for (int i = 0; i < static_cast<int>(std::size(gShop.categories)); ++i) {
            if (StockVisible(gShop.categories[i]) && Contains(gShop.categories[i], cursor)) {
                category = i;
                break;
            }
        }
        if (gShop.selected != kCapsuleCategory) {
            const int slot_count = gShop.raid_mode ? kRaidSlots : kCrystalSlots;
            for (int i = 0; i < slot_count; ++i) {
                const auto& slot = gShop.slots[i];
                if (StockVisible(slot.panel) && Contains(slot.panel, cursor)) {
                    hover = i;
                    break;
                }
            }
        }
    }
    if (gShop.hover != hover) {
        if (gShop.hover >= 0) {
            SetStockVisible(gShop.slots[gShop.hover].hover, false);
        }
        if (hover >= 0) {
            SetStockVisible(gShop.slots[hover].hover, true);
        }
        gShop.hover = hover;
    }
    const bool help = active && Contains(gShop.help, cursor);
#if __has_include("shop_wallet.inc")
    if (gShop.raid_mode) {
        UpdateRaidShortageTooltip(help ? -1 : hover, cursor);
    }
#endif
    if (gShop.help_visible != help) {
        SetStockVisible(gShop.help_panel, help);
        gShop.help_visible = help;
    }
    if (down != gShop.down) {
        int hit = category;
#if __has_include("shop_wallet.inc")
        if (hit < 0 && hover >= 0) {
            hit = kShopFirstSlot + hover;
        }
        if (active && hit < 0) {
            if (gShop.raid_mode && (hit = RaidTabHit(cursor)) >= 0) {
                // The drawn tab widths also define the hit regions.
            } else if (gShop.selected == kCapsuleCategory && StockVisible(gShop.capsule_button)
                && Contains(gShop.capsule_button, cursor)) {
                hit = kShopCapsuleUse;
            } else {
                hit = ShopScrollHit(cursor);
            }
        }
#endif
        if (down) {
            gShop.pressed = hit;
        } else {
            if (hit >= 0 && hit == gShop.pressed) {
#if __has_include("shop_wallet.inc")
                if (hit == kRaidShopMain || hit == kRaidShopReturns) {
                    SelectRaidTab(hit == kRaidShopReturns);
                } else if (hit == kShopCapsuleUse) {
                    OpenCapsuleConfirmation();
                } else if (hit == kShopScrollUp || hit == kShopScrollDown) {
                    auto* scroll = reinterpret_cast<void*>(gShop.scroll);
                    const int maximum = ShopScrollMaximum();
                    int position = hit == kShopScrollDown ? maximum : 0;
                    if (gShop.raid_mode) {
                        const int prior = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition))(scroll);
                        position = std::clamp(prior + (hit == kShopScrollDown ? 1 : -1), 0, maximum);
                    }
                    reinterpret_cast<SetScrollFn>(Address(kSetScrollPosition))(scroll, position, false);
                    RefreshShopShelf(reinterpret_cast<void*>(gShop.owner));
                } else if (hit >= kShopFirstSlot) {
                    OpenShopConfirmation(hit - kShopFirstSlot);
                } else
#endif
                {
                    SelectStockCategory(hit);
                }
            }
            gShop.pressed = -1;
        }
        gShop.down = down;
    }
}
#endif

#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
struct RepresentativeSlot {
    uintptr_t panel, name, rank, select, cover;
};

struct CollectionDetail {
    uintptr_t panel, name, job, realm;
    void* portrait;
    void* grade;
    std::array<void*, 3> attributes;
};

struct RepresentativePage {
    uintptr_t owner, root, background, dialog, title, current_name, current_rank, order_rank, order_name,
              pages, page_text, apply, remove, close, help, help_panel;
    void* portrait;
    CollectionDetail detail;
    std::array<uintptr_t, kCollectionVisibleRows * 5> cards;
    std::array<RepresentativeSlot, 4> slots;
    std::array<const CollectionMember*, 128> candidates;
    size_t candidate_count, page;
    int group, column, pressed;
    uint32_t selected, registered;
    uint32_t hovered_character;
    uint64_t next_refresh;
    bool loaded, sort_name, down, help_visible;
};
RepresentativePage gRepresentative{};

void BindRepresentativePage(uintptr_t owner, uintptr_t root) {
    if (gRepresentative.owner == owner && gRepresentative.root == root) {
        return;
    }
    gRepresentative = {};
    auto& page = gRepresentative;
    page.owner = owner;
    page.root = root;
    auto* controls = reinterpret_cast<void*>(root);
    page.dialog = FindControl(controls, L"cn2018_representative_dialog");
    if (!page.dialog) {
        return;
    }
    const auto read = [controls](const wchar_t* id) {
        return FindControl(controls, id);
    };
    page.title = read(L"cn2018_rep_ex_char_total");
    page.current_name = read(L"cn2018_rep_select_ex_lv_char_name");
    page.current_rank = read(L"cn2018_rep_select_ex_lv_server_name");
    page.order_rank = read(L"cn2018_rep_btn_order_by_ex_lv");
    page.order_name = read(L"cn2018_rep_btn_order_by_char_name");
    page.pages = read(L"cn2018_rep_ex_list_pageBtn");
    page.page_text = read(L"cn2018_rep_page_text");
    page.apply = read(L"cn2018_rep_btn_set");
    page.remove = read(L"cn2018_rep_btn_remove");
    page.close = read(L"cn2018_rep_btn_close");
    page.help = read(L"collection_tooltip");
    page.background = read(L"bg_collection");
    page.help_panel = read(L"collection_help_panel");
    page.portrait = FindImage(controls, L"cn2018_rep_select_ex_job_img");
    page.detail.panel = read(L"col_detail_view");
    page.detail.name = read(L"col_detail_view_char_name");
    page.detail.job = read(L"col_detail_view_char_job");
    page.detail.realm = read(L"col_detail_view_server_name");
    page.detail.portrait = FindImage(controls, L"col_detail_view_illust");
    page.detail.grade = FindImage(controls, L"col_detail_view_ex_grade_icon");
    for (int index = 0; index < static_cast<int>(page.detail.attributes.size()); ++index) {
        wchar_t id[36]{};
        swprintf_s(id, L"col_detail_view_element%d", index);
        page.detail.attributes[index] = FindImage(controls, id);
    }
    for (int index = 0; index < static_cast<int>(page.cards.size()); ++index) {
        wchar_t id[24]{};
        swprintf_s(id, L"col_slot_%d%d", index / 5, index % 5);
        page.cards[index] = read(id);
    }
    for (int index = 0; index < static_cast<int>(page.slots.size()); ++index) {
        wchar_t id[56]{};
        auto& slot = page.slots[index];
        swprintf_s(id, L"cn2018_rep_ex_char_slot_%d", index);
        slot.panel = read(id);
        swprintf_s(id, L"cn2018_rep_ex_lv_slot_%d_char_name", index);
        slot.name = read(id);
        swprintf_s(id, L"cn2018_rep_ex_lv_slot_%d_server_name", index);
        slot.rank = read(id);
        swprintf_s(id, L"cn2018_rep_ex_lv_slot_%d_select_btn", index);
        slot.select = read(id);
        swprintf_s(id, L"cn2018_rep_ex_lv_slot_%d_cover", index);
        slot.cover = read(id);
    }
    SetStockVisible(read(L"cn2018_rep_select_ex_job_text"), false);
    SetStockVisible(read(L"cn2018_rep_select_ex_lv_icon_top"), false);
}

int CollectionCardRow(uintptr_t owner, int card) {
    uintptr_t scroll = 0;
    if (card < 0 || !Read(owner + 0xc84, scroll) || !scroll) {
        return -1;
    }
    const int row = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition))(reinterpret_cast<void*>(scroll)) + card / 5;
    return row >= 0 && row < static_cast<int>(std::size(kCollectionKeys)) ? row : -1;
}

int DetailPortraitFrame(const CollectionMember& member) {
    // CN 00E5E700 provides the AdvIllustCard indices. Ghostblade was appended
    // at 60 in the supplied atlas. Frame 59 is the common question mark.
    constexpr int first_frame[]{0, 4, 8, 12, 16, 20, 24, 28, 32, 37, 38, 39, 43, 47, 51, 55};
    if (member.job == 0 && member.branch == 5) {
        return 60;
    }
    if (member.job == 9 || member.job == 10) {
        return first_frame[member.job];
    }
    return first_frame[member.job] + static_cast<int>(member.branch) - 1;
}

void ShowCollectionDetail(RepresentativePage& page, HWND target, int card) {
    const int row = CollectionCardRow(page.owner, card);
    const int column = card < 0 ? 0 : card % 5;
    const auto* member = row < 0 ? nullptr : CollectionRepresentative(kCollectionKeys[row][column]);
    const auto& detail = page.detail;
    if (!member) {
        if (page.hovered_character) {
            SetStockVisible(detail.panel, false);
            page.hovered_character = 0;
        }
        return;
    }
    if (page.hovered_character == member->character || !detail.panel || !detail.portrait) {
        return;
    }
    RECT viewport{}, panel{}, root{}, cell{};
    if (!StockCanvasRect(target, viewport) || !ControlRect(detail.panel, panel)
        || !ControlRect(page.background, root) || !ControlRect(page.cards[card], cell)) {
        return;
    }
    const int width = panel.right - panel.left;
    const int x = root.right + width + 2 <= viewport.right ? root.right + 2
        : root.left >= width + 2 ? root.left - width - 2
        : cell.left < viewport.right / 2 ? viewport.right - width : 0;
    reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition))(reinterpret_cast<void*>(detail.panel), x - root.left, 78);
    SetStockImage(detail.portrait, DetailPortraitFrame(*member));
    SetStockText(detail.name, member->name);
    SetStockText(detail.job, kCollectionJobs[row][column]);
    SetStockText(detail.realm, L"卡恩");
    SetStockImage(detail.grade, CollectionGrade(*member));
    for (size_t index = 0; index < detail.attributes.size(); ++index) {
        const int frame = StockAttributeFrame(member->attributes[index]);
        SetStockVisible(reinterpret_cast<uintptr_t>(detail.attributes[index]), frame >= 0);
        if (frame >= 0) {
            SetStockImage(detail.attributes[index], frame);
        }
    }
    page.hovered_character = member->character;
    SetStockVisible(detail.panel, true);
    Log("Original collection detail shown");
}

void RenderRepresentativePage() {
    auto& page = gRepresentative;
    const int key = kCollectionKeys[page.group][page.column];
    const auto* current = CollectionRepresentative(key);
    page.registered = current ? current->character : 0;
    if (page.portrait) {
        SetStockImage(page.portrait, kCollectionPortraits[page.group][page.column] - (current != nullptr));
    }
    wchar_t text[48]{};
    SetStockText(page.current_name, current ? current->name : L"未设置代表角色");
    if (current) {
        swprintf_s(text, L"熟练度 Lv.%u", current->expertise);
    }
    SetStockText(page.current_rank, text);
    page.candidate_count = 0;
    for (size_t index = 0; index < gCollectionMemberCount; ++index) {
        const auto& member = gCollectionMembers[index];
        if (member.job * 8 + member.branch == static_cast<uint32_t>(key)) {
            page.candidates[page.candidate_count++] = &member;
        }
    }
    if (page.sort_name) {
        std::stable_sort(page.candidates.begin(), page.candidates.begin() + page.candidate_count,
                         [](const CollectionMember* a, const CollectionMember* b) {
                             return wcscmp(a->name, b->name) < 0;
                         });
    }
    const auto pages = std::max<size_t>(1, (page.candidate_count + page.slots.size() - 1) / page.slots.size());
    page.page = std::min(page.page, pages - 1);
    const auto top = page.page * page.slots.size();
    for (size_t index = 0; index < page.slots.size(); ++index) {
        const auto& slot = page.slots[index];
        const auto offset = top + index;
        SetStockVisible(slot.panel, offset < page.candidate_count);
        if (offset >= page.candidate_count) {
            continue;
        }
        const auto& member = *page.candidates[offset];
        SetStockText(slot.name, member.name);
        swprintf_s(text, L"熟练度 Lv.%u", member.expertise);
        SetStockText(slot.rank, text);
        SetStockVisible(slot.select, member.character != page.registered);
        SetStockVisible(slot.cover, member.character == page.selected);
    }
    swprintf_s(text, L"%zu / %zu", page.page + 1, pages);
    SetStockText(page.page_text, text);
    SetStockVisible(page.page_text, pages > 1);
    SetStockVisible(page.pages, pages > 1);
    swprintf_s(text, L"可设置角色 %zu 个", page.candidate_count);
    SetStockText(page.title, page.loaded ? text : L"正在读取角色");
    SetStockVisible(page.apply, page.selected && page.selected != page.registered);
    SetStockVisible(page.remove, page.registered != 0);
}

bool QueueCollectionRequest(uint32_t action, uint32_t character = 0) {
    const auto nonce = AdventureRequestId();
    return nonce && QueueAdventureRequest({kAdventurePipeMagic, action, nonce, 0, 0, character, 0});
}

#if __has_include("expedition_rows.inc")
void UpdateExpeditionAttributes(const std::array<std::array<uint8_t, 4>, 4>& attributes);
#endif
#if __has_include("expedition_runtime.inc")
void UpdateExpeditionStatus(const AdventurePipeWork& work, bool success);
#endif
void UpdateBestCollection();

void PollRepresentatives() {
    auto& work = gAdventureWork;
    auto& page = gRepresentative;
    if (!work.thread || work.request.command < kAdventureCollectionList
        || WaitForSingleObject(work.thread, 0) != WAIT_OBJECT_0) {
        return;
    }
    CloseHandle(work.thread);
    work.thread = nullptr;
    page.loaded = true;
    if (work.reply.magic != kAdventurePipeMagic || work.reply.status) {
#if __has_include("expedition_runtime.inc")
        UpdateExpeditionStatus(work, false);
#endif
        if (StockVisible(page.dialog)) {
            RenderRepresentativePage();
            SetStockText(page.title, L"操作未完成，请稍后重试");
        }
        return;
    }
    const auto end = work.members.begin() + std::min<size_t>(work.reply.level, work.members.size());
    const auto next = std::copy_if(work.members.begin(), end, gCollectionMembers.begin(), [](const CollectionMember& member) {
        const int key = member.job * 8 + member.branch;
        return std::any_of(std::begin(kCollectionKeys), std::end(kCollectionKeys), [key](const auto& row) {
            return std::find(std::begin(row), std::end(row), key) != std::end(row);
        });
    });
    gCollectionMemberCount = next - gCollectionMembers.begin();
#if __has_include("expedition_rows.inc")
    if (work.reply.character == sizeof(work.expedition_attributes)) {
        UpdateExpeditionAttributes(work.expedition_attributes);
    }
#endif
#if __has_include("expedition_runtime.inc")
    UpdateExpeditionStatus(work, work.reply.generation == sizeof(work.expedition));
#endif
    UpdateBestCollection();
    if (page.owner && page.root) {
        SetStockVisible(page.detail.panel, false);
        page.hovered_character = 0;
        RefreshCollection(reinterpret_cast<void*>(page.owner), 0x278, 0xc84, gSelf.text_vtable);
        if (StockVisible(page.dialog)) {
            RenderRepresentativePage();
        }
    }
}

void UpdateBestCollection() {
    uintptr_t experience = 0;
    if (!gSelf.root || !Read(gSelf.owner + 0x50, experience) || experience != gSelf.experience) {
        return;
    }
    auto* portrait = FindImage(gSelf.root, L"bc_img");
    auto* grade = FindImage(gSelf.root, L"bc_expert_honor_level");
    const auto job = FindControl(gSelf.root, L"bc_grow_name");
    const auto end = gCollectionMembers.begin() + gCollectionMemberCount;
    const auto best = std::max_element(gCollectionMembers.begin(), end,
        [](const CollectionMember& left, const CollectionMember& right) {
            if (left.registered != right.registered) {
                return left.registered < right.registered;
            }
            if (left.expertise_exp != right.expertise_exp) {
                return left.expertise_exp < right.expertise_exp;
            }
            return left.character > right.character;
        });
    if (best == end || !best->registered) {
        SetStockImage(portrait, 114);
        SetStockText(job, L"");
        SetStockVisible(reinterpret_cast<uintptr_t>(grade), false);
        return;
    }
    const int key = best->job * 8 + best->branch;
    for (size_t row = 0; row < std::size(kCollectionKeys); ++row) {
        const auto first = std::begin(kCollectionKeys[row]);
        const auto last = std::end(kCollectionKeys[row]);
        const auto found = std::find(first, last, key);
        if (found == last) {
            continue;
        }
        const auto column = found - first;
        SetStockVisible(FindControl(gSelf.root, L"imgNone"), false);
        SetStockVisible(FindControl(gSelf.root, L"imgContentExpertBest"), false);
        SetStockImage(portrait, kCollectionPortraits[row][column] - 1);
        SetStockText(job, kCollectionJobs[row][column]);
        SetStockImage(grade, CollectionGrade(*best));
        SetStockVisible(reinterpret_cast<uintptr_t>(grade), true);
        Log("Original highest expertise controls updated");
        return;
    }
}

#if __has_include("collection_movies.inc")
#include "collection_movies.inc"
static_assert(std::size(kCollectionMovies) == std::size(kCollectionKeys));

bool CollectionMovieUnlocked(int group) {
    if (group < 0 || group >= static_cast<int>(std::size(kCollectionMovies)) || !kCollectionMovies[group]) {
        return false;
    }
    const auto& keys = kCollectionKeys[group];
    return std::all_of(std::begin(keys), std::end(keys), [](int key) {
        return key < 0 || CollectionRepresentative(key) != nullptr;
    });
}

template <size_t N>
bool Matches(uintptr_t address, const std::array<uint8_t, N>& expected);

constexpr uintptr_t kMovieStringConstructor = 0x00471490;
constexpr uintptr_t kMovieArgumentsConstructor = 0x019a68f0;
uintptr_t gMovieStringConstructor = 0;
uintptr_t gMovieArgumentsConstructor = 0;

// The native movie constructor owns a by-value string with the client's
// allocator. Construct it on the argument stack using the same native ABI.
__declspec(naked) void InitializeMovieArguments(void*, const wchar_t*) {
    __asm {
        mov edx, [esp + 8]
        push esi
        mov esi, [esp + 8]
        sub esp, 0x20
        mov ecx, esp
        push edx
        call dword ptr [gMovieStringConstructor]
        mov ecx, esi
        call dword ptr [gMovieArgumentsConstructor]
        pop esi
        ret
    }
}

bool PlayCollectionMovie(int group) {
    if (!CollectionMovieUnlocked(group)) {
        return false;
    }
    wchar_t movie[MAX_PATH]{};
    if (swprintf_s(movie, L"Video\\Adventurer\\%s", kCollectionMovies[group]) < 0) {
        return false;
    }
    const auto attributes = GetFileAttributesW(movie);
    if (attributes == INVALID_FILE_ATTRIBUTES || (attributes & FILE_ATTRIBUTE_DIRECTORY)) {
        Log("Original collection movie path is missing");
        return false;
    }
    constexpr uintptr_t window_manager = 0x04189ac0;
    constexpr uintptr_t open_window = 0x0278b220;
    constexpr uintptr_t movie_defaults = 0x019a5db0;
    constexpr uintptr_t destroy_arguments = 0x0090a220;
    constexpr int movie_window_id = 0x26a;
    uintptr_t manager = 0;
    if (!Matches(kMovieStringConstructor, std::array<uint8_t, 10>{
            0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0x98, 0x42, 0x34, 0x03})
        || !Matches(kMovieArgumentsConstructor, std::array<uint8_t, 10>{
            0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0xe6, 0x04, 0x35, 0x03})
        || !Matches(0x019a6a44, std::array<uint8_t, 3>{0xc2, 0x20, 0x00})
        || !Matches(open_window, std::array<uint8_t, 10>{
            0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0x48, 0xbd, 0x3e, 0x03})
        || !Matches(movie_defaults, std::array<uint8_t, 8>{0x55, 0x8b, 0xec, 0x51, 0x56, 0x8b, 0xf1, 0x8d})
        || !Matches(destroy_arguments, std::array<uint8_t, 7>{0x56, 0x8b, 0xf1, 0x8b, 0x46, 0x48, 0x57})
        || !Read(Address(window_manager), manager) || !manager) {
        return false;
    }
    gMovieStringConstructor = Address(kMovieStringConstructor);
    gMovieArgumentsConstructor = Address(kMovieArgumentsConstructor);
    alignas(4) std::array<uint8_t, 0x5c> arguments{};
    InitializeMovieArguments(arguments.data(), movie);
    reinterpret_cast<CollectionFn>(Address(movie_defaults))(arguments.data());
    arguments[0x20] = 0;
    const uint32_t play_once = 1;
    std::memcpy(arguments.data() + 0x24, &play_once, sizeof(play_once));
    using OpenMovieWindow = void* (__thiscall*)(void*, int, const void*, int);
    const auto opened = reinterpret_cast<OpenMovieWindow>(Address(open_window))(
        reinterpret_cast<void*>(manager), movie_window_id, arguments.data(), 0);
    reinterpret_cast<CollectionFn>(Address(destroy_arguments))(arguments.data());
    return opened != nullptr;
}
#endif

void HandleRepresentativePointer(HWND target, const POINT& cursor, bool on_client, bool down) {
    auto& page = gRepresentative;
    uintptr_t root = 0;
    const auto owner = gTraits.owner;
    if (!owner || FindOpenOwnAdventureWindow() != owner || !Read(owner + 0x278, root) || !root) {
        return;
    }
    BindRepresentativePage(owner, root);
    PollRepresentatives();
    const bool active = page.dialog && StockPageActive(owner, 2);
    const auto now = GetTickCount64();
    if ((active || StockPageActive(owner, 3) || StockPageActive(owner, 0))
        && !gAdventureWork.thread && now >= page.next_refresh) {
        if (QueueCollectionRequest(kAdventureCollectionList)) {
            page.next_refresh = now + 60000;
        } else {
            page.loaded = true;
            page.next_refresh = now + 2000;
        }
    }
    const bool dialog = StockVisible(page.dialog);
    const bool help = active && on_client && !dialog && Contains(page.help, cursor);
    if (help != page.help_visible) {
        SetStockVisible(page.help_panel, help);
        page.help_visible = help;
    }
    int hovered = -1;
    if (active && on_client && !dialog && !help) {
        for (int index = 0; index < static_cast<int>(page.cards.size()); ++index) {
            if (Contains(page.cards[index], cursor) && StockVisible(page.cards[index])) {
                hovered = index;
                break;
            }
        }
    }
    ShowCollectionDetail(page, target, hovered);
    if (!active) {
        page.down = false;
        return;
    }
    if (down == page.down) {
        return;
    }
    page.down = down;
    constexpr int close = 1, set = 2, remove = 3, by_rank = 4, by_name = 5, prev = 6, next = 7, slot = 10, card = 20;
#if __has_include("collection_movies.inc")
    constexpr int movie = card + kCollectionVisibleRows * 5;
#endif
    int hit = 0;
    if (on_client && dialog) {
        if (Contains(page.close, cursor)) {
            hit = close;
        } else if (StockVisible(page.apply) && Contains(page.apply, cursor)) {
            hit = set;
        } else if (StockVisible(page.remove) && Contains(page.remove, cursor)) {
            hit = remove;
        } else if (Contains(page.order_rank, cursor)) {
            hit = by_rank;
        } else if (Contains(page.order_name, cursor)) {
            hit = by_name;
        } else if (StockVisible(page.pages) && Contains(page.pages, cursor)) {
            RECT bounds{};
            if (ControlRect(page.pages, bounds)) {
                hit = cursor.x < (bounds.left + bounds.right) / 2 ? prev : next;
            }
        } else {
            for (int index = 0; index < static_cast<int>(page.slots.size()); ++index) {
                const auto& option = page.slots[index];
                if (StockVisible(option.panel) && Contains(option.panel, cursor)) {
                    hit = slot + index;
                    break;
                }
            }
        }
    } else if (hovered >= 0) {
        hit = card + hovered;
#if __has_include("collection_movies.inc")
    } else if (on_client && !help) {
        for (int row = 0; row < kCollectionVisibleRows; ++row) {
            const int group = CollectionCardRow(owner, row * 5);
            wchar_t id[24]{};
            swprintf_s(id, L"col_job_%d0", row);
            const auto icon = FindControl(reinterpret_cast<void*>(root), id);
            if (CollectionMovieUnlocked(group) && StockVisible(icon) && Contains(icon, cursor)) {
                hit = movie + group;
                break;
            }
        }
#endif
    }
    if (down) {
        page.pressed = hit;
        return;
    }
    if (!hit || hit != page.pressed) {
        return;
    }
#if __has_include("collection_movies.inc")
    if (hit >= movie) {
        Log(PlayCollectionMovie(hit - movie) ? "Original collection movie opened"
                                            : "Original collection movie unavailable");
        return;
    }
#endif
    if (hit >= card) {
        const int group = CollectionCardRow(owner, hit - card);
        const int column = (hit - card) % 5;
        if (group >= 0 && kCollectionKeys[group][column] >= 0) {
            page.group = group;
            page.column = column;
            page.page = page.selected = 0;
            RenderRepresentativePage();
            SetStockVisible(page.dialog, true);
        }
    } else if (hit == close) {
        SetStockVisible(page.dialog, false);
    } else if (hit == set || hit == remove) {
        if (QueueCollectionRequest(hit == set ? kAdventureCollectionSet : kAdventureCollectionRemove,
                                   hit == set ? page.selected : page.registered)) {
            SetStockVisible(page.apply, false);
            SetStockVisible(page.remove, false);
        }
    } else {
        if (hit >= slot) {
            const auto index = page.page * page.slots.size() + hit - slot;
            if (index < page.candidate_count) {
                page.selected = page.candidates[index]->character;
            }
        } else if (hit == by_rank || hit == by_name) {
            page.sort_name = hit == by_name;
            page.page = 0;
        } else if (hit == prev && page.page) {
            --page.page;
        } else if (hit == next && (page.page + 1) * page.slots.size() < page.candidate_count) {
            ++page.page;
        }
        RenderRepresentativePage();
    }
}
#endif

#if __has_include("expedition_rows.inc")
struct StockArea {
    const wchar_t* name;
    int level, enabled, disabled, header;
};
#include "expedition_rows.inc"

struct ExpeditionCard {
    uintptr_t panel, selection, hover, lock;
    void* image;
};
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
struct ExpeditionMemberCard {
    uintptr_t panel, name, action, active_background, inactive_background, number;
    void* face;
    void* grade;
    std::array<void*, 3> attributes;
};

struct ExpeditionRoster {
    uintptr_t open_button, panel, close, auto_party, no_members, pagination;
    std::array<uintptr_t, 4> sort;
    std::array<ExpeditionMemberCard, 4> candidates, party_slots;
    std::array<const CollectionMember*, 128> available;
    std::array<std::array<uint32_t, 4>, 4> drafts;
    size_t count, page;
    uint8_t filter;
    bool sort_name;
};
#endif
struct ExpeditionPage {
    uintptr_t owner, root, background, caption, level_text, help, help_panel;
    uintptr_t duration_combo;
#if __has_include("expedition_runtime.inc")
    uintptr_t start, cancel, claim, wait, time_remaining, reward_text;
    uintptr_t start_popup, start_confirm, start_result, start_name, start_ok, start_no, start_close;
    uintptr_t cancel_popup, cancel_edit, cancel_ok, cancel_no;
    uintptr_t claim_popup, claim_close, claim_label, claim_cancel_label, claim_value;
    StockDigits reward_digits, claim_digits;
    uint64_t next_render, cancel_run;
    uint32_t request;
    bool cancel_ready;
#endif
    void* header;
    std::array<void*, 4> attributes;
    ExpeditionCard cards[std::size(kStockAreas)];
    int selected, hovered, pressed, account_level;
    bool down, help_visible;
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
    ExpeditionRoster roster;
#endif
};
ExpeditionPage gExpedition{};
std::array<std::array<uint8_t, 4>, 4> gExpeditionAttributes{};
static_assert(std::size(kStockAreas) == gExpeditionAttributes.size());

#if __has_include("expedition_runtime.inc")
#include "expedition_runtime.inc"
ExpeditionStateWire gExpeditionState{};
uint64_t gExpeditionStatusTicks = 0;

const ExpeditionRunWire& SelectedExpeditionRun() {
    return gExpeditionState.runs[gExpedition.selected];
}

bool ExpeditionMemberReserved(uint32_t character) {
    return character && std::any_of(gExpeditionState.runs.begin(), gExpeditionState.runs.end(),
        [character](const ExpeditionRunWire& run) {
            return run.id && std::find(run.members.begin(), run.members.end(), character) != run.members.end();
        });
}

const std::array<uint8_t, 4>& SelectedExpeditionAttributes() {
    const auto& run = SelectedExpeditionRun();
    return run.id ? run.attributes : gExpeditionAttributes[gExpedition.selected];
}
#endif

constexpr uintptr_t kAddExpeditionTime = 0x02ce0290;
constexpr uintptr_t kSelectExpeditionTime = 0x02cdf850;
constexpr std::array<uint8_t, 8> kAddExpeditionTimeCode{0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0x98, 0x80};
constexpr std::array<uint8_t, 9> kSelectExpeditionTimeCode{0x55, 0x8b, 0xec, 0x53, 0x56, 0x8b, 0xf1, 0x8b, 0x8e};

bool BindExpeditionDuration(uintptr_t combo) {
    auto add_code = kAddExpeditionTimeCode;
    auto select_code = kSelectExpeditionTimeCode;
    if (!combo || !Read(Address(kAddExpeditionTime), add_code) || !Read(Address(kSelectExpeditionTime), select_code)
        || add_code != kAddExpeditionTimeCode || select_code != kSelectExpeditionTimeCode) {
        return false;
    }
    using AddItem = int (__thiscall*)(void*, const wchar_t*, int, const wchar_t*, uint32_t, uint32_t,
                                     uint32_t, uint32_t, uintptr_t, uintptr_t, int);
    const auto add_item = reinterpret_cast<AddItem>(Address(kAddExpeditionTime));
    auto* control = reinterpret_cast<void*>(combo);
    constexpr const wchar_t* labels[] = {L"6", L"12", L"18", L"24"};
    for (int index = 0; index < static_cast<int>(std::size(labels)); ++index) {
        if (add_item(control, labels[index], (index + 1) * 6, nullptr, 0xff93c5dd, 0xffb8ffff,
                     0xffb8ffff, 0xff8c8c8c, 0, 0, 1) < 0) {
            Log("Original expedition time option is unavailable");
            return false;
        }
    }
    reinterpret_cast<SetIndexFn>(Address(kSelectExpeditionTime))(control, 24);
    Log("Original expedition time options bound: 6, 12, 18, 24 hours");
    return true;
}

void SetExpeditionDurationEnabled() {
    const auto& page = gExpedition;
    bool enabled = page.account_level >= kStockAreas[page.selected].level;
#if __has_include("expedition_runtime.inc")
    enabled = enabled && SelectedExpeditionRun().id == 0 && !page.request;
#endif
    SetStockEnabled(page.duration_combo, enabled);
}

#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
ExpeditionMemberCard BindExpeditionMember(void* parent, const wchar_t* pattern, int index, const wchar_t* action) {
    wchar_t id[32]{};
    swprintf_s(id, pattern, index);
    ExpeditionMemberCard row{};
    row.panel = FindControl(parent, id);
    if (!row.panel) {
        return row;
    }
    auto* controls = reinterpret_cast<void*>(row.panel);
    row.name = FindControl(controls, L"txtSlotName");
    row.action = FindControl(controls, action);
    row.active_background = FindControl(controls, L"imgBgEnable");
    row.inactive_background = FindControl(controls, L"imgBgDisable");
    row.number = FindControl(controls, L"imgNum");
    row.face = FindImage(controls, L"imgSlotFace");
    row.grade = FindImage(controls, L"imgSlotIcon");
    for (int attribute = 0; attribute < static_cast<int>(row.attributes.size()); ++attribute) {
        swprintf_s(id, L"imgAttribute%02d", attribute);
        row.attributes[attribute] = FindImage(controls, id);
    }
    return row;
}

void BindExpeditionRoster(ExpeditionRoster& roster, void* root) {
    auto* party = reinterpret_cast<void*>(FindControl(root, L"controlParty"));
    roster.panel = FindControl(root, L"controlMemberSelect");
    if (!party || !roster.panel) {
        return;
    }
    auto* picker = reinterpret_cast<void*>(roster.panel);
    roster.open_button = FindControl(party, L"btnList");
    roster.close = FindControl(picker, L"btnClose");
    roster.auto_party = FindControl(picker, L"btnAutoParty");
    roster.no_members = FindControl(picker, L"imgNoMember");
    roster.pagination = FindControl(picker, L"pageButtonCandidate");
    roster.sort = {FindControl(picker, L"btnSortGrade00"), FindControl(picker, L"btnSortGrade01"),
                   FindControl(picker, L"btnSortName00"), FindControl(picker, L"btnSortName01")};
    for (int index = 0; index < 4; ++index) {
        roster.candidates[index] = BindExpeditionMember(picker, L"controlCandidate%02d", index, L"btnSelect");
        roster.party_slots[index] = BindExpeditionMember(party, L"controlMember%02d", index, L"cn2018_btnCancel");
    }
}

bool MatchesExpeditionAttribute(const CollectionMember& member, uint8_t attribute) {
    if (!attribute) {
        return false;
    }
    return std::any_of(std::begin(member.attributes), std::end(member.attributes), [attribute](uint8_t id) {
        return attribute == 255 ? id >= 20 && id <= 23 : attribute == id;
    });
}

unsigned ExpeditionCoverage(const CollectionMember& member) {
    unsigned mask = 0;
#if __has_include("expedition_runtime.inc")
    const auto& requirements = SelectedExpeditionAttributes();
#else
    const auto& requirements = gExpeditionAttributes[gExpedition.selected];
#endif
    for (size_t index = 0; index < requirements.size(); ++index) {
        if (MatchesExpeditionAttribute(member, requirements[index])) {
            mask |= 1u << index;
        }
    }
    return mask;
}

void RenderExpeditionMember(const ExpeditionMemberCard& card, const CollectionMember* member, bool can_select) {
    SetStockVisible(card.active_background, member != nullptr);
    SetStockVisible(card.inactive_background, member == nullptr);
    SetStockVisible(card.number, member == nullptr);
    SetStockVisible(card.action, member && can_select);
    SetStockVisible(reinterpret_cast<uintptr_t>(card.grade), member != nullptr);
    if (member) {
        SetStockImage(card.grade, 6 + CollectionGrade(*member));
        const int key = member->job * 8 + member->branch;
        for (size_t row = 0; row < std::size(kCollectionKeys); ++row) {
            const auto first = std::begin(kCollectionKeys[row]);
            const auto last = std::end(kCollectionKeys[row]);
            const auto found = std::find(first, last, key);
            if (found != last) {
                SetStockImage(card.face, kCollectionPortraits[row][found - first] - 1);
                break;
            }
        }
        SetStockText(card.name, member->name);
    } else {
        SetStockImage(card.face, 114);
        SetStockText(card.name, L"");
    }
    for (size_t index = 0; index < card.attributes.size(); ++index) {
        const int frame = member ? StockAttributeFrame(member->attributes[index]) : -1;
        SetStockVisible(reinterpret_cast<uintptr_t>(card.attributes[index]), frame >= 0);
        if (frame >= 0) {
            SetStockImage(card.attributes[index], frame);
        }
    }
}

void RenderExpeditionRoster() {
    auto& roster = gExpedition.roster;
    auto& draft = roster.drafts[gExpedition.selected];
#if __has_include("expedition_runtime.inc")
    const auto& run = SelectedExpeditionRun();
    const bool deployed = run.id != 0;
    const auto& party = deployed ? run.members : draft;
#else
    constexpr bool deployed = false;
    const auto& party = draft;
#endif
    roster.count = 0;
    for (size_t index = 0; index < gCollectionMemberCount; ++index) {
        const auto& member = gCollectionMembers[index];
        if (member.registered && ExpeditionCoverage(member)
#if __has_include("expedition_runtime.inc")
            && !ExpeditionMemberReserved(member.character)
#endif
            && (!roster.filter || MatchesExpeditionAttribute(member, roster.filter))) {
            roster.available[roster.count++] = &member;
        }
    }
    std::stable_sort(roster.available.begin(), roster.available.begin() + roster.count,
        [&roster](const CollectionMember* a, const CollectionMember* b) {
            if (!roster.sort_name && a->expertise_exp != b->expertise_exp) {
                return a->expertise_exp > b->expertise_exp;
            }
            return wcscmp(a->name, b->name) < 0;
        });
    const size_t pages = std::max<size_t>(1, (roster.count + 3) / 4);
    roster.page = std::min(roster.page, pages - 1);
    SetStockVisible(roster.no_members, roster.count == 0);
    SetStockVisible(roster.pagination, pages > 1);
    SetStockVisible(roster.sort[0], roster.sort_name);
    SetStockVisible(roster.sort[1], !roster.sort_name);
    SetStockVisible(roster.sort[2], !roster.sort_name);
    SetStockVisible(roster.sort[3], roster.sort_name);
    const bool has_room = std::find(draft.begin(), draft.end(), 0u) != draft.end();
    SetStockEnabled(roster.open_button, !deployed && gExpedition.account_level >= kStockAreas[gExpedition.selected].level
        && gExpeditionAttributes[gExpedition.selected][0] != 0);
    for (size_t index = 0; index < draft.size(); ++index) {
        const size_t candidate = roster.page * 4 + index;
        const auto* member = candidate < roster.count ? roster.available[candidate] : nullptr;
        SetStockVisible(roster.candidates[index].panel, member != nullptr);
        RenderExpeditionMember(roster.candidates[index], member,
            member && has_room && std::find(draft.begin(), draft.end(), member->character) == draft.end());
        const auto end = gCollectionMembers.begin() + gCollectionMemberCount;
        const auto selected = std::find_if(gCollectionMembers.begin(), end, [&](const CollectionMember& row) {
            return row.character == party[index] && (deployed || (row.registered && ExpeditionCoverage(row)
#if __has_include("expedition_runtime.inc")
                && !ExpeditionMemberReserved(row.character)
#endif
            ));
        });
        if (!deployed && selected == end) {
            draft[index] = 0;
        }
        RenderExpeditionMember(roster.party_slots[index], selected == end ? nullptr : &*selected, !deployed);
    }
}

void AutoExpeditionParty() {
    auto& draft = gExpedition.roster.drafts[gExpedition.selected];
    draft = {};
    struct Candidate { uint32_t character; unsigned attributes; };
    std::array<Candidate, 128> registered{};
    size_t count = 0;
    unsigned required = 0;
#if __has_include("expedition_runtime.inc")
    const auto& requirements = SelectedExpeditionAttributes();
#else
    const auto& requirements = gExpeditionAttributes[gExpedition.selected];
#endif
    for (size_t i = 0; i < requirements.size(); ++i) {
        if (requirements[i]) required |= 1u << i;
    }
    for (size_t index = 0; index < gCollectionMemberCount; ++index) {
        const auto& member = gCollectionMembers[index];
        const auto matches = ExpeditionCoverage(member);
        if (member.registered && matches
#if __has_include("expedition_runtime.inc")
            && !ExpeditionMemberReserved(member.character)
#endif
        ) {
            if (matches == required) {
                draft.front() = member.character;
                return;
            }
            registered[count++] = {member.character, matches};
        }
    }
    const auto end = registered.begin() + count;
    std::stable_sort(registered.begin(), end, [](const Candidate& a, const Candidate& b) {
        return std::bitset<4>(a.attributes).count() > std::bitset<4>(b.attributes).count();
    });
    unsigned covered = 0;
    size_t size = 0;
    for (size_t i = 0; i < requirements.size(); ++i) {
        const auto attribute = 1u << i;
        if ((required & attribute) && !(covered & attribute)) {
            const auto chosen = std::find_if(registered.begin(), end, [attribute](const Candidate& candidate) {
                return candidate.attributes & attribute;
            });
            if (chosen != end) {
                draft[size++] = chosen->character;
                covered |= chosen->attributes;
            }
        }
    }
}

int ExpeditionRosterHit(const POINT& cursor) {
#if __has_include("expedition_runtime.inc")
    if (SelectedExpeditionRun().id || gExpedition.request) return -1;
#endif
    const auto& roster = gExpedition.roster;
    if (StockVisible(roster.panel)) {
        if (Contains(roster.close, cursor)) return 10;
        if (Contains(roster.auto_party, cursor)) return 11;
        for (int index = 0; index < static_cast<int>(roster.sort.size()); ++index) {
            if (StockVisible(roster.sort[index]) && Contains(roster.sort[index], cursor)) return index < 2 ? 12 : 13;
        }
        RECT bounds{};
        if (StockVisible(roster.pagination) && ControlRect(roster.pagination, bounds) && PtInRect(&bounds, cursor)) {
            return cursor.x < (bounds.left + bounds.right) / 2 ? 14 : 15;
        }
        for (int index = 0; index < 4; ++index) {
            const auto& slot = roster.candidates[index];
            if (StockVisible(slot.panel) && StockVisible(slot.action) && Contains(slot.action, cursor)) return 20 + index;
        }
    }
    if (gExpedition.account_level < kStockAreas[gExpedition.selected].level
        || !gExpeditionAttributes[gExpedition.selected][0]) {
        return -1;
    }
    if (Contains(roster.open_button, cursor)) return 40;
    for (int index = 0; index < 4; ++index) {
        const auto& slot = roster.party_slots[index];
        if (StockVisible(slot.action) && Contains(slot.action, cursor)) return 30 + index;
        auto image = reinterpret_cast<uintptr_t>(gExpedition.attributes[index]);
        if (StockVisible(image) && Contains(image, cursor)) return 41 + index;
    }
    return -1;
}

void ActivateExpeditionRoster(HWND target, int hit) {
    auto& roster = gExpedition.roster;
    auto& draft = roster.drafts[gExpedition.selected];
    if (hit == 10) {
        SetStockVisible(roster.panel, false);
        return;
    }
    if (hit == 11) {
        AutoExpeditionParty();
        SetStockVisible(roster.panel, false);
    }
    if (hit == 12 || hit == 13) {
        roster.sort_name = hit == 13;
        roster.page = 0;
    }
    if (hit == 14 && roster.page) --roster.page;
    if (hit == 15 && (roster.page + 1) * 4 < roster.count) ++roster.page;
    if (hit >= 20 && hit < 24) {
        const size_t index = roster.page * 4 + hit - 20;
        const auto open = std::find(draft.begin(), draft.end(), 0u);
        if (index < roster.count && open != draft.end()) {
            *open = roster.available[index]->character;
        }
    }
    if (hit >= 30 && hit < 34) draft[hit - 30] = 0;
    if (hit >= 40 && hit < 45) {
        roster.filter = hit == 40 ? 0 : gExpeditionAttributes[gExpedition.selected][hit - 41];
        roster.page = 0;
        RECT viewport{}, panel{}, origin{};
        if (ControlRect(gExpedition.background, origin) && ControlRect(roster.panel, panel)
            && StockCanvasRect(target, viewport)) {
            const int y = std::min(511L, viewport.bottom - origin.top - (panel.bottom - panel.top) - 5);
            reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition))(
                reinterpret_cast<void*>(roster.panel), 209, std::max(y, 0));
        }
        SetStockVisible(roster.panel, true);
    }
    RenderExpeditionRoster();
}
#endif

void RenderExpeditionAttributes() {
    auto& page = gExpedition;
#if __has_include("expedition_runtime.inc")
    const auto& attributes = SelectedExpeditionAttributes();
#else
    const auto& attributes = gExpeditionAttributes[page.selected];
#endif
    for (size_t index = 0; index < page.attributes.size(); ++index) {
        const int frame = StockAttributeFrame(attributes[index]);
        SetStockVisible(reinterpret_cast<uintptr_t>(page.attributes[index]), frame >= 0);
        if (frame >= 0) {
            SetStockImage(page.attributes[index], frame);
        }
    }
}

#if __has_include("expedition_runtime.inc")
uint64_t ExpeditionServerTime() {
    return gExpeditionState.server_time + (GetTickCount64() - gExpeditionStatusTicks) / 1000;
}

int SelectedExpeditionHours() {
    int hours = 0;
    if (gExpedition.duration_combo && Read(gExpedition.duration_combo + 0x3a4, hours)
        && hours >= 6 && hours <= 24 && hours % 6 == 0) {
        return hours;
    }
    return 0;
}

unsigned PreviewExpeditionGlory(int hours) {
    if (!hours) return 0;
    const auto& draft = gExpedition.roster.drafts[gExpedition.selected];
    unsigned coverage = 0, count = 0;
    for (size_t i = 0; i < gCollectionMemberCount; ++i) {
        const auto& member = gCollectionMembers[i];
        if (member.registered && !ExpeditionMemberReserved(member.character)
            && std::find(draft.begin(), draft.end(), member.character) != draft.end()) {
            coverage |= ExpeditionCoverage(member);
            ++count;
        }
    }
    return kStockExpeditionGlory[gExpedition.selected][hours / 6 - 1][count][std::bitset<4>(coverage).count()];
}

constexpr uintptr_t kExpeditionEditVtable = 0x03caf144;
constexpr uintptr_t kReadExpeditionEdit = 0x02cb5db0, kClearExpeditionEdit = 0x02cb5cf0;
constexpr uintptr_t kFocusExpeditionEdit = 0x02cb5d60;
constexpr uintptr_t kPollExpeditionEdit = 0x02cb8920;
constexpr uintptr_t kSetInputOwner = 0x02c98ec0, kRestoreInputOwner = 0x02c98ee0, kInputOwnerId = 0x0412bc28;
constexpr wchar_t kStockCancelPhrase[] = L"取消远征";

bool IsExpeditionEdit(uintptr_t edit) {
    uintptr_t table = 0, get = 0, clear = 0, focus = 0;
    uint32_t id = 0;
    return Read(edit, table) && table == Address(kExpeditionEditVtable)
        && Read(edit + 0xd8, id) && id
        && Read(table + 0xe0, get) && get == Address(kReadExpeditionEdit)
        && Read(table + 0xe4, clear) && clear == Address(kClearExpeditionEdit)
        && Read(table + 0xec, focus) && focus == Address(kFocusExpeditionEdit);
}

bool ExpeditionCancelTextMatches() {
    using ReadEdit = const wchar_t* (__thiscall*)(void*);
    const auto* text = reinterpret_cast<ReadEdit>(Address(kReadExpeditionEdit))(
        reinterpret_cast<void*>(gExpedition.cancel_edit));
    wchar_t value[std::size(kStockCancelPhrase)]{};
    return Read(reinterpret_cast<uintptr_t>(text), value)
        && std::equal(std::begin(value), std::end(value), std::begin(kStockCancelPhrase));
}

void FocusExpeditionEdit(bool focused) {
    using SelectInput = void (__thiscall*)(void*);
    const auto edit = gExpedition.cancel_edit;
    auto* control = reinterpret_cast<void*>(edit);
    uint32_t id = 0, current = 0;
    if (!Read(edit + 0xd8, id) || !id || !Read(Address(kInputOwnerId), current)) return;
    if (focused && id != current) {
        reinterpret_cast<SelectInput>(Address(kSetInputOwner))(control);
    } else if (!focused && id == current) {
        reinterpret_cast<SelectInput>(Address(kRestoreInputOwner))(control);
    }
    reinterpret_cast<SetVisibleFn>(Address(kFocusExpeditionEdit))(control, focused);
}

void CloseExpeditionCancel() {
    if (gExpedition.cancel_run) FocusExpeditionEdit(false);
    SetStockVisible(gExpedition.cancel_popup, false);
    gExpedition.cancel_run = 0;
    gExpedition.cancel_ready = false;
}

void PollExpeditionCancel(HWND target) {
    if (!gExpedition.cancel_run || GetForegroundWindow() != target
        || !StockPageActive(gExpedition.owner, 3)) {
        return;
    }
    uint32_t id = 0, current = 0;
    const auto edit = gExpedition.cancel_edit;
    if (Read(edit + 0xd8, id) && id && Read(Address(kInputOwnerId), current) && id == current) {
        using PollEdit = int (__thiscall*)(void*);
        // A popup mounted in a tab is drawn by the parent, but the old tab
        // controller does not dispatch the new edit control's text polling.
        reinterpret_cast<PollEdit>(Address(kPollExpeditionEdit))(reinterpret_cast<void*>(edit));
    }
}

void ShowExpeditionReward(const StockDigits& digits, uintptr_t label, uint32_t amount) {
    if (digits.capacity) {
        DrawStockDigits(digits, amount, 35, 24, 14);
    } else if (label) {
        wchar_t number[12]{};
        swprintf_s(number, L"%u", amount);
        SetStockText(label, number);
#if __has_include("shop_wallet.inc")
        SetStockTextColor(label, 0xff62add0u);
#endif
    }
}

void RenderExpeditionLifecycle() {
    auto& page = gExpedition;
    const auto& run = SelectedExpeditionRun();
    const auto now = ExpeditionServerTime();
    const bool pending = page.request != 0;
    const auto remaining = run.id && run.finish > now ? run.finish - now : 0;
    const bool can_claim = run.id && !remaining;
    const int hours = SelectedExpeditionHours();
    const auto reward = run.id ? run.reward : PreviewExpeditionGlory(hours);
    if (run.id && run.finish > run.started && page.duration_combo) {
        const auto duration = static_cast<int>((run.finish - run.started) / 3600);
        if (duration != hours && duration >= 6 && duration <= 24 && duration % 6 == 0) {
            reinterpret_cast<SetIndexFn>(Address(kSelectExpeditionTime))(reinterpret_cast<void*>(page.duration_combo), duration);
        }
    }
    ShowExpeditionReward(page.reward_digits, page.reward_text, reward);
    if (remaining) {
        wchar_t text[48]{};
        swprintf_s(text, L"%02u:%02u:%02u", static_cast<unsigned>(remaining / 3600),
                   static_cast<unsigned>(remaining / 60 % 60), static_cast<unsigned>(remaining % 60));
        SetStockText(page.time_remaining, text);
    }
    SetStockVisible(page.time_remaining, remaining != 0);
    SetStockVisible(page.start, run.id == 0);
    SetStockVisible(page.cancel, remaining && page.cancel_popup && page.cancel_edit);
    SetStockEnabled(page.cancel, !pending);
    SetStockVisible(page.wait, remaining && !StockVisible(page.cancel));
    if (page.cancel_run && !pending && (!remaining || page.cancel_run != run.id)) {
        CloseExpeditionCancel();
    }
    SetStockVisible(page.claim, can_claim);
    SetStockEnabled(page.claim, can_claim && !pending);
    SetStockEnabled(page.start, !pending && gExpeditionState.rotation && page.start_popup && reward > 0
        && page.account_level >= kStockAreas[page.selected].level);
    SetExpeditionDurationEnabled();
    page.next_render = GetTickCount64() + 500;
}

void ShowExpeditionPopup(uintptr_t popup) {
    RECT client{}, origin{}, bounds{};
    if (StockCanvasRect(GetActiveWindow(), client) && ControlRect(gExpedition.background, origin)
        && ControlRect(popup, bounds)) {
        const auto x = (client.right - (bounds.right - bounds.left)) / 2 - origin.left;
        const auto y = (client.bottom - (bounds.bottom - bounds.top)) / 2 - origin.top;
        reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition))(reinterpret_cast<void*>(popup), x, y);
    }
    SetStockVisible(popup, true);
}

void UpdateExpeditionStatus(const AdventurePipeWork& work, bool success) {
    auto& page = gExpedition;
    if (success) {
        gExpeditionState = work.expedition;
        gExpeditionStatusTicks = GetTickCount64();
    }
    if (page.request && page.request == work.request.nonce) {
        page.request = 0;
        if (!success) {
            gRepresentative.next_refresh = 0;
        } else if (work.request.command == kExpeditionStart) {
            page.roster.drafts[page.selected] = {};
            SetStockVisible(page.start_confirm, false);
            SetStockVisible(page.start_result, true);
            Log("Original expedition start confirmed by server");
        } else if (work.request.command == kExpeditionClaim || work.request.command == kExpeditionCancel) {
            const bool cancelled = work.request.command == kExpeditionCancel;
            CloseExpeditionCancel();
            ShowExpeditionReward(page.claim_digits, page.claim_value, work.expedition.credited);
            SetStockVisible(page.claim_label, !cancelled);
            SetStockVisible(page.claim_cancel_label, cancelled);
            if (StockPageActive(page.owner, 3)) ShowExpeditionPopup(page.claim_popup);
            Log(cancelled ? "Original expedition cancel confirmed by server"
                          : "Original expedition reward claimed from server");
        }
    }
    uintptr_t root = 0;
    if (page.root && Read(page.owner + 0x280, root) && root == page.root) {
        RenderExpeditionAttributes();
        RenderExpeditionRoster();
        RenderExpeditionLifecycle();
    }
}

constexpr int kHitExpeditionStart = 50, kHitExpeditionClaim = 51;
constexpr int kHitExpeditionStartOk = 52, kHitExpeditionClose = 53;
constexpr int kHitExpeditionCancel = 54, kHitExpeditionCancelOk = 55, kHitExpeditionEdit = 56;

int ExpeditionActionHit(const POINT& cursor) {
    const auto& page = gExpedition;
    if (page.request) return -1;
    if (StockVisible(page.start_popup)) {
        if (StockVisible(page.start_confirm) && Contains(page.start_ok, cursor)) return kHitExpeditionStartOk;
        if ((StockVisible(page.start_confirm) && Contains(page.start_no, cursor))
            || (StockVisible(page.start_result) && Contains(page.start_close, cursor))) return kHitExpeditionClose;
        return -1;
    }
    if (StockVisible(page.claim_popup)) {
        return Contains(page.claim_close, cursor) ? kHitExpeditionClose : -1;
    }
    if (page.cancel_run) {
        if (Contains(page.cancel_no, cursor)) return kHitExpeditionClose;
        if (Contains(page.cancel_ok, cursor) && ExpeditionCancelTextMatches()) return kHitExpeditionCancelOk;
        if (Contains(page.cancel_edit, cursor)) return kHitExpeditionEdit;
        return -1;
    }
    if (StockVisible(page.cancel) && Contains(page.cancel, cursor)) return kHitExpeditionCancel;
    if (SelectedExpeditionRun().id && StockVisible(page.claim) && page.claim_popup && Contains(page.claim, cursor)) {
        return kHitExpeditionClaim;
    }
    if (gExpeditionState.rotation && !SelectedExpeditionRun().id && page.start_popup
        && page.account_level >= kStockAreas[page.selected].level && Contains(page.start, cursor)
        && PreviewExpeditionGlory(SelectedExpeditionHours())) {
        return kHitExpeditionStart;
    }
    return -1;
}

void ActivateExpeditionAction(int hit) {
    auto& page = gExpedition;
    if (hit == kHitExpeditionClose) {
        CloseExpeditionCancel();
        SetStockVisible(page.start_popup, false);
        SetStockVisible(page.claim_popup, false);
    } else if (hit == kHitExpeditionStart) {
        SetStockVisible(page.roster.panel, false);
        SetStockText(page.start_name, kStockAreas[page.selected].name);
        SetStockVisible(page.start_confirm, true);
        SetStockVisible(page.start_result, false);
        ShowExpeditionPopup(page.start_popup);
    } else if (hit == kHitExpeditionCancel) {
        const auto run = SelectedExpeditionRun();
        if (!run.id || run.finish <= ExpeditionServerTime()) return;
        SetStockVisible(page.roster.panel, false);
        SetStockEnabled(page.cancel_ok, false);
        using ClearEdit = int (__thiscall*)(void*);
        reinterpret_cast<ClearEdit>(Address(kClearExpeditionEdit))(reinterpret_cast<void*>(page.cancel_edit));
        page.cancel_run = run.id;
        ShowExpeditionPopup(page.cancel_popup);
        FocusExpeditionEdit(true);
    } else if (hit == kHitExpeditionEdit) {
        FocusExpeditionEdit(true);
    } else {
        const auto nonce = AdventureRequestId();
        if (!nonce) return;
        if (hit == kHitExpeditionStartOk) {
            const auto hours = SelectedExpeditionHours();
            if (!gExpeditionState.rotation || !PreviewExpeditionGlory(hours) || SelectedExpeditionRun().id) return;
            std::array<uint32_t, 4> members{};
            const auto& draft = page.roster.drafts[page.selected];
            const auto end = std::copy_if(draft.begin(), draft.end(), members.begin(), [](uint32_t id) { return id != 0; });
            if (QueueAdventureRequest({kAdventurePipeMagic, kExpeditionStart, nonce,
                static_cast<uint32_t>(page.selected + 1), gExpeditionState.rotation,
                static_cast<uint32_t>(hours), static_cast<uint32_t>(end - members.begin())}, members)) {
                page.request = nonce;
            }
        } else if (hit == kHitExpeditionClaim || hit == kHitExpeditionCancelOk) {
            const auto run = SelectedExpeditionRun();
            const bool cancel = hit == kHitExpeditionCancelOk;
            const bool active = run.finish > ExpeditionServerTime();
            if (run.id && active == cancel && (!cancel || (page.cancel_run == run.id && ExpeditionCancelTextMatches()))
                && QueueAdventureRequest({
                kAdventurePipeMagic, cancel ? kExpeditionCancel : kExpeditionClaim, nonce, static_cast<uint32_t>(run.id),
                static_cast<uint32_t>(run.id >> 32), 0, 0})) {
                page.request = nonce;
                if (cancel) CloseExpeditionCancel();
            }
        }
    }
    RenderExpeditionLifecycle();
}
#endif

void UpdateExpeditionAttributes(const std::array<std::array<uint8_t, 4>, 4>& attributes) {
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
    for (size_t area = 0; area < attributes.size(); ++area) {
        if (attributes[area] != gExpeditionAttributes[area]) {
            gExpedition.roster.drafts[area] = {};
        }
    }
#endif
    gExpeditionAttributes = attributes;
    RenderExpeditionAttributes();
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
    if (gExpedition.roster.panel) {
        RenderExpeditionRoster();
    }
#endif
}

void SelectStockArea(int selected) {
    const auto& area = kStockAreas[selected];
    wchar_t level[32]{};
    swprintf_s(level, L"冒险团 Lv.%d", area.level);
    SetStockText(gExpedition.caption, area.name);
    SetStockText(gExpedition.level_text, level);
    SetStockImage(gExpedition.header, area.header);
    for (int i = 0; i < static_cast<int>(std::size(kStockAreas)); ++i) {
        SetStockVisible(gExpedition.cards[i].selection, i == selected);
    }
    gExpedition.selected = selected;
    RenderExpeditionAttributes();
    SetExpeditionDurationEnabled();
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
    SetStockVisible(gExpedition.roster.panel, false);
    if (gExpedition.roster.panel) {
        RenderExpeditionRoster();
    }
#endif
#if __has_include("expedition_runtime.inc")
    RenderExpeditionLifecycle();
#endif
    char message[56]{};
    sprintf_s(message, "Original expedition selected area %d (Lv.%d)", selected + 1, area.level);
    Log(message);
}

void BindStockExpedition(void* window) {
    const auto owner = reinterpret_cast<uintptr_t>(window);
    uintptr_t root = 0;
    if (!Read(owner + 0x280, root) || !root) {
        return;
    }
    if (gExpedition.owner != owner || gExpedition.root != root) {
        gExpedition = {};
        ExpeditionPage page{};
        auto* controls = reinterpret_cast<void*>(root);
        auto* header = reinterpret_cast<void*>(FindControl(controls, L"controlHeader"));
        if (!header) {
            return;
        }
        page.header = FindImage(header, L"imgBg");
        page.caption = FindControl(header, L"txtName");
        page.level_text = FindControl(header, L"txtLevel");
        page.background = FindControl(controls, L"imgBgMain");
        page.help = FindControl(header, L"btnHelp");
        page.help_panel = FindControl(controls, L"controlHelpTooltip");
        if (const auto party = FindControl(controls, L"controlParty")) {
            const auto reward = FindControl(reinterpret_cast<void*>(party), L"imgBgReward");
            page.duration_combo = FindControl(reinterpret_cast<void*>(reward), L"comboBoxTime");
#if __has_include("expedition_runtime.inc")
            auto* party_controls = reinterpret_cast<void*>(party);
            auto* reward_controls = reinterpret_cast<void*>(reward);
            page.start = FindControl(party_controls, L"cn2018_btnStart");
            page.cancel = FindControl(party_controls, L"cn2018_btnCancel");
            page.claim = FindControl(party_controls, L"cn2018_btnReward");
            page.wait = FindControl(party_controls, L"imgWait");
            page.time_remaining = FindControl(reward_controls, L"txtTimeRemain");
            page.reward_digits = BindStockDigits(reward_controls, L"cn2018_expedition_preview_number", 3);
            page.reward_text = FindControl(reward_controls, L"cn2018_expedition_preview_number");
#endif
        }
#if __has_include("expedition_runtime.inc")
        page.start_popup = FindControl(controls, L"cn2018_expedition_start");
        page.cancel_popup = FindControl(controls, L"cn2018_expedition_cancel");
        page.claim_popup = FindControl(controls, L"cn2018_expedition_claim");
        auto* start = reinterpret_cast<void*>(page.start_popup);
        auto* cancel = reinterpret_cast<void*>(page.cancel_popup);
        page.start_confirm = FindControl(start, L"exp_start_controlConfirm");
        page.start_result = FindControl(start, L"exp_start_controlResult");
        page.start_name = FindControl(start, L"exp_start_txtDungeonName");
        page.start_ok = FindControl(start, L"exp_start_btnOk");
        page.start_no = FindControl(start, L"exp_start_btnCancel");
        page.start_close = FindControl(start, L"exp_start_btnClose");
        if (cancel) {
            page.cancel_edit = FindControl(cancel, L"exp_cancel_editBox");
            page.cancel_ok = FindControl(cancel, L"exp_cancel_btnOk");
            page.cancel_no = FindControl(cancel, L"exp_cancel_btnCancel");
            if (!IsExpeditionEdit(page.cancel_edit) || !page.cancel_ok || !page.cancel_no) {
                page.cancel_edit = 0;
                Log("Original expedition cancel controls are unavailable");
            }
        }
        auto* claim = reinterpret_cast<void*>(page.claim_popup);
        page.claim_close = FindControl(claim, L"exp_claim_btnClose");
        page.claim_label = FindControl(claim, L"exp_claim_txtReward");
        page.claim_cancel_label = FindControl(claim, L"exp_claim_txtCancel");
        page.claim_digits = BindStockDigits(claim, L"cn2018_expedition_claim_number", 3);
        page.claim_value = FindControl(claim, L"cn2018_expedition_claim_number");
#endif
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
        BindExpeditionRoster(page.roster, controls);
#endif
        for (int index = 0; index < static_cast<int>(page.attributes.size()); ++index) {
            wchar_t id[24]{};
            swprintf_s(id, L"imgAttribute%02d", index);
            page.attributes[index] = FindImage(header, id);
        }
        if (!page.header || !page.caption || !page.level_text) {
            Log("Original expedition header handles are unavailable");
            return;
        }
        for (int i = 0; i < static_cast<int>(std::size(kStockAreas)); ++i) {
            wchar_t id[32]{};
            swprintf_s(id, L"controlDgn%02d", i);
            auto& card = page.cards[i];
            card.panel = FindControl(controls, id);
            if (!card.panel) {
                return;
            }
            auto* panel = reinterpret_cast<void*>(card.panel);
            card.image = FindImage(panel, L"imgBg");
            card.selection = FindControl(panel, L"imgSelect");
            card.hover = FindControl(panel, L"cn2018_imgOver");
            card.lock = FindControl(panel, L"cn2018_imgLock");
            if (!card.image || !card.selection || !card.hover || !card.lock) {
                Log("Original expedition map handles are unavailable");
                return;
            }
        }
        page.owner = owner;
        page.root = root;
        page.hovered = page.pressed = page.account_level = -1;
        if (!BindExpeditionDuration(page.duration_combo)) {
            page.duration_combo = 0;
        }
        gExpedition = page;
        SelectStockArea(0);
    }
    const int account_level = OwnAdventureLevel(owner);
    if (account_level == gExpedition.account_level) {
        return;
    }
    for (size_t i = 0; i < std::size(kStockAreas); ++i) {
        const auto& area = kStockAreas[i];
        const auto& card = gExpedition.cards[i];
        const bool unlocked = account_level >= area.level;
        SetStockImage(card.image, unlocked ? area.enabled : area.disabled);
        SetStockVisible(card.lock, !unlocked);
    }
    gExpedition.account_level = account_level;
    SetExpeditionDurationEnabled();
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
    if (gExpedition.roster.panel) {
        RenderExpeditionRoster();
    }
#endif
#if __has_include("expedition_runtime.inc")
    RenderExpeditionLifecycle();
#endif
}

void HandleExpeditionPointer(HWND target, const POINT& cursor, bool on_client, bool down) {
    uintptr_t root = 0;
    if (!gExpedition.root || !Read(gExpedition.owner + 0x280, root) || root != gExpedition.root) {
        return;
    }
    const bool active = on_client && StockPageActive(gExpedition.owner, 3);
    bool modal = false;
#if __has_include("expedition_runtime.inc")
    if (gExpedition.cancel_run) {
        if (!StockPageActive(gExpedition.owner, 3)) {
            CloseExpeditionCancel();
        } else {
            const bool ready = ExpeditionCancelTextMatches();
            if (ready != gExpedition.cancel_ready) {
                SetStockEnabled(gExpedition.cancel_ok, ready);
                gExpedition.cancel_ready = ready;
            }
        }
    }
    modal = StockVisible(gExpedition.start_popup) || StockVisible(gExpedition.claim_popup)
        || gExpedition.cancel_run || gExpedition.request;
    if (active && GetTickCount64() >= gExpedition.next_render) RenderExpeditionLifecycle();
#endif
    const bool help = active && !modal && Contains(gExpedition.help, cursor);
    if (help != gExpedition.help_visible) {
        RECT button{}, panel{}, origin{}, viewport{};
        if (help && ControlRect(gExpedition.help, button) && ControlRect(gExpedition.help_panel, panel)
            && ControlRect(gExpedition.background, origin) && StockCanvasRect(target, viewport)) {
            const int x = std::max(0L, button.right - (panel.right - panel.left));
            const int y = std::min(button.bottom + 2, viewport.bottom - (panel.bottom - panel.top));
            reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition))(
                reinterpret_cast<void*>(gExpedition.help_panel), x - origin.left, y - origin.top);
        }
        SetStockVisible(gExpedition.help_panel, help);
        gExpedition.help_visible = help;
    }
    int area = -1;
    if (active && !modal) {
        for (int i = 0; i < static_cast<int>(std::size(gExpedition.cards)); ++i) {
            if (Contains(gExpedition.cards[i].panel, cursor)) {
                area = i;
                break;
            }
        }
    }
    if (area != gExpedition.hovered) {
        if (gExpedition.hovered >= 0) {
            SetStockVisible(gExpedition.cards[gExpedition.hovered].hover, false);
        }
        if (area >= 0) {
            SetStockVisible(gExpedition.cards[area].hover, true);
        }
        gExpedition.hovered = area;
    }
    if (down != gExpedition.down) {
        int hit = area;
#if __has_include("expedition_runtime.inc")
        if (active && hit < 0) hit = ExpeditionActionHit(cursor);
#endif
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
        if (active && !modal && hit < 0) hit = ExpeditionRosterHit(cursor);
#endif
        if (down) {
            gExpedition.pressed = hit;
        } else {
            if (hit >= 0 && hit == gExpedition.pressed) {
                if (hit < static_cast<int>(std::size(kStockAreas)) && hit != gExpedition.selected) {
                    SelectStockArea(hit);
                }
#if __has_include("expedition_runtime.inc")
                else if (hit >= kHitExpeditionStart) {
                    ActivateExpeditionAction(hit);
                }
#endif
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
                else if (hit >= 10) {
                    ActivateExpeditionRoster(target, hit);
                }
#endif
            }
            gExpedition.pressed = -1;
        }
        gExpedition.down = down;
    }
}
#endif

void HandleTraitPointer(const POINT& cursor, bool on_client, bool down) {
    uintptr_t root = 0;
    RECT track{};
    if (!gTraits.root || !on_client || !Read(gTraits.owner + 0x270, root)
        || root != gTraits.root || !StockPageActive(gTraits.owner, 1)
        || !ControlRect(gTraits.track, track)) {
        gTraits.pressed = 0;
        gTraits.button_down = down;
        return;
    }
    track.top -= 5;
    track.bottom += 21;
    track.right += 10;
    const int pointed = PtInRect(&track, cursor)
        ? std::clamp((cursor.x - track.left + 3) / 21, 1L, 30L) : 0;
    const int hovered = pointed != gTraits.selected ? pointed : 0;
    if (hovered != gTraits.hovered) {
        if (hovered) {
            reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition))(
                reinterpret_cast<void*>(gTraits.focus), 21 * hovered - 4, -3);
        }
        reinterpret_cast<SetVisibleFn>(Address(kSetVisible))(
            reinterpret_cast<void*>(gTraits.focus), hovered != 0);
        gTraits.hovered = hovered;
    }
    if (down == gTraits.button_down) {
        return;
    }
    gTraits.button_down = down;
    RECT previous{}, next{};
    int selection = pointed;
    if (ControlRect(gTraits.previous, previous) && PtInRect(&previous, cursor)) {
        selection = std::max(gTraits.selected - 1, 1);
    } else if (ControlRect(gTraits.next, next) && PtInRect(&next, cursor)) {
        selection = std::min(gTraits.selected + 1, 30);
    }
    if (down) {
        gTraits.pressed = selection;
    } else {
        if (selection == gTraits.pressed) {
            ShowTraitLevel(selection);
        }
        gTraits.pressed = 0;
    }
}

void HandleStockPointer(HWND target, bool down) {
    POINT cursor{};
    const bool on_client = StockCursor(target, cursor);
    HandleTraitPointer(cursor, on_client, down);
#if __has_include("shop_rows.inc")
    HandleShopPointer(cursor, on_client, down);
#endif
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
    HandleRepresentativePointer(target, cursor, on_client, down);
#endif
#if __has_include("expedition_rows.inc")
    HandleExpeditionPointer(target, cursor, on_client, down);
#endif
}

LRESULT CALLBACK TraitInput(HWND target, UINT message, WPARAM wparam, LPARAM lparam, UINT_PTR id, DWORD_PTR) {
    if (message == WM_NCDESTROY) {
        KillTimer(target, id);
        RemoveWindowSubclass(target, TraitInput, id);
        gTraits = {};
#if __has_include("shop_rows.inc")
        gShop = {};
#endif
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
        gRepresentative = {};
        gCollectionMemberCount = 0;
#endif
#if __has_include("expedition_rows.inc")
        gExpedition = {};
        gExpeditionAttributes = {};
#endif
    } else if (message == WM_TIMER && wparam == id) {
#if __has_include("expedition_runtime.inc")
        PollExpeditionCancel(target);
#endif
        HandleStockPointer(target, (GetAsyncKeyState(VK_LBUTTON) & 0x8000) != 0);
        return 0;
    } else if (message == WM_LBUTTONDOWN || message == WM_LBUTTONUP) {
#if __has_include("shop_wallet.inc")
        POINT cursor{};
        const auto panel = CurrentShopDialog().panel;
        const bool shop_active = gShop.start_generation == gStartMapGeneration
            && StockPageActive(gShop.owner, gShop.raid_mode ? kRaidPageIndex : kCrystalPageIndex)
            && StockCursor(target, cursor);
        const bool shop_confirmation = shop_active && panel && StockVisible(panel) && Contains(panel, cursor);
#if __has_include("collection_portraits.inc")
        const bool representative = StockPageActive(gRepresentative.owner, 2) && gRepresentative.dialog
            && StockVisible(gRepresentative.dialog) && StockCursor(target, cursor)
            && Contains(gRepresentative.dialog, cursor);
#endif
#endif
        HandleStockPointer(target, message == WM_LBUTTONDOWN);
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
        if (representative) {
            return 0;
        }
#endif
#if __has_include("shop_wallet.inc")
        if (shop_confirmation) {
            return 0;
        }
#endif
    }
    return DefSubclassProc(target, message, wparam, lparam);
}

void BindOwnTraits(void* window) {
    uintptr_t root = 0;
    const auto owner = reinterpret_cast<uintptr_t>(window);
    if (!Read(owner + 0x270, root) || !root) {
        return;
    }
    if (gTraits.owner == owner && gTraits.root == root) {
        ShowCurrentTraitLevel(OwnAdventureLevel(owner));
        return;
    }
    gTraits = {};
    auto* page = reinterpret_cast<void*>(root);
    TraitPage state{};
    state.owner = owner;
    state.track = FindControl(page, L"attribute_gauge_bg");
    state.previous = FindControl(page, L"attribute_prev");
    state.next = FindControl(page, L"attribute_next");
    state.now = FindControl(page, L"attribute_gauge_now_label");
    state.selector = FindControl(page, L"attribute_gauge_selector");
    state.focus = FindControl(page, L"attribute_gauge_focus");
    state.caption = FindControl(page, L"attribute_lv_label_text");
    state.badge = FindControl(page, L"cn2018_trait_current_level");
    if (!state.track || !state.previous || !state.next || !state.now || !state.selector
        || !state.focus || !state.caption || !state.badge) {
        Log("Original trait page handles are unavailable");
        return;
    }
    constexpr wchar_t columns[] = L"lmr";
    for (size_t column = 0; column < 3; ++column) {
        for (int row = 0; row < 9; ++row) {
            wchar_t id[32]{};
            auto& entry = state.rows[column][row];
            swprintf_s(id, L"%lcslot%02d_panel", columns[column], row);
            entry.panel = FindControl(page, id);
            swprintf_s(id, L"%lcslot%02d_key", columns[column], row);
            entry.label = FindControl(page, id);
            swprintf_s(id, L"%lcslot%02d_value", columns[column], row);
            entry.value = FindControl(page, id);
            if (!entry.panel || !entry.label || !entry.value) {
                Log("Original trait row handles are unavailable");
                return;
            }
        }
    }
    if (!SetStockText(state.badge, L"")) {
        Log("Original trait caption control could not be bound");
        return;
    }
    const HWND active = GetActiveWindow();
    if (!active || GetWindowThreadProcessId(active, nullptr) != GetCurrentThreadId()
        || !SetWindowSubclass(active, TraitInput, kTraitInput, 0)) {
        Log("Original trait window did not accept the input handler");
        return;
    }
    if (!SetTimer(active, kTraitInput, 15, nullptr)) {
        RemoveWindowSubclass(active, TraitInput, kTraitInput);
        Log("Original trait window did not accept the input timer");
        return;
    }
    reinterpret_cast<SetVisibleFn>(Address(kSetVisible))(reinterpret_cast<void*>(state.focus), false);
    state.root = root;
    state.current = -1;
    gTraits = state;
    const int real = OwnAdventureLevel(owner);
    ShowCurrentTraitLevel(real);
    ShowTraitLevel(real ? real : 1);
}
#endif

void __fastcall OpenOwnAdventure(void* window, void*) {
#if __has_include("shop_rows.inc") && __has_include("expedition_runtime.inc")
    if (gReady && OnUiThread()) {
        BindStockShop(window);
        RefreshShopShelf(window);
        return;
    }
#endif
    reinterpret_cast<CollectionFn>(Address(kLegacyOwnOpen))(window);
    if (gReady && OnUiThread()) {
#if __has_include("trait_rows.inc")
        BindOwnTraits(window);
#endif
#if __has_include("shop_rows.inc")
        BindStockShop(window);
#endif
        ScrollShop(window, nullptr, 1);
#if __has_include("expedition_rows.inc")
        BindStockExpedition(window);
#endif
    } else {
        reinterpret_cast<ShopRefreshFn>(Address(kLegacyShopRefresh))(window, 1);
    }
}

#if __has_include("expedition_runtime.inc")
uintptr_t gLegacyControlX = 0;
uintptr_t gLegacyExpeditionLayoutEnd = 0;
uintptr_t gLegacyFindChild = 0;
uintptr_t gLegacyAreaNext = 0;
uintptr_t gLegacyMemberNext = 0;
#if __has_include("shop_rows.inc")
uintptr_t gLegacyShopItemNext = 0;
#endif

// The older layout positions two hidden compatibility images in this block.
// Both pointers are optional with the mounted CN page. The caller has not
// pushed either coordinate at this call site.
__declspec(naked) void GuardLegacyExpeditionLayout() {
    __asm {
        pushfd
        test ecx, ecx
        jz skip_layout
        test edi, edi
        jz skip_layout
        popfd
        jmp dword ptr [gLegacyControlX]
    skip_layout:
        popfd
        lea esp, [esp + 4]
        jmp dword ptr [gLegacyExpeditionLayoutEnd]
    }
}

// A row without its legacy panel has no child handles to bind. The native
// loop already owns the row and keeps its original stride and bounds.
__declspec(naked) void GuardLegacyExpeditionArea() {
    __asm {
        test ecx, ecx
        jz skip_row
        jmp dword ptr [gLegacyFindChild]
    skip_row:
        lea esp, [esp + 12]
        jmp dword ptr [gLegacyAreaNext]
    }
}

__declspec(naked) void GuardLegacyExpeditionMember() {
    __asm {
        test ecx, ecx
        jz skip_row
        jmp dword ptr [gLegacyFindChild]
    skip_row:
        lea esp, [esp + 12]
        jmp dword ptr [gLegacyMemberNext]
    }
}

#if __has_include("shop_rows.inc")
void __fastcall GuardLegacyShopTooltip(void* control, void*, bool enabled) {
    if (control) {
        reinterpret_cast<SetVisibleFn>(Address(kLegacySetControlInput))(control, enabled);
    }
}

__declspec(naked) void GuardLegacyShopItem() {
    __asm {
        test ecx, ecx
        jz skip_row
        jmp dword ptr [gLegacyFindChild]
    skip_row:
        lea esp, [esp + 12]
        jmp dword ptr [gLegacyShopItemNext]
    }
}
#endif
#endif

uint32_t Displacement(uintptr_t instruction, uintptr_t target) {
    return static_cast<uint32_t>(target - (instruction + 5));
}

bool IsCall(uintptr_t site, uintptr_t expected) {
    std::array<uint8_t, 5> bytes{};
    const auto target = Displacement(Address(site), Address(expected));
    if (!Read(Address(site), bytes) || bytes[0] != 0xe8) {
        return false;
    }
    return std::memcmp(bytes.data() + 1, &target, sizeof(target)) == 0;
}

bool ReplaceCall(uintptr_t site, uintptr_t expected, uintptr_t replacement) {
    const auto address = Address(site);
    if (((address + 1) & 63) > 60) {
        return false;
    }
    auto* slot = reinterpret_cast<volatile LONG*>(address + 1);
    auto* writeable = const_cast<LONG*>(slot);
    DWORD protection = 0;
    if (!VirtualProtect(writeable, sizeof(LONG), PAGE_EXECUTE_READWRITE, &protection)) {
        return false;
    }
    const auto from = static_cast<LONG>(Displacement(address, expected));
    const auto to = static_cast<LONG>(Displacement(address, replacement));
    const bool exchanged = InterlockedCompareExchange(slot, to, from) == from;
    FlushInstructionCache(GetCurrentProcess(), writeable, sizeof(LONG));
    DWORD old = 0;
    VirtualProtect(writeable, sizeof(LONG), protection, &old);
    return exchanged;
}

template<size_t N>
bool Matches(uintptr_t address, const std::array<uint8_t, N>& expected) {
    std::array<uint8_t, N> actual{};
    return Read(Address(address), actual) && actual == expected;
}

using EntryBytes = std::array<uint8_t, 8>;

EntryBytes JumpBytes(uintptr_t site, uintptr_t target) {
    EntryBytes jump{0xe9, 0, 0, 0, 0, 0x90, 0x90, 0x90};
    const auto offset = Displacement(Address(site), target);
    std::memcpy(jump.data() + 1, &offset, sizeof(offset));
    return jump;
}

uintptr_t gProgressScaleResume = 0;

// The native progress calculation uses the same fraction for the label and
// the gauge width. A level 30 account can retain experience past that cap.
__declspec(naked) void ClampAdventureProgress() {
    __asm {
        pushfd
        push edx
        mov edx, [ebx]
        cmp dword ptr [edx + 20h], 30
        jne original_scale
        mov dword ptr [ebp - 18h], 0
        mov dword ptr [ebp - 14h], 3ff00000h
    original_scale:
        pop edx
        popfd
        xorps xmm0, xmm0
        cvtsi2sd xmm0, eax
        mulsd xmm0, qword ptr [ebp - 18h]
        jmp dword ptr [gProgressScaleResume]
    }
}

bool ReplaceEntry(uintptr_t site, const EntryBytes& before, const EntryBytes& after) {
    const auto entry = Address(site);
    auto* patch = reinterpret_cast<volatile LONG64*>(entry);
    auto* writeable = const_cast<LONG64*>(patch);
    DWORD previous = 0;
    if ((entry & 7) != 0 || !VirtualProtect(writeable, sizeof(LONG64), PAGE_EXECUTE_READWRITE, &previous)) {
        return false;
    }
    LONG64 from = 0, to = 0;
    std::memcpy(&from, before.data(), sizeof(from));
    std::memcpy(&to, after.data(), sizeof(to));
    const bool applied = InterlockedCompareExchange64(patch, to, from) == from;
    FlushInstructionCache(GetCurrentProcess(), writeable, sizeof(LONG64));
    DWORD ignored = 0;
    VirtualProtect(writeable, sizeof(LONG64), previous, &ignored);
    return applied;
}

bool InstallAdventureProgressClamp() {
    constexpr uintptr_t scale = 0x00926008;
    constexpr std::array<uint8_t, 12> instructions{
        0x0f, 0x57, 0xc0, 0xf2, 0x0f, 0x2a, 0xc0, 0xf2, 0x0f, 0x59, 0x45, 0xe8};
    if (!Matches(scale, instructions)) return false;
    constexpr EntryBytes entry{0x0f, 0x57, 0xc0, 0xf2, 0x0f, 0x2a, 0xc0, 0xf2};
    gProgressScaleResume = Address(scale + instructions.size());
    return ReplaceEntry(scale, entry, JumpBytes(scale, reinterpret_cast<uintptr_t>(&ClampAdventureProgress)));
}

#if __has_include("expedition_runtime.inc")
void __fastcall RefreshStockExpeditionRoster(void* window, void*) {
    if (gReady && OnUiThread()) {
        BindStockExpedition(window);
    }
}

void __fastcall RefreshStockExpeditionPage(void* window, void*, bool) {
    RefreshStockExpeditionRoster(window, nullptr);
}

#if __has_include("shop_wallet.inc")
void __fastcall DrawStockShopWallet(void* window, void*) {
    if (gReady && OnUiThread() && gShop.start_generation == gStartMapGeneration
        && gShop.owner == reinterpret_cast<uintptr_t>(window)) {
        RefreshBraveWallet();
    }
}
#endif

#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
constexpr uintptr_t kAdventureWalletLoopEnd = 0x0071c750;
constexpr std::array<uint8_t, 12> kAdventureWalletLoopCode{
    0x0f, 0x8c, 0xda, 0xfe, 0xff, 0xff, 0x8b, 0x85, 0xec, 0xf6, 0xff, 0xff,
};
uintptr_t gNativeExpertiseLoop = 0;
uintptr_t gNativeWalletStore = 0;
uintptr_t gNativeProfileDate = 0;

// Peer inspection continues through the stock profile dispatch without
// replacing the viewer's shop counts in the shared adventure manager.
__declspec(naked) void PreserveOwnWalletOnPeerInspection() {
    __asm {
        jl more_expertise
        pushfd
        cmp byte ptr [gPendingPeerData], 0
        jne skip_wallet
        popfd
        mov eax, [ebp - 0x914]
        jmp dword ptr [gNativeWalletStore]
    skip_wallet:
        popfd
        jmp dword ptr [gNativeProfileDate]
    more_expertise:
        jmp dword ptr [gNativeExpertiseLoop]
    }
}
#endif

struct AdventureEntryHook {
    uintptr_t address;
    EntryBytes original;
    uintptr_t handler;
};

const AdventureEntryHook kStockPageEntries[]{
    {0x00926130, {0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0x98, 0xd7},
     reinterpret_cast<uintptr_t>(&RefreshStockExpeditionPage)},
    {0x0092cf30, {0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0x81, 0xae},
     reinterpret_cast<uintptr_t>(&RefreshStockExpeditionRoster)},
    {0x00926360, {0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0xb0, 0xa4},
     reinterpret_cast<uintptr_t>(&RefreshStockExpeditionPage)},
#if __has_include("shop_wallet.inc")
    {0x009349e0, {0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0xaf, 0xb8},
     reinterpret_cast<uintptr_t>(&DrawStockShopWallet)},
#endif
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
    {kAdventureWalletLoopEnd, {0x0f, 0x8c, 0xda, 0xfe, 0xff, 0xff, 0x8b, 0x85},
     reinterpret_cast<uintptr_t>(&PreserveOwnWalletOnPeerInspection)},
#endif
};

bool InstallStockPageRefresh() {
    size_t installed = 0;
    for (const auto& entry : kStockPageEntries) {
        if (!ReplaceEntry(entry.address, entry.original, JumpBytes(entry.address, entry.handler))) {
            break;
        }
        ++installed;
    }
    if (installed == std::size(kStockPageEntries)) {
        return true;
    }
    while (installed != 0) {
        const auto& entry = kStockPageEntries[--installed];
        ReplaceEntry(entry.address, JumpBytes(entry.address, entry.handler), entry.original);
    }
    return false;
}

void RestoreStockPageRefresh() {
    for (const auto& entry : kStockPageEntries) {
        ReplaceEntry(entry.address, JumpBytes(entry.address, entry.handler), entry.original);
    }
}
#endif

template<size_t N>
uint8_t* MakeTrampoline(uintptr_t site, const std::array<uint8_t, N>& original) {
    auto* trampoline = static_cast<uint8_t*>(VirtualAlloc(
        nullptr, N + 5, MEM_COMMIT | MEM_RESERVE, PAGE_READWRITE));
    if (!trampoline) {
        return nullptr;
    }
    std::memcpy(trampoline, original.data(), N);
    trampoline[N] = 0xe9;
    const auto resume = Displacement(reinterpret_cast<uintptr_t>(trampoline + N), Address(site) + N);
    std::memcpy(trampoline + N + 1, &resume, sizeof(resume));
    DWORD previous = 0;
    if (!VirtualProtect(trampoline, N + 5, PAGE_EXECUTE_READ, &previous)) {
        VirtualFree(trampoline, 0, MEM_RELEASE);
        return nullptr;
    }
    FlushInstructionCache(GetCurrentProcess(), trampoline, N + 5);
    return trampoline;
}

bool InstallRefresh() {
    auto* trampoline = MakeTrampoline(kRefresh, kOriginalRefresh);
    if (!trampoline) {
        return false;
    }
    gOriginalRefresh = reinterpret_cast<RefreshFn>(trampoline);

    const bool applied = ReplaceEntry(kRefresh, kOriginalRefresh,
                                      JumpBytes(kRefresh, reinterpret_cast<uintptr_t>(&Refresh)));
    if (!applied) {
        gOriginalRefresh = nullptr;
        VirtualFree(trampoline, 0, MEM_RELEASE);
    }
    return applied;
}

using ClockFn = int (__cdecl*)();
ClockFn gOriginalClock = nullptr;
SRWLOCK gClockLock = SRWLOCK_INIT;
uint32_t gClockSeconds = 0;
uint64_t gClockTicks = 0;

int __cdecl ServerClock() {
    AcquireSRWLockShared(&gClockLock);
    const auto seconds = gClockSeconds;
    const auto ticks = gClockTicks;
    ReleaseSRWLockShared(&gClockLock);
    if (!seconds) {
        return gOriginalClock();
    }
    const auto now = GetTickCount64();
    return static_cast<int>(std::min<uint64_t>(INT32_MAX, seconds + (now - ticks) / 1000));
}

void __cdecl ReadStartWord(uint16_t* destination) {
    // START's preceding u32 reader stores the service time one stack slot later.
    uint32_t seconds = 0;
    if (Read(reinterpret_cast<uintptr_t>(destination) + 4, seconds)
        && seconds >= 1577836800U && seconds <= INT32_MAX) {
        InterlockedIncrement(&gStartMapGeneration);
        AcquireSRWLockExclusive(&gClockLock);
        gClockTicks = GetTickCount64();
        gClockSeconds = seconds;
        ReleaseSRWLockExclusive(&gClockLock);
    }
    reinterpret_cast<void (__cdecl*)(uint16_t*)>(Address(kReadPacketWord))(destination);
}

bool InstallServerClock() {
    constexpr std::array<uint8_t, 18> start_code{
        0x8d, 0x4d, 0xe4, 0x51, 0xe8, 0xae, 0x17, 0x67, 0x01,
        0x8d, 0x55, 0xe0, 0x52, 0xe8, 0x25, 0x17, 0x67, 0x01};
    if (!Matches(kStartClockCall - 13, start_code) || !Matches(kNativeClock, kNativeClockCode)) {
        return false;
    }
    auto* trampoline = MakeTrampoline(kNativeClock, kNativeClockCode);
    if (!trampoline) {
        return false;
    }
    gOriginalClock = reinterpret_cast<ClockFn>(trampoline);
    const auto read_word = reinterpret_cast<uintptr_t>(&ReadStartWord);
    if (!ReplaceCall(kStartClockCall, Address(kReadPacketWord), read_word)) {
        gOriginalClock = nullptr;
        VirtualFree(trampoline, 0, MEM_RELEASE);
        return false;
    }
    EntryBytes original{};
    std::copy_n(kNativeClockCode.begin(), original.size(), original.begin());
    if (ReplaceEntry(kNativeClock, original, JumpBytes(kNativeClock, reinterpret_cast<uintptr_t>(&ServerClock)))) {
        return true;
    }
    ReplaceCall(kStartClockCall, read_word, Address(kReadPacketWord));
    gOriginalClock = nullptr;
    VirtualFree(trampoline, 0, MEM_RELEASE);
    return false;
}

constexpr uint32_t kQuestExperienceElixir = 10304122;
constexpr uintptr_t kClassifyPotionUse = 0x01b55030;
constexpr uintptr_t kBackpackPotionUseReturn = 0x01b79cf4;
constexpr uintptr_t kReadNativeItemId = 0x006137b0;
constexpr uintptr_t kCurrentGameMode = 0x015f4de0;
constexpr uintptr_t kGameModeId = 0x01ab6740;
using PotionRouteFn = int (__thiscall*)(void*);
PotionRouteFn gOriginalPotionRoute = nullptr;

int __fastcall ClassifyPotionUse(void* item, void*) {
    const int route = gOriginalPotionRoute(item);
    if (route != 0 || reinterpret_cast<uintptr_t>(_ReturnAddress()) != Address(kBackpackPotionUseReturn)) {
        return route;
    }
    const auto item_key = static_cast<unsigned char*>(item) + 0x18;
    const auto read_id = reinterpret_cast<uint32_t (__thiscall*)(const void*)>(Address(kReadNativeItemId));
    if (read_id(item_key) != kQuestExperienceElixir) {
        return route;
    }
    void* mode = reinterpret_cast<void* (__cdecl*)()>(Address(kCurrentGameMode))();
    const auto mode_id = reinterpret_cast<PotionRouteFn>(Address(kGameModeId));
    if (!mode || mode_id(mode) != 1) {
        return route;
    }
    // The newer CN action is absent from this frozen client. Keep the backpack's
    // item-use checks and let its original ordinary-consumption route send the request.
    Log("CN quest experience elixir routed to native item use");
    return 1;
}

bool InstallQuestElixirRoute() {
    constexpr EntryBytes entry{0x55, 0x8b, 0xec, 0x83, 0xec, 0x20, 0x56, 0x57};
    constexpr std::array<uint8_t, 10> caller{0x8b, 0x82, 0x38, 0x01, 0, 0, 0x8b, 0xce, 0xff, 0xd0};
    constexpr std::array<uint8_t, 8> item_id{0x56, 0x6a, 0x01, 0x6a, 0x32, 0x8d, 0x71, 0x04};
    constexpr std::array<uint8_t, 5> mode_getter{0xe9, 0x4b, 0xa2, 0x4b, 0x00};
    constexpr std::array<uint8_t, 9> mode_id{0x55, 0x8b, 0xec, 0x83, 0xec, 0x08, 0x56, 0x8b, 0xf1};
    if (!Matches(kClassifyPotionUse, entry) || !Matches(kBackpackPotionUseReturn - caller.size(), caller)
        || !Matches(kReadNativeItemId, item_id) || !Matches(kCurrentGameMode, mode_getter)
        || !Matches(kGameModeId, mode_id)) {
        return false;
    }
    auto* trampoline = MakeTrampoline(kClassifyPotionUse, entry);
    if (!trampoline) {
        return false;
    }
    gOriginalPotionRoute = reinterpret_cast<PotionRouteFn>(trampoline);
    if (ReplaceEntry(kClassifyPotionUse, entry, JumpBytes(kClassifyPotionUse, reinterpret_cast<uintptr_t>(&ClassifyPotionUse)))) {
        return true;
    }
    gOriginalPotionRoute = nullptr;
    VirtualFree(trampoline, 0, MEM_RELEASE);
    return false;
}

DWORD WINAPI Install(void*) {
    const auto length = GetModuleFileNameW(gModule, gLog, MAX_PATH);
    if (length && length < MAX_PATH) {
        wchar_t* name = std::wcsrchr(gLog, L'\\');
        if (name) {
            wcscpy_s(name + 1, MAX_PATH - (name + 1 - gLog), L"CN2018AdventureStatistics.log");
        }
    }
    if (!IsSupportedExecutable()) {
        Log("Adventure extension rejected an unsupported game image");
        return 1;
    }
    gBase = reinterpret_cast<uintptr_t>(GetModuleHandleW(nullptr));
    if (!gBase) {
        return 2;
    }
#if __has_include("expedition_runtime.inc")
    gLegacyControlX = Address(kLegacyControlX);
    gLegacyExpeditionLayoutEnd = Address(kLegacyExpeditionLayoutEnd);
    gLegacyFindChild = Address(kFindChild);
    gLegacyAreaNext = Address(kLegacyAreaNext);
    gLegacyMemberNext = Address(kLegacyMemberNext);
#if __has_include("shop_rows.inc")
    gLegacyShopItemNext = Address(kLegacyShopItemNext);
#endif
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
    gNativeExpertiseLoop = Address(0x0071c630);
    gNativeWalletStore = Address(0x0071c75c);
    gNativeProfileDate = Address(0x0071c7dc);
#endif
#endif
    struct CallHook {
        uintptr_t site;
        uintptr_t original;
        uintptr_t replacement;
    };
    const CallHook hooks[] = {
        {kOwnTabBindCall, kOwnTabBind, reinterpret_cast<uintptr_t>(&BindOwnAdventureTabs)},
        {kOwnAdventureCtorCall, kOwnAdventureCtor, reinterpret_cast<uintptr_t>(&CreateOwnAdventure)},
        {kGuildTabBindCall, kGuildTabBind, reinterpret_cast<uintptr_t>(&BindGuildTabs)},
        {kGuildCtorCall, kGuildCtor, reinterpret_cast<uintptr_t>(&CreateGuildWindow)},
        {0x01ec3ba3, kParseLayoutFile, reinterpret_cast<uintptr_t>(&LoadLayoutResource)},
        {0x01ec496b, kParseLayoutFile, reinterpret_cast<uintptr_t>(&LoadLayoutResource)},
        {0x01ec6151, kParseLayoutFile, reinterpret_cast<uintptr_t>(&LoadLayoutResource)},
        {0x02cb4926, kParseLayoutFile, reinterpret_cast<uintptr_t>(&LoadLayoutResource)},
        {0x02cb4fbb, kParseLayoutFile, reinterpret_cast<uintptr_t>(&LoadLayoutResource)},
        {kSelfBind, kBind, reinterpret_cast<uintptr_t>(&BindSelf)},
        {kPeerBind, kBind, reinterpret_cast<uintptr_t>(&BindPeer)},
        {kSelfScrollLookup, kFindChild, reinterpret_cast<uintptr_t>(&BindCollectionScroll)},
        {kPeerScrollLookup, kFindChild, reinterpret_cast<uintptr_t>(&BindCollectionScroll)},
        {kSelfCollectionEvent, kLegacySelfCollection, reinterpret_cast<uintptr_t>(&ScrollSelfCollection)},
        {kPeerCollectionEvent, kLegacyPeerCollection, reinterpret_cast<uintptr_t>(&ScrollPeerCollection)},
        {kShopScrollLookup, kFindChild, reinterpret_cast<uintptr_t>(&BindShopScroll)},
        {kShopScrollEvent, kLegacyShopRefresh, reinterpret_cast<uintptr_t>(&ScrollShop)},
#if __has_include("expedition_runtime.inc")
        {kLegacyExpeditionReadX, kLegacyControlX, reinterpret_cast<uintptr_t>(&GuardLegacyExpeditionLayout)},
        {kLegacyAreaSearch, kFindChild, reinterpret_cast<uintptr_t>(&GuardLegacyExpeditionArea)},
        {kLegacyMemberSearch, kFindChild, reinterpret_cast<uintptr_t>(&GuardLegacyExpeditionMember)},
#if __has_include("shop_rows.inc")
        {kLegacyShopTooltipInput, kLegacySetControlInput, reinterpret_cast<uintptr_t>(&GuardLegacyShopTooltip)},
        {kLegacyShopItemSearch, kFindChild, reinterpret_cast<uintptr_t>(&GuardLegacyShopItem)},
#endif
#endif
#if __has_include("shop_wallet.inc")
        {kShopSnapshotRefreshCall, kLegacyShopRefresh, reinterpret_cast<uintptr_t>(&ScrollShop)},
#endif
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
        {kReadAdventureStatusBlobCall, kReadAdventureStatusBlob, reinterpret_cast<uintptr_t>(&ReadAdventureStatusBlob)},
        {kOpenPeerAdventureCall, kOpenAdventureWindow, reinterpret_cast<uintptr_t>(&OpenPeerAdventure)},
#endif
    };
    const auto open_jump = JumpBytes(kOwnOpenEvent, reinterpret_cast<uintptr_t>(&OpenOwnAdventure));
    for (unsigned attempt = 0; attempt < 300; ++attempt) {
        bool calls_match = true;
        for (const auto& hook : hooks) {
            calls_match = calls_match && IsCall(hook.site, hook.original);
        }
        if (calls_match && Matches(kRefresh, kOriginalRefresh) && Matches(kOwnOpenEvent, kOpenSignature)
            && Matches(kFindWindowControl, std::array<uint8_t, 10>{0x55, 0x8b, 0xec, 0x51, 0x8b, 0x89, 0x80, 0x01, 0x00, 0x00})
            && Matches(kCastTabGroup, std::array<uint8_t, 8>{0x55, 0x8b, 0xec, 0x51, 0x56, 0x8b, 0x75, 0x08})
            && Matches(kDeleteOwnAdventure, std::array<uint8_t, 6>{0x55, 0x8b, 0xec, 0x56, 0x8b, 0xf1})
            && Matches(kDeleteGuildWindow, std::array<uint8_t, 6>{0x55, 0x8b, 0xec, 0x56, 0x8b, 0xf1})
            && Matches(kLoadWindowLayout, std::array<uint8_t, 10>{0x55, 0x8b, 0xec, 0x6a, 0xff, 0x68, 0x44, 0xe1, 0x38, 0x03})
            && Matches(kParseLayoutText, std::array<uint8_t, 8>{0x55, 0x8b, 0xec, 0x83, 0xec, 0x10, 0x56, 0x57})
            && Matches(kXmlRootElement, std::array<uint8_t, 6>{0x56, 0x8b, 0x71, 0x18, 0x85, 0xf6})
            && Matches(0x0283afc4, std::array<uint8_t, 5>{0x68, 0x88, 0x1a, 0x00, 0x00})
            && Matches(0x0283a0c4, std::array<uint8_t, 5>{0x68, 0xf0, 0x0e, 0x00, 0x00})
#if __has_include("expedition_runtime.inc")
            && Matches(kLegacyExpeditionLayout, kLegacyExpeditionLayoutCode)
            && Matches(kLegacyAreaNext, std::array<uint8_t, 7>{0x8b, 0x45, 0xd8, 0x40, 0x83, 0xc6, 0x48})
            && Matches(kLegacyMemberNext, std::array<uint8_t, 7>{0x8b, 0x45, 0xe0, 0x40, 0x83, 0xc6, 0x38})
#if __has_include("shop_rows.inc")
            && Matches(kLegacyShopItemNext, std::array<uint8_t, 7>{0x8b, 0x45, 0xd8, 0x40, 0x83, 0xc6, 0x48})
            && Matches(kLegacySetControlInput, std::array<uint8_t, 6>{0x55, 0x8b, 0xec, 0x8a, 0x45, 0x08})
#endif
#if __has_include("shop_wallet.inc") && __has_include("collection_portraits.inc")
            && Matches(kAdventureWalletLoopEnd, kAdventureWalletLoopCode)
#endif
#endif
            && Matches(kScrollPosition, kScrollSignature) && Matches(kSetScrollMax, kScrollMaxSignature)
            && Matches(kSetScrollPosition, kSetScrollSignature) && Matches(kSetLocalPosition, kPositionSignature)
            && Matches(kSetImageIndex, kImageSignature) && Matches(kCastImage, kCastImageSignature)
            && Matches(kSetVisible, kVisibleSignature)
            && Matches(kFindGameWindow, kFindGameWindowCode)
#if __has_include("shop_wallet.inc")
            && Matches(kClipImage, kClipImageSignature) && Matches(kSetTextColor, kTextColorSignature)
            && Matches(kSetShopScrollSteps, kScrollStepsSignature)
            && Matches(kGetContentCount, kContentCountSignature)
#endif
            && Matches(kBind, kBindSignature) && Matches(kFindChild, kFindSignature)
            && Matches(kReleaseShared, kReleaseSignature)) {
            size_t installed = 0;
            for (const auto& hook : hooks) {
                if (!ReplaceCall(hook.site, Address(hook.original), hook.replacement)) {
                    break;
                }
                ++installed;
            }
            if (installed == std::size(hooks) && ReplaceEntry(kOwnOpenEvent, kOpenSignature, open_jump)) {
#if __has_include("expedition_runtime.inc")
                const bool stock_pages = InstallStockPageRefresh();
#else
                const bool stock_pages = true;
#endif
                if (stock_pages && InstallRefresh()) {
                    Log(InstallAdventureProgressClamp() ? "Adventure level cap display ready" : "Adventure level cap signature mismatch");
                    Log(InstallServerClock() ? "START inventory clock ready" : "START inventory clock signature mismatch");
                    Log(InstallQuestElixirRoute() ? "CN quest experience elixir route ready" : "CN quest experience elixir route unavailable");
#if __has_include("diagnose_collection.inc")
                    AddVectoredExceptionHandler(1, TraceCollectionException);
#endif
                    InterlockedExchange(&gReady, 1);
                    Log("Adventure statistics extension ready");
                    return 0;
                }
#if __has_include("expedition_runtime.inc")
                if (stock_pages) RestoreStockPageRefresh();
#endif
                ReplaceEntry(kOwnOpenEvent, open_jump, kOpenSignature);
            }
            while (installed != 0) {
                const auto& hook = hooks[--installed];
                ReplaceCall(hook.site, hook.replacement, Address(hook.original));
            }
            break;
        }
        Sleep(100);
    }
    Log("Stopped because native code could not be verified");
    return 3;
}
} // namespace

BOOL WINAPI DllMain(HINSTANCE module, DWORD reason, LPVOID) {
    if (reason == DLL_PROCESS_ATTACH) {
        gModule = module;
        DisableThreadLibraryCalls(module);
        HMODULE pinned = nullptr;
        if (!GetModuleHandleExW(GET_MODULE_HANDLE_EX_FLAG_FROM_ADDRESS | GET_MODULE_HANDLE_EX_FLAG_PIN,
                                reinterpret_cast<LPCWSTR>(module), &pinned)) {
            return FALSE;
        }
        HANDLE worker = CreateThread(nullptr, 0, Install, nullptr, 0, nullptr);
        if (worker) {
            CloseHandle(worker);
        }
    }
    return TRUE;
}
