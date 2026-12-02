#pragma once

namespace NativeFeatureWindows {
struct NativeLayoutString {
    uint32_t words[7];
};
static_assert(sizeof(NativeLayoutString)==28);

struct NativeLayoutChild {
    void* object;
    void* reference;
};


constexpr unsigned BuffCloseNotice=3;
constexpr unsigned SupervisionWindow=4;
constexpr unsigned Types[]{0,0x2bb,0x2bc,0x2b7,0x2d8};
constexpr const wchar_t* Layouts[]{
    nullptr,L"UI/CollectBox/CollectBox.xui",L"UI/BuffSwitching/BuffSwitchingWindow.xui",
    L"UI/BuffSwitching/BuffSwitchingClose.xui", L"UI/90US/Supervision.xui"
};
constexpr uintptr_t WindowVtable=0x039add64;
constexpr uintptr_t ManagerSlot=0x04189ac0;
constexpr uintptr_t StockFactoryTable=0x0284275c;
constexpr uintptr_t FactoryEmpty=0x02842749;
constexpr uintptr_t OpenFn=0x0278b220,CloseFn=0x0278ac20,FindFn=0x02788740;
constexpr uintptr_t AddToPoolFn=0x01837a50;
constexpr uintptr_t ActiveOffset=0xdc, PoolOffset=0x4c2c;
constexpr uintptr_t BytesPerType=20;
constexpr UINT CatalogMessage=WM_APP+0x672;

struct WindowVector {
    void* proxy;
    uintptr_t begin;
    uintptr_t end;
    uintptr_t limit;
};
static unsigned lastOpened=0;
static unsigned visiblePage=0,visibleRow=~0u;
static FeatureSnapshot collection;
static bool LogResult(const char* action,unsigned kind,bool okay);
static bool SetCatalogText(void* root,const wchar_t* id,const wchar_t* value);
static void CatalogText();
struct BeadClick {
    uint32_t id=0,theme=0,row=0;
    ULONGLONG at=0;
    POINT point{};
};
static BeadClick beadClick;
static ULONGLONG statusUntil=0;
static unsigned collectionHelp=0;
static uint64_t collectionClockAt=0;

static uintptr_t Base() {
    return reinterpret_cast<uintptr_t>(GetModuleHandleW(nullptr))-0x00400000;
}

static bool Enabled() {
    static const bool supported=[] {
        wchar_t path[MAX_PATH]{};
        const auto length=GetModuleFileNameW(nullptr,path,MAX_PATH);
        if (!length || length>=MAX_PATH) return false;
        const auto* name=wcsrchr(path,L'\\');
        if (!name || _wcsicmp(name+1,L"DFO.exe")!=0) return false;

        const auto module=reinterpret_cast<uintptr_t>(GetModuleHandleW(nullptr));
        IMAGE_DOS_HEADER dos{};
        IMAGE_NT_HEADERS32 pe{};
        if (!module || !Read(module,dos) || dos.e_magic!=IMAGE_DOS_SIGNATURE ||
            dos.e_lfanew<sizeof(dos) || dos.e_lfanew>4096 ||
            !Read(module+dos.e_lfanew,pe)) return false;
        // The unmodified self-hosted executable has a smaller final section.
        // Each native hook still validates its target instructions at runtime.
        const DWORD imageSize=pe.OptionalHeader.SizeOfImage;
        const bool supportedSize=imageSize==0x05325000 || imageSize==0x05327000;
        return pe.Signature==IMAGE_NT_SIGNATURE && pe.FileHeader.Machine==IMAGE_FILE_MACHINE_I386 &&
            pe.OptionalHeader.Magic==IMAGE_NT_OPTIONAL_HDR32_MAGIC &&
            pe.FileHeader.TimeDateStamp==0x5a67022c && supportedSize;
    }();
    return supported;
}

static bool MatchesObject(uintptr_t base,void* object) {
    uintptr_t vtable=0,root=0;
    return object && Read(reinterpret_cast<uintptr_t>(object),vtable) && vtable==base+WindowVtable &&
        Read(reinterpret_cast<uintptr_t>(object)+0x30,root) && root;
}

static void* Manager(uintptr_t base) {
    void* manager=nullptr;
    constexpr std::array<BYTE,10> openMark{0x55,0x8b,0xec,0x6a,0xff,0x68,0x48,0xbd,0x3e,0x03};
    constexpr std::array<BYTE,10> poolMark{0x55,0x8b,0xec,0x56,0x8b,0xf1,0x8b,0x46,0x08,0x57};
    std::array<BYTE,10> observed{};
    if (!Read(base+OpenFn,observed) || observed!=openMark ||
        !Read(base+AddToPoolFn,observed) || observed!=poolMark ||
        !Read(base+ManagerSlot,manager)) return nullptr;
    return manager;
}

static bool AvailableType(uintptr_t base,unsigned type) {
    uintptr_t factory=0;
    return Read(base+StockFactoryTable+type*sizeof(uintptr_t),factory) && factory==base+FactoryEmpty;
}

static void* Find(uintptr_t base,void* manager,unsigned type) {
    using Lookup=void*(__thiscall*)(void*,unsigned,unsigned);
    auto* object=reinterpret_cast<Lookup>(base+FindFn)(manager,type,0);
    return MatchesObject(base,object)?object:nullptr;
}

static void* Root(unsigned kind) {
    const auto base=Base();
    auto* manager=Manager(base);
    auto* object=manager?Find(base,manager,Types[kind]):nullptr;
    if (!object) return nullptr;
    BYTE visible=0;
    void* root=nullptr;
    const auto address=reinterpret_cast<uintptr_t>(object);
    if (!Read(address+0x100,visible) || !visible || !Read(address+0x30,root)) return nullptr;
    return root;
}

static bool Bounds(void* root,RECT& bounds,unsigned kind=0) {
    if (!root) return false;
    constexpr uintptr_t PopupRoot=0x03cee0ec;
    uintptr_t table=0;
    POINT origin{};
    SIZE content{};
    const auto address=reinterpret_cast<uintptr_t>(root);
    if (!Read(address,table) || table!=Base()+PopupRoot || !Read(address+0x4c,origin) ||
        !Read(address+0x3c,content)) return false;
    if (kind==SupervisionWindow) {
        // The compact XUI still reserves room for the native title and border.
        if (content.cx<675 || content.cx>750 || content.cy<360 || content.cy>455) {
            char line[96]{};
            sprintf_s(line,"NATIVE_FEATURE supervision invalid popup size=%ldx%ld",content.cx,content.cy);
            Log(line);
            return false;
        }
    } else if (kind==BuffCloseNotice ? (content.cx<120 || content.cx>175 || content.cy<85 || content.cy>145) :
        (content.cx<300 || content.cx>400 || content.cy<240 || content.cy>440)) return false;
    bounds={origin.x,origin.y,origin.x+content.cx,origin.y+content.cy};
    return true;
}

static bool ControlBounds(void* control,RECT& bounds,LONG maxWidth=400) {
    POINT origin{};
    SIZE size{};
    const auto address=reinterpret_cast<uintptr_t>(control);
    if (!control || !Read(address+0x4c,origin) || !Read(address+0x3c,size) ||
        size.cx<=0 || size.cy<=0 || size.cx>maxWidth || size.cy>440) return false;
    bounds={origin.x,origin.y,origin.x+size.cx,origin.y+size.cy};
    return true;
}

static void* WindowChild(void* root,const wchar_t* label) {
    return AdventureUI::Child(root,label);
}

static unsigned Page(void* root) {
    auto* control=WindowChild(root,L"302");
    unsigned page=0;
    if (AdventureUI::HasType(control,0x03cb1f94))
        Read(reinterpret_cast<uintptr_t>(control)+0x38c,page);
    return page==2?2:1;
}

static unsigned Row(void* root,bool configure) {
    auto* control=WindowChild(root,L"301");
    void* track=nullptr;
    if (!AdventureUI::HasType(control,AdventureUI::ScrollVtable) ||
        !Read(reinterpret_cast<uintptr_t>(control)+0x398,track) ||
        !AdventureUI::HasType(track,AdventureUI::ThumbVtable)) return 0;
    constexpr unsigned maxRows[]{0,3,1,1,2,2};
    const unsigned max=collection.box<=5?maxRows[collection.box]:0;
    if (configure && AdventureUI::Function<unsigned(__thiscall*)(void*)>(0x02ceafb0)(track)!=max)
        AdventureUI::Function<void(__thiscall*)(void*,unsigned)>(0x02cbbe50)(control,max);
    return std::min(max,AdventureUI::Function<unsigned(__thiscall*)(void*)>(0x02ceafa0)(track));
}

static const FeatureBead* AtVisibleSlot(unsigned index,unsigned row) {
    const unsigned expectedRow=row+index/3+1,expectedCol=index%3+1;
    const auto result=std::find_if(collection.beads.begin(),collection.beads.end(),
        [&](const FeatureBead& entry){return entry.row==expectedRow && entry.column==expectedCol;});
    return result==collection.beads.end()?nullptr:&*result;
}

static void* ItemControl(void* root,unsigned index) {
    wchar_t label[24]{};
    swprintf_s(label,L"cb_item_%u",index);
    auto* item=WindowChild(root,label);
    return AdventureUI::HasType(item,AdventureUI::ItemVtable)?item:nullptr;
}

static void UpdateItem(void* root,unsigned index,void* frame,const FeatureBead* bead) {
    auto* item=ItemControl(root,index);
    if (!item) return;
    RECT panel{},cell{};
    if (!bead || !Bounds(root,panel) || !ControlBounds(frame,cell)) {
        AdventureUI::Visible(item,false);
        return;
    }
    constexpr POINT iconOffset[]{{0,0},{17,17},{17,17},{11,14},{15,24},{14,17}};
    const POINT pos=iconOffset[collection.box];
    AdventureUI::Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0)(
        item,cell.left-panel.left+pos.x,cell.top-panel.top+pos.y);
    auto* id=reinterpret_cast<uint32_t*>(reinterpret_cast<uintptr_t>(item)+0x388);
    if (*id!=bead->id) {
        *id=bead->id;
        AdventureUI::Function<void(__thiscall*)(void*,void*)>(0x0141c6c0)(item,nullptr);
    }
    // The item's stock renderer expands the low byte into the sprite alpha.
    AdventureUI::Function<void(__thiscall*)(void*,uint32_t)>(0x01bc6d00)(
        item,bead->registered?255u:64u);
    AdventureUI::Visible(item,true);
}

static void ApplyTheme(void* root,bool complete) {
    const unsigned page=Page(root),row=Row(root,complete);
    if (!complete && page==visiblePage && row==visibleRow) return;
    const bool updateSlots=complete || row!=visibleRow;
    visiblePage=page;
    visibleRow=row;
    for (unsigned theme=1;theme<=5;++theme) {
        const bool active=collection.box==theme;
        const bool listed=page==(theme==1?2u:1u);
        wchar_t id[36]{};
        swprintf_s(id,L"cb_theme_%u",theme);
        auto* panel=WindowChild(root,id);
        AdventureUI::Visible(panel,active);
        swprintf_s(id,L"cb_back_%u",theme);
        AdventureUI::Visible(WindowChild(root,id),active);
        swprintf_s(id,L"cb_tab_normal_%u",theme);
        AdventureUI::Visible(WindowChild(root,id),listed && !active);
        swprintf_s(id,L"cb_tab_selected_%u",theme);
        AdventureUI::Visible(WindowChild(root,id),listed && active);
        if (!updateSlots) continue;
        for (unsigned index=0;index<9;++index) {
            const auto* bead=active?AtVisibleSlot(index,row):nullptr;
            swprintf_s(id,L"cb_slot_%u_%u",theme,index);
            auto* frame=WindowChild(panel?panel:root,id);
            AdventureUI::Visible(frame,bead!=nullptr);
            if (active) UpdateItem(root,index,frame,bead);
        }
        if (active)
            LogResult(complete?"theme controls":"row controls",1,true);
    }
    if (updateSlots && !collection.box) {
        for (unsigned index=0;index<9;++index)
            AdventureUI::Visible(ItemControl(root,index),false);
    }
}

static void ShowStatus(void* root,const wchar_t* text) {
    SetCatalogText(root,L"cb_status",text);
    statusUntil=GetTickCount64()+3500;
}

static void* HelpBoard(void* root,unsigned theme) {
    wchar_t name[24]{};
    swprintf_s(name,L"cb_help_%u",theme);
    return WindowChild(root,name);
}

static bool CollectionHelpIconBounds(void* root,RECT& button) {
    auto* control=WindowChild(root,L"501");
    POINT origin{};
    if (!control || !Read(reinterpret_cast<uintptr_t>(control)+0x4c,origin)) return false;
    button={origin.x,origin.y,origin.x+CollectionHelpArt::Width,origin.y+CollectionHelpArt::Height};
    return true;
}

static void UpdateCollectionHelp(void* root) {
    RECT panel{},button{};
    POINT cursor{};
    const bool hit=collection.box && GetForegroundWindow()==window && !NativeMenuVisible() &&
        Bounds(root,panel) && CollectionHelpIconBounds(root,button) &&
        CursorInCanvas(cursor) && Inside(button,cursor.x,cursor.y);
    const unsigned wanted=hit?collection.box:0;
    if (wanted==collectionHelp) return;
    if (collectionHelp) AdventureUI::Visible(HelpBoard(root,collectionHelp),false);
    collectionHelp=0;
    if (!wanted) return;
    auto* board=HelpBoard(root,wanted);
    RECT bounds{};
    if (!ControlBounds(board,bounds)) return;
    const int width=bounds.right-bounds.left,height=bounds.bottom-bounds.top;
    const int above=button.top+10-height;
    const int left=above<0?button.left-width-2:button.left-80;
    const int x=std::max(0,std::min(left,int(screenW)-width));
    const int y=std::max(0,above);
    AdventureUI::Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0)(board,x-panel.left,y-panel.top);
    AdventureUI::Visible(board,true);
    collectionHelp=wanted;
}

static bool CollectionHelpIcon(RECT& bounds,bool& hover) {
    if (!Enabled() || !FeatureTown()) return false;
    auto* root=Root(1);
    if (!root || !CollectionHelpIconBounds(root,bounds)) return false;
    hover=collectionHelp!=0;
    return true;
}

static void UpdateBuffSkillTip();
static void UpdateBuffHelp();
static void UpdateShortcutBuffState();
static void UpdateBuffBookHint();

static void Tick() {
    if (!Enabled()) return;
    UpdateShortcutBuffState();
    UpdateBuffBookHint();
    UpdateBuffHelp();
    UpdateBuffSkillTip();
    if (auto* root=Root(1)) {
        ApplyTheme(root,false);
        UpdateCollectionHelp(root);
        const auto now=static_cast<uint64_t>(time(nullptr));
        if (collectionClockAt && now>=collectionClockAt) {
            CatalogText();
            if (!collectionClockAt) {
                Lock lock;
                if (feature.kind==1 && !feature.busy) QueueFeature({32});
                else collectionClockAt=now+1;
            }
        }
        if (statusUntil && GetTickCount64()>=statusUntil) {
            SetCatalogText(root,L"cb_status",L"");
            statusUntil=0;
        }
    }
}

static bool SetCatalogText(void* root,const wchar_t* id,const wchar_t* value) {
    using Lookup=NativeLayoutChild*(__thiscall*)(void*,NativeLayoutChild*,const wchar_t*);
    using Release=void(__thiscall*)(NativeLayoutChild*);
    using SetText=void(__thiscall*)(void*,const wchar_t*);
    constexpr uintptr_t TextVtable=0x03ce2fbc;
    const auto base=Base();
    NativeLayoutChild child{};
    reinterpret_cast<Lookup>(base+0x02c84b50)(root,&child,id);
    uintptr_t table=0,setter=0;
    bool found=child.object && Read(reinterpret_cast<uintptr_t>(child.object),table) &&
        table==base+TextVtable && Read(table+0xe0,setter) && setter;
    if (found) reinterpret_cast<SetText>(setter)(child.object,value);
    reinterpret_cast<Release>(base+0x010a9b90)(&child);
    return found;
}

static void CatalogText() {
    auto* root=Root(1);
    if (!root) return;
    FeatureBox box{};
    std::array<int32_t,7> bonus{};
    std::wstring status;
    {
        Lock lock;
        if (feature.kind!=1) return;
        collection=feature.snapshot;
        status=feature.status;
        const auto it=std::find_if(collection.boxes.begin(),collection.boxes.end(),
            [&](const FeatureBox& entry){return entry.id==collection.box;});
        if (it!=collection.boxes.end()) { box=*it; bonus=collection.collectionBonus; }
    }
    ApplyTheme(root,true);
    wchar_t effects[112]{},expiry[64]{};
    collectionClockAt=0;
    if (box.id) {
        const auto now=static_cast<uint64_t>(time(nullptr));
        if (box.expires>now) {
            if (std::any_of(bonus.begin(),bonus.end(),[](int32_t value){return value!=0;})) {
                if (box.id==1)
                    swprintf_s(effects,L"力量 +%d、 智力 +%d、 体力 +%d、 精神 +%d",bonus[0],bonus[1],bonus[2],bonus[3]);
                else
                    swprintf_s(effects,L"物理、魔法攻击力 +%d、 独立攻击力 +%d",bonus[4],bonus[6]);
            }
            const auto remaining=box.expires-now;
            const auto hours=remaining/3600;
            collectionClockAt=now+std::min(remaining,remaining%3600+1);
            swprintf_s(expiry,L"有效期限还剩%llu天 %llu小时",hours/24,hours%24);
        } else {
            swprintf_s(expiry,L"收集箱的使用期限已结束");
        }
    }
    const bool nameSet=SetCatalogText(root,L"401",box.name.c_str());
    const bool effectsSet=SetCatalogText(root,L"402",effects);
    const bool expirySet=SetCatalogText(root,L"403",expiry);
    if (status.empty() || status==L"正在读取…") SetCatalogText(root,L"cb_status",L"");
    else ShowStatus(root,status.c_str());
    if (box.id && nameSet && effectsSet && expirySet) Log("NATIVE_FEATURE collection catalog applied");
}

#include "native_buff_registration.h"

static void* Create(uintptr_t base,void* manager,unsigned kind) {
    using Heap=void*(__cdecl*)(size_t);
    using StringCtor=NativeLayoutString*(__thiscall*)(NativeLayoutString*,const wchar_t*);
    using WindowCtor=void*(__thiscall*)(void*,void*,unsigned,NativeLayoutString,uint32_t);
    using Delete=void*(__thiscall*)(void*,unsigned);
    using Type=unsigned(__thiscall*)(void*);
    constexpr std::array<BYTE,12> ctorMark{0x55,0x8b,0xec,0x6a,0xff,0x68,0x26,0xe0,0x38,0x03,0x64,0xa1};
    std::array<BYTE,12> observed{};
    uintptr_t typeGetter=0, destroy=0;
    if (!Read(base+0x01ec5b50,observed) || observed!=ctorMark ||
        !Read(base+WindowVtable+0x80,typeGetter) || !typeGetter ||
        !Read(base+WindowVtable+8,destroy) || destroy!=base+0x014f7890) return nullptr;
    void* storage=reinterpret_cast<Heap>(base+0x02c72360)(0x1a0);
    if (!storage) return nullptr;
    NativeLayoutString name{};
    reinterpret_cast<StringCtor>(base+0x00471490)(&name,Layouts[kind]);
    void* object=reinterpret_cast<WindowCtor>(base+0x01ec5b50)(storage,manager,Types[kind],name,0);
    void* root=nullptr;
    RECT content{};
    if (object==storage && MatchesObject(base,object) &&
        Read(reinterpret_cast<uintptr_t>(object)+0x30,root) &&
        reinterpret_cast<Type>(typeGetter)(object)==Types[kind]) {
        if (Bounds(root,content,kind) &&
            (kind!=BuffCloseNotice || (WindowChild(root,L"bf_yes") && WindowChild(root,L"bf_no"))))
            return object;
        if (kind==BuffCloseNotice) {
            SIZE size{};
            const auto address=reinterpret_cast<uintptr_t>(root);
            uintptr_t table=0;
            Read(address,table);
            Read(address+0x3c,size);
            char line[128]{};
            sprintf_s(line,"NATIVE_FEATURE buff-close-notice root vtable=%08lx size=%ldx%ld controls=%u",
                      static_cast<unsigned long>(table-base),size.cx,size.cy,
                      unsigned(WindowChild(root,L"bf_yes")!=nullptr)+unsigned(WindowChild(root,L"bf_no")!=nullptr));
            Log(line);
        }
    }
    if (object==storage) reinterpret_cast<Delete>(destroy)(object,1);
    return nullptr;
}

static bool LogResult(const char* action,unsigned kind,bool okay) {
    char line[120]{};
    const char* name=kind==1?"collection":kind==2?"buff":
        kind==SupervisionWindow?"supervision":"buff-close-notice";
    sprintf_s(line,"NATIVE_FEATURE %s %s %s",name,action,okay?"ok":"failed");
    Log(line);
    return okay;
}

static bool Open(unsigned kind) {
    const auto base=Base();
    auto* manager=Manager(base);
    const unsigned type=Types[kind];
    if (!manager || !AvailableType(base,type)) return LogResult("type",kind,false);
    const auto start=reinterpret_cast<uintptr_t>(manager)+BytesPerType*type;
    WindowVector active{},pool{};
    if (!Read(start+ActiveOffset,active) || !Read(start+PoolOffset,pool) ||
        !active.proxy || !pool.proxy || active.end!=active.begin || pool.end<pool.begin ||
        pool.end-pool.begin>sizeof(void*)) return LogResult("pool guard",kind,false);
    if (pool.end==pool.begin) {
        auto* object=Create(base,manager,kind);
        if (!object) return LogResult("new",kind,false);
        using Push=void(__thiscall*)(void*,void* const*);
        reinterpret_cast<Push>(base+AddToPoolFn)(reinterpret_cast<void*>(start+PoolOffset),&object);
    } else {
        void* pooled=nullptr;
        if (!Read(pool.begin,pooled) || !MatchesObject(base,pooled)) return LogResult("reuse guard",kind,false);
    }
    using OpenWindow=void*(__thiscall*)(void*,unsigned,uintptr_t,uintptr_t);
    void* opened=reinterpret_cast<OpenWindow>(base+OpenFn)(manager,type,0,0);
    bool shown=MatchesObject(base,opened) && Find(base,manager,type)==opened;
    if (shown && kind==BuffCloseNotice) {
        auto* root=Root(kind);
        RECT content{};
        if (Bounds(root,content,kind)) {
            const auto x=(static_cast<LONG>(screenW)-(content.right-content.left))/2;
            const auto y=(static_cast<LONG>(screenH)-(content.bottom-content.top))/2-7;
            AdventureUI::Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0)(root,x,y);
        }
    }
    if (shown && (kind==1 || kind==2)) {
        lastOpened=kind;
        if (kind==1) {
            beadClick={};
            statusUntil=0;
            collectionHelp=0;
            if (auto* root=Root(1)) {
                for (unsigned theme=1;theme<=5;++theme) AdventureUI::Visible(HelpBoard(root,theme),false);
            }
            {
                Lock lock;
                if (feature.kind) CloseFeature();
                OpenFeature(1);
            }
            CatalogText();
        } else {
            OpenBuff();
        }
    }
    return LogResult("open",kind,shown);
}

static bool Close(unsigned kind) {
    const auto base=Base();
    auto* manager=Manager(base);
    const unsigned type=Types[kind];
    if (!manager || !Find(base,manager,type)) return false;
    if (kind==2) {
        Close(BuffCloseNotice);
        CloseBuffSkillTip(manager);
        if (auto* root=Root(2)) {
            HideBuffSkills(root);
            AdventureUI::Visible(WindowChild(root,L"controlHelpTooltip"),false);
        }
        buffHelpVisible=false;
        SetBuffAdding(false);
    } else if (kind==1) {
        if (auto* root=Root(1); root && collectionHelp)
            AdventureUI::Visible(HelpBoard(root,collectionHelp),false);
        collectionHelp=0;
    }
    using CloseWindow=void(__thiscall*)(void*,unsigned,int,unsigned);
    reinterpret_cast<CloseWindow>(base+CloseFn)(manager,type,-1,1);
    if (kind==1) {
        Lock lock;
        if (feature.kind==1) CloseFeature();
    } else if (kind==2) {
        Lock lock;
        buffTabs=nullptr;
        buff={};
    }
    if (lastOpened==kind) lastOpened=0;
    return LogResult("close",kind,true);
}

static bool RequestBuffClose(void* root) {
    if (buff.kind!=2 || buff.skills.empty() || buff.pages[0].skill || buff.pages[1].skill)
        return Close(2);
    SetBuffAdding(false);
    CloseBuffSkillTip(Manager(Base()));
    if (!Open(BuffCloseNotice)) BuffStatus(root,L"未选择技能时，不会适用Buff强化效果。");
    return true;
}

static void Toggle(unsigned kind,bool systemMenu) {
    const auto base=Base();
    auto* manager=Manager(base);
    if (!manager) return;
    if (systemMenu) {
        using CloseWindow=void(__thiscall*)(void*,unsigned,int,unsigned);
        reinterpret_cast<CloseWindow>(base+CloseFn)(manager,0x389,-1,0);
    }
    if (kind==2) {
        if (auto* root=Root(2)) {
            RequestBuffClose(root);
            return;
        }
        if (!BuffBookCanOpen()) return;
    }
    if (!Close(kind)) Open(kind);
}

static bool Escape() {
    if (NativeMenuVisible()) return false;
    if (Root(BuffCloseNotice)) return Close(BuffCloseNotice);
    if (lastOpened==1 && Close(1)) return true;
    if (auto* root=Root(2)) {
        if (addingBuffEquipment) {
            SetBuffAdding(false);
            BuffText(0);
            return true;
        }
        return RequestBuffClose(root);
    }
    return Close(1);
}

static bool ClickBead(void* root,POINT click) {
    if (!collection.box) return false;
    ApplyTheme(root,false);
    for (unsigned index=0;index<9;++index) {
        const auto* bead=AtVisibleSlot(index,visibleRow);
        auto* control=ItemControl(root,index);
        RECT hit{};
        if (!bead || !ControlBounds(control,hit) || !Inside(hit,click.x,click.y)) continue;
        const auto box=std::find_if(collection.boxes.begin(),collection.boxes.end(),
            [](const FeatureBox& entry){return entry.id==collection.box;});
        if (box!=collection.boxes.end() && box->expires<=static_cast<uint64_t>(time(nullptr))) {
            beadClick={};
            ShowStatus(root,L"收集箱的使用期限已结束");
            return true;
        }
        if (bead->registered || bead->source==NoInventorySlot) {
            beadClick={};
            ShowStatus(root,bead->registered?L"已登记":L"背包中暂无该道具");
            return true;
        }
        const auto now=GetTickCount64();
        if (beadClick.id==bead->id && beadClick.theme==collection.box && beadClick.row==visibleRow &&
            now-beadClick.at<=GetDoubleClickTime() &&
            abs(click.x-beadClick.point.x)<=4 && abs(click.y-beadClick.point.y)<=4) {
            beadClick={};
            Lock lock;
            if (feature.kind==1 && !feature.busy && feature.snapshot.box==collection.box) {
                QueueFeature({34,collection.box,bead->source,bead->id});
                ShowStatus(root,L"正在登记…");
            }
            return true;
        }
        beadClick={bead->id,collection.box,visibleRow,now,click};
        ShowStatus(root,L"双击登记（消耗 1 个）");
        return true;
    }
    beadClick={};
    return false;
}

static bool ClickWindow(POINT click) {
    if (auto* notice=Root(BuffCloseNotice)) {
        RECT area{};
        if (BuffControlHit(WindowChild(notice,L"bf_yes"),click)) {
            Close(2);
        } else if (BuffControlHit(WindowChild(notice,L"bf_no"),click) ||
            (Bounds(notice,area,BuffCloseNotice) &&
             Inside({area.right-12,area.top-20,area.right+5,area.top-3},click.x,click.y))) {
            Close(BuffCloseNotice);
        }
        return true;
    }
    if (NativeMenuVisible()) return false;
    const unsigned order[]{lastOpened==1?1u:2u,lastOpened==1?2u:1u};
    for (const unsigned kind:order) {
        auto* root=Root(kind);
        RECT inner{};
        if (!Bounds(root,inner)) continue;
        const RECT outer{inner.left-11,inner.top-(kind==1?13:22),
                         inner.right+9,inner.bottom+13};
        if (!Inside(outer,click.x,click.y)) continue;
        const RECT button{inner.right-12,inner.top-(kind==1?12:20),
                          inner.right+5,inner.top+(kind==1?7:-3)};
        if (Inside(button,click.x,click.y)) return kind==2?RequestBuffClose(root):Close(kind);
        lastOpened=kind;
        if (kind==2) {
            RECT confirm{};
            if (ControlBounds(WindowChild(root,L"CloseButton"),confirm) &&
                Inside(confirm,click.x,click.y)) return RequestBuffClose(root);
            return ClickBuff(root,click);
        }
        const bool firstPage=Page(root)==1;
        const unsigned count=firstPage?4:1;
        for (unsigned i=0;i<count;++i) {
            wchar_t label[4]{};
            swprintf_s(label,L"%u",i+1);
            RECT target{};
            const auto theme=firstPage?5-i:1;
            wchar_t art[28]{};
            swprintf_s(art,L"cb_tab_normal_%u",theme);
            if (WindowChild(root,art) && ControlBounds(WindowChild(root,label),target) &&
                Inside(target,click.x,click.y)) {
                beadClick={};
                Lock lock;
                if (feature.kind==1) CollectionTheme(theme);
                return true;
            }
        }
        return ClickBead(root,click);
    }
    return false;
}
} // namespace NativeFeatureWindows
