constexpr uintptr_t kPreviewDescriptorInit = 0x019da670;
constexpr uintptr_t kPreviewDescriptorDestroy = 0x00538a40;
constexpr uintptr_t kCreatePreviewItem = 0x01f36a00;
constexpr uintptr_t kOpenItemTooltip = 0x02899620;
constexpr int kNativeItemTooltipWindow = 0x25f;

struct NativeRaidTooltip {
    uint32_t template_id;
    void* item;
    void* popup;
    uintptr_t window;
    RECT anchor;
};
NativeRaidTooltip gRaidTooltip{};

template<size_t N>
bool RaidTipCode(uintptr_t address, const std::array<uint8_t, N>& signature) {
    std::array<uint8_t, N> observed{};
    return Read(Address(address), observed) && observed == signature;
}

bool NativeRaidTooltipAvailable() {
    static const bool supported =
        RaidTipCode(kPreviewDescriptorInit, std::array<uint8_t, 8>{0x55,0x8b,0xec,0x6a,0xff,0x68,0x5a,0x3c})
        && RaidTipCode(kPreviewDescriptorDestroy, std::array<uint8_t, 8>{0x55,0x8b,0xec,0x6a,0xff,0x68,0x84,0x40})
        && RaidTipCode(kCreatePreviewItem, std::array<uint8_t, 8>{0x55,0x8b,0xec,0x6a,0xff,0x68,0x88,0xc2})
        && RaidTipCode(kOpenItemTooltip, std::array<uint8_t, 8>{0x55,0x8b,0xec,0x53,0x56,0x57,0x6a,0x00});
    return supported;
}

void* CreateRaidPreviewItem(uint32_t template_id) {
    using Construct = void* (__thiscall*)(void*, unsigned);
    using Destroy = void (__thiscall*)(void*);
    using Factory = void* (__cdecl*)(uint32_t, void*, int, int);
    alignas(4) std::array<uint8_t, 0xc4> descriptor{};
    auto* spec = reinterpret_cast<Construct>(Address(kPreviewDescriptorInit))(descriptor.data(), 1);
    auto* item = reinterpret_cast<Factory>(Address(kCreatePreviewItem))(template_id, spec, 1, 0);
    reinterpret_cast<Destroy>(Address(kPreviewDescriptorDestroy))(descriptor.data());
    return item;
}

void ReleaseRaidPreviewItem(void* item) {
    if (item) {
        const auto table = *reinterpret_cast<const uintptr_t*>(item);
        using DeleteItem = void (__thiscall*)(void*, int);
        reinterpret_cast<DeleteItem>(*reinterpret_cast<const uintptr_t*>(table + 0xc))(item, 1);
    }
}

void SetRaidTooltipAnchor(void* popup, const RECT& anchor) {
    const auto table = *reinterpret_cast<const uintptr_t*>(popup);
    using SetAnchor = void (__thiscall*)(void*, int, int, int, int);
    reinterpret_cast<SetAnchor>(*reinterpret_cast<const uintptr_t*>(table + 0x8c))(
        popup, anchor.left, anchor.top, anchor.right - anchor.left, anchor.bottom - anchor.top);
}

void UpdateNativeRaidTooltip(uint32_t template_id, const RECT& anchor = {}) {
    auto& active = gRaidTooltip;
    if ((!template_id && !active.item) || !NativeRaidTooltipAvailable()) {
        return;
    }
    uintptr_t manager = 0;
    if (!Read(Address(kGameWindowManager), manager) || !manager) {
        return;
    }
    using FindWindow = uintptr_t (__thiscall*)(void*, int, int);
    const auto find = reinterpret_cast<FindWindow>(Address(kFindGameWindow));
    const auto current = find(reinterpret_cast<void*>(manager), kNativeItemTooltipWindow, 0);
    if (current && current == active.window) {
        if (active.template_id != template_id || !EqualRect(&active.anchor, &anchor)) {
            // Let the native window close on its normal next mouse check.
            SetRaidTooltipAnchor(active.popup, RECT{-1, -1, -1, -1});
        }
        return;
    }
    // The popup borrows the preview item for its lifetime.
    ReleaseRaidPreviewItem(active.item);
    active = {};
    if (current || !template_id) {
        return;
    }
    auto* item = CreateRaidPreviewItem(template_id);
    if (!item) {
        return;
    }
    using OpenTooltip = void* (__cdecl*)(void*, int, int);
    auto* popup = reinterpret_cast<OpenTooltip>(Address(kOpenItemTooltip))(item, anchor.left, anchor.top);
    if (!popup) {
        ReleaseRaidPreviewItem(item);
        return;
    }
    SetRaidTooltipAnchor(popup, anchor);
    active = {template_id, item, popup, find(reinterpret_cast<void*>(manager), kNativeItemTooltipWindow, 0), anchor};
}
