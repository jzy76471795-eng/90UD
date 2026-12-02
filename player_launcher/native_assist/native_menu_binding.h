#pragma once

// The PVF replaces these two existing action slots. Only the normal menu
// click calls this site, after the stock edit/save code has handled edit mode.
static constexpr uintptr_t MenuActionCall = 0x009f1288;
static constexpr uintptr_t MenuActionDispatch = 0x01898da0;
static constexpr unsigned CollectionMenuSlot = 16;
static constexpr unsigned AssistantMenuSlot = 38;
static constexpr unsigned SupervisionMenuSlot = 42;

static bool __fastcall Dispatch90UsMenu(void* self, void*, unsigned action) {
    if (action == CollectionMenuSlot) {
        if (!FeatureTown()) return false;
        NativeFeatureWindows::Toggle(1, false);
        Log("NATIVE_MENU collection action dispatched");
        return NativeFeatureWindows::Root(1) != nullptr;
    }
    if (action == AssistantMenuSlot) {
        {
            Lock lock;
            open = !open;
            dirty = true;
        }
        Queue(1);
        Log("NATIVE_MENU assistant action dispatched");
        return false;
    }
    if (action == SupervisionMenuSlot && NativeSupervision::Enabled())
        return NativeSupervision::Open();
    using Dispatch = bool(__thiscall*)(void*, unsigned);
    return reinterpret_cast<Dispatch>(NativeFeatureWindows::Base()+MenuActionDispatch)(self, action);
}

static void Install90UsMenuBinding() {
#if !defined(ASSIST_TEST) && !defined(ASSIST_HARNESS) && !defined(ASSIST_INPUT_REGRESSION)
    if (NativeMenuBindingReady() || !NativeFeatureWindows::Enabled() || !NativeMenuVisible()) return;
    const uintptr_t base = NativeFeatureWindows::Base();
    std::array<BYTE, 9> expected{};
    expected[0] = 0xe8;
    const uint32_t previous = static_cast<uint32_t>(MenuActionDispatch - MenuActionCall - 5);
    memcpy(expected.data()+1, &previous, sizeof(previous));
    expected[5] = 0x84;
    expected[6] = 0xc0;
    expected[7] = 0x74;
    expected[8] = 0x14;
    std::array<BYTE, expected.size()> observed{};
    const uintptr_t site = base + MenuActionCall;
    if (!Read(site,observed) || observed!=expected) {
        static bool reported=false;
        if (!std::exchange(reported,true)) Log("NATIVE_MENU expected action dispatch instruction does not match");
        return;
    }
    auto* call = reinterpret_cast<void*>(site);
    DWORD protection = 0;
    if (!VirtualProtect(call, 5, PAGE_EXECUTE_READWRITE, &protection)) return;
    const uint32_t replacement =
        static_cast<uint32_t>(reinterpret_cast<uintptr_t>(Dispatch90UsMenu) - site - 5);
    memcpy(reinterpret_cast<BYTE*>(call)+1, &replacement, sizeof(replacement));
    const bool flushed = FlushInstructionCache(GetCurrentProcess(), call, 5) != 0;
    if (!flushed) {
        memcpy(reinterpret_cast<BYTE*>(call)+1, &previous, sizeof(previous));
        FlushInstructionCache(GetCurrentProcess(), call, 5);
    }
    DWORD ignored = 0;
    VirtualProtect(call, 5, protection, &ignored);
    if (flushed) {
        InterlockedExchange(&nativeMenuBinding, 1);
        Log("NATIVE_MENU editable collection and assistant actions installed");
    }
#endif
}
