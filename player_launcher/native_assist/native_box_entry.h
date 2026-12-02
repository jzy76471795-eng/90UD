#pragma once

namespace NativeBoxEntry {
using NativeFeatureWindows::NativeLayoutString;
using AdventureUI::Function;

constexpr unsigned PrepareAction=40, OpenAction=41;
constexpr UINT ReplyMessage=WM_APP+0x675, SelectionMessage=WM_APP+0x676;
constexpr uintptr_t DirectSend=0x01a830cd, KeyedSend=0x029a0199;
constexpr uintptr_t PadlockOpen=0x01a84bbc, RandomBoxOpen=0x01a84c7c;
constexpr uintptr_t ItemAt=0x01b64310, SlotForItem=0x01b65220;
constexpr unsigned NoticeType=0x2b6;
constexpr uint32_t NoKey=0xffffffff;
constexpr uint16_t NoKeySlot=0xffff;
constexpr uint32_t LuckyBox=50002441, KeyedLuckyBox=10007368, Hammer=10007367;

// Only the game window thread owns the selection and native notice.
struct Selection {
    FeatureRequest request{};
    enum Phase { Idle, Checking, Choosing, Opening } phase=Idle;
    ULONGLONG expires=0;
};
static Selection current;
static unsigned serial=0;
static FeatureRequest pending; // Protected by the assistant's state lock.
static uintptr_t directContinue=0,directHandled=0,keyedContinue=0,keyedHandled=0;
static uintptr_t padlockContinue=0,padlockHandled=0,randomBoxContinue=0,randomBoxHandled=0;
static uintptr_t itemAt=0;

static uintptr_t Vtable(void* object) { return *static_cast<uintptr_t*>(object); }

template<class Method>
static Method Virtual(void* object,unsigned index) {
    return *reinterpret_cast<Method*>(Vtable(object)+index);
}

static uint32_t ItemId(void* item) {
    if (!item) return 0;
    auto* metadata=Virtual<BYTE*(__thiscall*)(void*)>(item,0x24)(item);
    if (!metadata) return 0;
    Function<void(__cdecl*)(void*,int,int,int)>(0x0319c7e0)(metadata+0x14,4,0x32,1);
    uint32_t id=0;
    memcpy(&id,metadata+0x14,sizeof(id));
    return id;
}

static unsigned ItemCount(void* item) {
    return Virtual<unsigned(__thiscall*)(void*)>(item,0x44)(item);
}

static void Queue(const FeatureRequest& request) {
    Lock lock;
    pending=request;
    SetEvent(wake);
}

static void StartSelection(unsigned packedSource,unsigned material) {
    if (!FeatureTown() || current.phase!=Selection::Idle) return;
    const bool keyed=(packedSource&0x10000u)!=0;
    const auto source=packedSource&0xffffu;
    if (++serial==0) ++serial;
    current.request={PrepareAction,source,keyed?KeyedLuckyBox:LuckyBox,material,
                     keyed?Hammer:NoKey,uint64_t(serial)<<8};
    current.phase=Selection::Checking;
    current.expires=GetTickCount64()+18000;
    Queue(current.request);
    Log("NATIVE_BOX_ENTRY native item use is awaiting validation");
}

static bool __stdcall Prepare(unsigned source,unsigned material,void* selected) {
    if (selected) Log("NATIVE_BOX_ENTRY native keyed confirm reached");
    if (source>0x7fff || material>0xffff || !FeatureTown() || !window) return false;
    const auto base=NativeFeatureWindows::Base();
    void* bag=nullptr;
    if (!Read(base+0x04189ac4,bag) || !bag) return false;
    const auto bySlot=Function<void*(__thiscall*)(void*,unsigned)>(ItemAt);
    auto* item=bySlot(bag,source);
    const auto id=ItemId(item);
    if (id!=LuckyBox && id!=KeyedLuckyBox) {
        if (selected) Log("NATIVE_BOX_ENTRY keyed source is not an eligible gift box");
        return false;
    }
    const bool keyed=id==KeyedLuckyBox;
    if (selected && ItemId(selected)!=id) {
        Log("NATIVE_BOX_ENTRY selected box changed before confirmation");
        return false;
    }
    if (keyed ? material>=NoKeySlot || material==source : material!=NoKeySlot) {
        Log("NATIVE_BOX_ENTRY gift box material slot is unavailable");
        return false;
    }
    const auto count=ItemCount(item);
    auto* hammer=keyed?bySlot(bag,material):nullptr;
    const auto hammerCount=keyed && ItemId(hammer)==Hammer?ItemCount(hammer):0;
    if (count<10 || (keyed && hammerCount<10)) {
        char diagnostic[124]{};
        sprintf_s(diagnostic,"NATIVE_BOX_ENTRY single path box count=%u hammer count=%u",count,hammerCount);
        Log(diagnostic);
        return false;
    }
    const unsigned packedSource=source|(keyed?0x10000u:0);
    const bool queued=PostMessageW(window,SelectionMessage,packedSource,material)!=0;
    if (!queued) Log("NATIVE_BOX_ENTRY failed to dispatch selection to the window thread");
    return queued;
}

static bool __stdcall BeforeKeyedWindow(unsigned source,unsigned templateId) {
    if (templateId!=KeyedLuckyBox || source>0x7fff || !FeatureTown() || !window) return false;
    const auto base=NativeFeatureWindows::Base();
    void* bag=nullptr;
    if (!Read(base+0x04189ac4,bag) || !bag) return false;
    const auto findSlot=Function<int(__thiscall*)(void*,unsigned)>(SlotForItem);
    const int material=findSlot(bag,Hammer);
    if (material<0 || !Prepare(source,static_cast<unsigned>(material),nullptr)) return false;
    Log("NATIVE_BOX_ENTRY ten-open choice dispatched before legacy window");
    return true;
}

// Both stock item-use variants already know the source slot before they open
// their material window. The fallback replays the original item lookup.
static __declspec(naked) void OnPadlockOpen() {
    __asm {
        pushfd
        pushad
        push ebx
        push dword ptr [ebp-4]
        call BeforeKeyedWindow
        test al,al
        jne queued
        popad
        popfd
        push ebx
        push edx
        call dword ptr [itemAt]
        jmp dword ptr [padlockContinue]
    queued:
        popad
        popfd
        jmp dword ptr [padlockHandled]
    }
}

static __declspec(naked) void OnRandomBoxOpen() {
    __asm {
        pushfd
        pushad
        push ebx
        push dword ptr [ebp-4]
        call BeforeKeyedWindow
        test al,al
        jne queued
        popad
        popfd
        push ebx
        push edx
        call dword ptr [itemAt]
        jmp dword ptr [randomBoxContinue]
    queued:
        popad
        popfd
        jmp dword ptr [randomBoxHandled]
    }
}

// Preserve the stock single-open writer and its original instructions when
// a normal item or a stack below the ten-open threshold is used.
static __declspec(naked) void OnDirectSend() {
    __asm {
        pushfd
        pushad
        push 0
        push 0ffffh
        push ebx
        call Prepare
        test al,al
        jne queued
        popad
        popfd
        push 0d0h
        jmp dword ptr [directContinue]
    queued:
        popad
        popfd
        jmp dword ptr [directHandled]
    }
}

static __declspec(naked) void OnKeyedSend() {
    __asm {
        pushfd
        pushad
        push dword ptr [esi+1fch]
        movzx eax,word ptr [ebp-4]
        push eax
        movzx eax,bx
        push eax
        call Prepare
        test al,al
        jne queued
        popad
        popfd
        push 0d0h
        jmp dword ptr [keyedContinue]
    queued:
        popad
        popfd
        pop ebx
        jmp dword ptr [keyedHandled]
    }
}

static void __fastcall Choose(void*,void*,unsigned button) {
    if (current.phase!=Selection::Choosing) return;
    if (button>1) {
        current={};
        return;
    }
    auto request=current.request;
    request.action=OpenAction;
    request.instance|=button==0?10u:1u;
    current.phase=Selection::Opening;
    current.expires=GetTickCount64()+18000;
    Queue(request);
    Log(button==0?"NATIVE_BOX_ENTRY CN notice selected ten":"NATIVE_BOX_ENTRY CN notice selected one");
}

static void __fastcall Dismiss(void*,void*) {
    if (current.phase==Selection::Choosing) current={};
}

static void* Context() {
    static void* context=nullptr;
    static uintptr_t callbacks[3]{};
    if (context) return context;
    const auto base=NativeFeatureWindows::Base();
    const auto* original=reinterpret_cast<const uintptr_t*>(base+0x03c97930);
    if (original[0]!=base+0x031c533b || original[1]!=base+0x004239f0) return nullptr;
    void* storage=Function<void*(__cdecl*)(size_t)>(0x004d13e0)(0x34);
    if (!storage) return nullptr;
    context=Function<void*(__thiscall*)(void*)>(0x02854c20)(storage);
    callbacks[0]=original[-1];
    callbacks[1]=reinterpret_cast<uintptr_t>(&Choose);
    callbacks[2]=reinterpret_cast<uintptr_t>(&Dismiss);
    *static_cast<uintptr_t*>(context)=reinterpret_cast<uintptr_t>(callbacks+1);
    return context;
}

static bool PresentNotice() {
    const auto base=NativeFeatureWindows::Base();
    auto* manager=NativeFeatureWindows::Manager(base);
    using Find=void*(__thiscall*)(void*,unsigned,unsigned);
    if (!manager || Function<Find>(NativeFeatureWindows::FindFn)(manager,NoticeType,0)) return false;
    const auto data=Context();
    if (!data) return false;
    const auto dstr=Function<const wchar_t*(__cdecl*)(unsigned)>(0x02e088a0);
    const auto* message=dstr(73246);
    const auto* ten=dstr(73248);
    const auto* one=dstr(73249);
    if (!message || !ten || !one || !*message || !*ten || !*one) return false;
    using Open=void*(__thiscall*)(void*,unsigned,const wchar_t*,void*);
    Log("NATIVE_BOX_ENTRY opening stock notice");
    void* notice=Function<Open>(NativeFeatureWindows::OpenFn)(manager,NoticeType,message,data);
    if (!notice || Vtable(notice)!=base+0x03c97834) return false;
    using Init=NativeLayoutString*(__thiscall*)(NativeLayoutString*,const wchar_t*);
    using SetLabel=void(__thiscall*)(void*,NativeLayoutString,unsigned);
    uintptr_t setLeft=0,setRight=0;
    if (!Read(base+0x03c97834+0xec,setLeft) || setLeft!=base+0x028541b0 ||
        !Read(base+0x03c97834+0xf0,setRight) || setRight!=base+0x028542f0)
        return false;
    const auto nativeString=Function<Init>(0x00471490);
    NativeLayoutString left{},right{};
    Log("NATIVE_BOX_ENTRY stock notice constructed");
    nativeString(&left,ten);
    reinterpret_cast<SetLabel>(setLeft)(notice,left,0);
    nativeString(&right,one);
    reinterpret_cast<SetLabel>(setRight)(notice,right,0);
    current.phase=Selection::Choosing;
    Log("NATIVE_BOX_ENTRY stock notice labels and choice ready");
    return true;
}

static void NotifyFailure(unsigned action) {
    const auto base=NativeFeatureWindows::Base();
    auto* manager=NativeFeatureWindows::Manager(base);
    if (!manager || !FeatureTown()) return;
    const wchar_t* text=action==PrepareAction?L"礼盒或幸运魔锤的位置、数量已变化，请重新选择。":
        L"礼盒开启结果未确认，请先检查背包。";
    Function<void*(__thiscall*)(void*,unsigned,const wchar_t*,void*)>(NativeFeatureWindows::OpenFn)(manager,0x0d,text,nullptr);
}

static void Reply(const FeatureRequest& request,BOOL completed,const BYTE* bytes,DWORD length) {
    uint32_t header[4]{};
    bool okay=false;
    if (completed && length==sizeof(header)) {
        memcpy(header,bytes,sizeof(header));
        okay=header[0]==Magic && header[1]==0 && header[2]==4 && header[3]==(request.instance&255);
    }
    PostMessageW(window,ReplyMessage,static_cast<WPARAM>(request.instance>>8),request.action|(okay?0x100u:0u));
}

static void OnReply(unsigned token,unsigned reply) {
    if (current.phase==Selection::Idle || current.request.instance>>8!=token) return;
    const unsigned action=reply&255;
    if (action==PrepareAction && current.phase==Selection::Checking && (reply&0x100) && FeatureTown()) {
        if (PresentNotice()) return;
        Log("NATIVE_BOX_ENTRY native notice busy or unavailable");
        current={};
        return;
    }
    current={};
    if (!(reply&0x100)) NotifyFailure(action);
}

static bool ChangeSite(uintptr_t site,const std::array<BYTE,5>& expected,
                       const std::array<BYTE,5>& replacement) {
    std::array<BYTE,5> observed{};
    if (!Read(site,observed) || observed!=expected) return false;
    DWORD before=0,ignored=0;
    if (!VirtualProtect(reinterpret_cast<void*>(site),replacement.size(),PAGE_EXECUTE_READWRITE,&before)) return false;
    memcpy(reinterpret_cast<void*>(site),replacement.data(),replacement.size());
    FlushInstructionCache(GetCurrentProcess(),reinterpret_cast<void*>(site),replacement.size());
    VirtualProtect(reinterpret_cast<void*>(site),replacement.size(),before,&ignored);
    return true;
}

static std::array<BYTE,5> Jump(uintptr_t at,void* destination) {
    std::array<BYTE,5> bytes{0xe9};
    const auto relative=reinterpret_cast<uintptr_t>(destination)-at-5;
    memcpy(bytes.data()+1,&relative,4);
    return bytes;
}

static bool Install() {
    const auto base=NativeFeatureWindows::Base();
    const auto direct=base+DirectSend,keyed=base+KeyedSend;
    const auto padlock=base+PadlockOpen,randomBox=base+RandomBoxOpen;
    constexpr std::array<BYTE,5> old{0x68,0xd0,0,0,0};
    constexpr std::array<BYTE,8> keyTail{0xc6,0x86,0xb0,0x02,0x00,0x00,0x01,0x5b};
    constexpr std::array<BYTE,4> directTail{0x5f,0x5e,0x5b,0xc3};
    constexpr std::array<BYTE,7> padlockOld{0x53,0x52,0xe8,0x4d,0xf7,0x0d,0x00};
    constexpr std::array<BYTE,7> randomBoxOld{0x53,0x52,0xe8,0x8d,0xf6,0x0d,0x00};
    std::array<BYTE,8> observedKey{};
    std::array<BYTE,4> observedDirect{};
    std::array<BYTE,7> observedPadlock{},observedRandomBox{};
    if (!Read(base+0x029a01d7,observedKey) || observedKey!=keyTail ||
        !Read(base+0x01a83104,observedDirect) || observedDirect!=directTail ||
        !Read(padlock,observedPadlock) || observedPadlock!=padlockOld ||
        !Read(randomBox,observedRandomBox) || observedRandomBox!=randomBoxOld) return false;
    directContinue=direct+5;
    directHandled=base+0x01a83104;
    keyedContinue=keyed+5;
    keyedHandled=base+0x029a01df;
    padlockContinue=padlock+padlockOld.size();
    padlockHandled=base+0x01a84bd4;
    randomBoxContinue=randomBox+randomBoxOld.size();
    randomBoxHandled=base+0x01a84c94;
    itemAt=base+ItemAt;

    struct Site {
        uintptr_t address;
        std::array<BYTE,5> expected;
        std::array<BYTE,5> change;
    };
    const Site sites[]{
        {direct,old,Jump(direct,reinterpret_cast<void*>(&OnDirectSend))},
        {keyed,old,Jump(keyed,reinterpret_cast<void*>(&OnKeyedSend))},
        {padlock,{0x53,0x52,0xe8,0x4d,0xf7},Jump(padlock,reinterpret_cast<void*>(&OnPadlockOpen))},
        {randomBox,{0x53,0x52,0xe8,0x8d,0xf6},Jump(randomBox,reinterpret_cast<void*>(&OnRandomBoxOpen))},
    };
    for (size_t index=0;index<_countof(sites);++index) {
        const auto& site=sites[index];
        if (ChangeSite(site.address,site.expected,site.change)) continue;
        while (index>0) {
            const auto& installed=sites[--index];
            ChangeSite(installed.address,installed.change,installed.expected);
        }
        return false;
    }
    return true;
}

static void Tick(bool receiverReady) {
#if !defined(ASSIST_TEST) && !defined(ASSIST_HARNESS) && !defined(ASSIST_INPUT_REGRESSION)
    if (!FeatureTown()) {
        current={};
        return;
    }
    if (!receiverReady) return;
    static const bool installed=[] {
        const bool okay=Install();
        Log(okay?"NATIVE_BOX_ENTRY early choice and submit actions installed":"NATIVE_BOX_ENTRY build identity mismatch");
        return okay;
    }();
    if (!installed || current.phase==Selection::Idle || current.phase==Selection::Choosing) return;
    if (GetTickCount64()>current.expires) {
        current={};
        Log("NATIVE_BOX_ENTRY request timed out");
    }
#endif
}
}
