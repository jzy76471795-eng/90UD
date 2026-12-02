#pragma once

// This header is included inside NativeFeatureWindows after the common XUI helpers.
static FeatureSnapshot buff;
static bool addingBuffEquipment=false;
static bool buffHelpVisible=false;
static bool buffAddHintVisible=false;
static HCURSOR previousBuffCursor=nullptr;
static unsigned buffPage=1;
static void* buffTabs=nullptr;
struct ShownBuffSkill {
    std::wstring name;
    void* icon;
    unsigned id;
    unsigned level;
    int levelDelta;
    bool mastered;
    bool selected;
};
static std::vector<ShownBuffSkill> shownBuffSkills;

static bool BuffPointer(POINT& point) {
    if (GetForegroundWindow()!=window || NativeMenuVisible() || !FeatureTown() || Root(BuffCloseNotice) ||
        !CursorInCanvas(point)) return false;
    RECT collectionBounds{};
    return lastOpened!=1 || !Bounds(Root(1),collectionBounds) ||
        !Inside(collectionBounds,point.x,point.y);
}

static void UpdateBuffHelp() {
    auto* root=Root(2);
    if (!root) {
        buffHelpVisible=false;
        buffAddHintVisible=false;
        return;
    }
    RECT button{};
    POINT cursor{};
    const bool inside=BuffPointer(cursor);
    const bool visible=inside &&
        ControlBounds(WindowChild(root,L"SwitchingToolTip"),button) &&
        Inside(button,cursor.x,cursor.y);
    if (visible!=buffHelpVisible) {
        AdventureUI::Visible(WindowChild(root,L"controlHelpTooltip"),visible);
        AdventureUI::Visible(WindowChild(root,L"bf_status"),!visible);
        for (const auto& skill:shownBuffSkills) AdventureUI::Visible(skill.icon,!visible);
        buffHelpVisible=visible;
    }
    const bool hint=inside && buff.kind==2 && buff.pages[buffPage-1].skill &&
        ControlBounds(WindowChild(root,L"EquipmentRegister"),button) &&
        Inside(button,cursor.x,cursor.y);
    if (hint!=buffAddHintVisible) {
        AdventureUI::Visible(WindowChild(root,L"bf_add_hint"),hint);
        buffAddHintVisible=hint;
    }
}

static HCURSOR BuffAddingCursor() {
    static const HCURSOR cursor=[] {
        wchar_t path[MAX_PATH]{};
        const DWORD length=GetModuleFileNameW(nullptr,path,MAX_PATH);
        if (!length || length>=MAX_PATH) return static_cast<HCURSOR>(nullptr);
        auto* slash=wcsrchr(path,L'\\');
        if (!slash || wcscpy_s(slash+1,MAX_PATH-(slash+1-path),L"Cursor\\register2.ani"))
            return static_cast<HCURSOR>(nullptr);
        // The 32px variant in this original ANI says "提示". CN uses its 48px "添加" variant.
        return static_cast<HCURSOR>(LoadImageW(nullptr,path,IMAGE_CURSOR,48,48,LR_LOADFROMFILE));
    }();
    return cursor;
}

static bool ApplyBuffAddingCursor() {
    if (!addingBuffEquipment || !Root(2)) return false;
    POINT cursor{};
    if (!BuffPointer(cursor)) return false;
    const auto image=BuffAddingCursor();
    if (!image) return false;
    if (GetCursor()!=image) previousBuffCursor=SetCursor(image);
    return true;
}

static void SetBuffAdding(bool enabled) {
    if (addingBuffEquipment==enabled) return;
    addingBuffEquipment=enabled;
    if (enabled) {
        ApplyBuffAddingCursor();
    } else if (const auto image=BuffAddingCursor(); image && GetCursor()==image) {
        SetCursor(previousBuffCursor);
        PostMessageW(window,WM_SETCURSOR,reinterpret_cast<WPARAM>(window),MAKELPARAM(HTCLIENT,WM_MOUSEMOVE));
    }
}

static void HideBuffSkills(void* root) {
    for (const auto& skill:shownBuffSkills)
        AdventureUI::Visible(WindowChild(root,skill.name.c_str()),false);
    shownBuffSkills.clear();
}

struct BuffSkillFrame {
    RECT bounds;
    unsigned level;
    bool mastered;
    bool selected;
};

static void ReadBuffFrames(std::vector<BuffSkillFrame>& frames) {
    frames.clear();
    if (!Enabled() || !FeatureTown() || shownBuffSkills.empty() || buffHelpVisible || !Root(2)) return;
    frames.reserve(shownBuffSkills.size());
    for (const auto& skill:shownBuffSkills) {
        RECT icon{};
        if (!ControlBounds(skill.icon,icon)) continue;
        const int x=icon.left-(skill.selected?5:4),y=icon.top-(skill.selected?4:3);
        frames.push_back({{x,y,x+(skill.selected?38:36),y+(skill.selected?50:48)},
                          skill.level,skill.mastered,skill.selected});
    }
}

constexpr unsigned BuffSkillTipType=0x24f, BuffSkillTipMode=10;
constexpr uintptr_t BuffSkillTipVtable=0x03972cf4, BuffSkillTipAnchor=0x019b9a50;
constexpr uintptr_t LocalCharacterSlot=0x04294ce8, SkillLookup=0x01cbdeb0;
constexpr uintptr_t WornItemLookup=0x01cbc2a0;
constexpr uintptr_t WornSlotsOffset=0x2f24;
constexpr uintptr_t ShortcutTipCalls[]{0x018381eb,0x0280dada};
constexpr uintptr_t ShortcutBadgeCall=0x01e5a180;
constexpr uintptr_t LearnedSkillLevel=0x01e475b0;
constexpr uintptr_t SkillTipModeSlot=0x04115d80, SkillTipDataSlot=0x04174ee8;
static void* buffSkillTip=nullptr;
static void* buffSkillTipData=nullptr;
static int buffSkillTipDelta=0;
static RECT buffSkillTipBounds{};
static uintptr_t shortcutBuffActor=0;
static ULONGLONG shortcutBuffRetry=0;
static ULONGLONG shortcutOwnershipRefresh=0;
struct ShortcutBuffLevel {
    void* skill = nullptr;
    int delta = 0;

    bool operator!=(const ShortcutBuffLevel& other) const {
        return skill!=other.skill || delta!=other.delta;
    }
};
static std::array<ShortcutBuffLevel,2> shortcutBuffLevels{};
static std::array<uintptr_t,27> shortcutWornItems{};
static bool shortcutWornItemsKnown=false;
static unsigned buffBookLevel=0;

static bool BuffBookCanOpen() { return buffBookLevel>=70; }

static bool BuffBookHovered() {
    POINT cursor{};
    return BuffPointer(cursor) && FeatureEntryHit(cursor,false)==2;
}

static bool nativeBuffBookReady=false;

static void UpdateBuffBookHint() {
    POINT origin{};
    uintptr_t inventory=0;
    int tab=-1;
    if (!FeatureInventoryOrigin(origin,-1,&inventory,&tab)) {
        nativeBuffBookReady=false;
        return;
    }
    auto* root=reinterpret_cast<void*>(inventory);
    const bool hover=tab==0 && BuffBookHovered();
    const wchar_t* ids[]{L"bf_book_entry_0",L"bf_book_entry_1",L"bf_book_entry_2",L"bf_book_entry_3"};
    void* icons[]{WindowChild(root,ids[0]),WindowChild(root,ids[1]),
                  WindowChild(root,ids[2]),WindowChild(root,ids[3])};
    nativeBuffBookReady=std::all_of(std::begin(icons),std::end(icons),[](void* icon){return icon!=nullptr;});
    if (nativeBuffBookReady) {
        auto* buff=Root(2);
        const int active=tab!=0 ? -1 : !BuffBookCanOpen() ? 3 : buff ? 2 : hover ? 1 : 0;
        for (int index=0;index<_countof(icons);++index) {
            BYTE visible=0;
            const bool show=index==active;
            if (Read(reinterpret_cast<uintptr_t>(icons[index])+0x30,visible) && (visible!=0)!=show)
                AdventureUI::Visible(icons[index],show);
        }
    }
    auto* hint=WindowChild(root,L"bf_book_level_tip");
    if (!hint) return;
    const bool showHint=buffBookLevel && !BuffBookCanOpen() && hover;
    BYTE visible=0;
    if (Read(reinterpret_cast<uintptr_t>(hint)+0x30,visible) && (visible!=0)!=showHint)
        AdventureUI::Visible(hint,showHint);
}

static uintptr_t CurrentBuffActor() {
    uintptr_t actor=0;
    if (FeatureTown()) Read(Base()+LocalCharacterSlot,actor);
    return actor;
}

static void* FindSkillTip(void* manager) {
    using Lookup=void*(__thiscall*)(void*,unsigned,unsigned);
    return AdventureUI::Function<Lookup>(FindFn)(manager,BuffSkillTipType,0);
}

static bool OwnsBuffSkillTip(void* manager) {
    uintptr_t skill=0;
    unsigned mode=0;
    return buffSkillTip && FindSkillTip(manager)==buffSkillTip &&
        Read(Base()+SkillTipModeSlot,mode) && mode==BuffSkillTipMode &&
        Read(Base()+SkillTipDataSlot,skill) && skill==reinterpret_cast<uintptr_t>(buffSkillTipData);
}

static void CloseBuffSkillTip(void* manager) {
    if (manager && OwnsBuffSkillTip(manager)) {
        using CloseWindow=void(__thiscall*)(void*,unsigned,int,unsigned);
        AdventureUI::Function<CloseWindow>(CloseFn)(manager,BuffSkillTipType,-1,0);
    }
    buffSkillTip=nullptr;
    buffSkillTipData=nullptr;
}

static RECT BuffSkillTipRect() {
    RECT result{};
    if (!buffSkillTip || !AdventureUI::HasType(buffSkillTip,BuffSkillTipVtable)) return result;
    const auto tip=reinterpret_cast<uintptr_t>(buffSkillTip);
    uintptr_t root=0,layout=0;
    POINT origin{};
    SIZE units{};
    BYTE shown=0;
    if (Read(tip+0x100,shown) && shown &&
        Read(tip+0x30,root) && root && Read(root+0x4c,origin) &&
        Read(tip+4,layout) && layout && Read(layout+0x24,units) &&
        units.cx>0 && units.cx<=100 && units.cy>0 && units.cy<=100) {
        // The native tooltip sizes its border using 12-pixel columns and 13-pixel lines.
        result={origin.x,origin.y,origin.x+units.cx*12+12,origin.y+units.cy*13+12};
    }
    return result;
}

static void* NativeBuffSkill(unsigned id) {
    uintptr_t character=0,table=0,lookup=0;
    if (id>511 || !Read(Base()+LocalCharacterSlot,character) || !character ||
        !Read(character,table) || !table ||
        !Read(table+0xb34,lookup) || lookup!=Base()+SkillLookup) return nullptr;
    using FindSkill=void*(__thiscall*)(void*,unsigned,bool);
    return reinterpret_cast<FindSkill>(lookup)(reinterpret_cast<void*>(character),id,true);
}

static int NativeBuffLearnedLevel(void* skill,unsigned index=0) {
    constexpr std::array<BYTE,12> mark{
        0x55,0x8b,0xec,0x8b,0x45,0x08,0x83,0xf8,0x01,0x77,0x77,0x8d};
    std::array<BYTE,mark.size()> getter{};
    if (!AdventureUI::HasType(skill,0x039a8588) || !Read(Base()+LearnedSkillLevel,getter) || getter!=mark) return -1;
    using Getter=int(__thiscall*)(void*,unsigned);
    return AdventureUI::Function<Getter>(LearnedSkillLevel)(skill,index);
}

class BuffPreviewLevel {
public:
    BuffPreviewLevel(void* skill,int delta):skill(skill) {
        if (!delta) return;
        constexpr std::array<BYTE,9> setterMark{0x55,0x8b,0xec,0x8b,0x45,0x08,0x83,0xf8,0x01};
        std::array<BYTE,setterMark.size()> setter{};
        if (!Read(Base()+0x01e47510,setter) || setter!=setterMark) return;
        learned={NativeBuffLearnedLevel(skill),NativeBuffLearnedLevel(skill,1)};
        if (learned[0]<1 || learned[0]>255 || learned[1]<0 || learned[1]>255) return;
        set=AdventureUI::Function<Setter>(0x01e47510);
        set(skill,0,std::clamp(learned[0]+delta,1,255));
        set(skill,1,std::clamp((learned[1]>0?learned[1]:learned[0])+delta,1,255));
    }

    ~BuffPreviewLevel() {
        if (!set) return;
        set(skill,1,learned[1]);
        set(skill,0,learned[0]);
    }

private:
    using Setter=void(__thiscall*)(void*,unsigned,int);
    void* skill;
    std::array<int,2> learned{};
    Setter set=nullptr;
};

static ShortcutBuffLevel FindShortcutBuffLevel(void* skill) {
    if (skill && CurrentBuffActor()==shortcutBuffActor) {
        for (const auto& level:shortcutBuffLevels)
            if (level.skill==skill) return level;
    }
    return {};
}

static int __fastcall DrawShortcutBuffLevel(void* skill,void*,unsigned index) {
    using Getter=int(__thiscall*)(void*,unsigned);
    const int level=AdventureUI::Function<Getter>(LearnedSkillLevel)(skill,index);
    const int delta=FindShortcutBuffLevel(skill).delta;
    return level>0 && delta?std::clamp(level+delta,1,255):level;
}

static bool ReadShortcutWornItems(uintptr_t actor,std::array<uintptr_t,27>& worn) {
    uintptr_t table=0,lookup=0;
    return actor && Read(actor,table) && table &&
        Read(table+0xac0,lookup) && lookup==Base()+WornItemLookup &&
        Read(actor+WornSlotsOffset,worn);
}

static void RefreshShortcutBuffLevels(uintptr_t actor) {
    struct SelectedSkill {
        unsigned id = 0;
        int delta = 0;
    };
    std::array<SelectedSkill,2> selected{};
    std::array<uintptr_t,27> worn{};
    const bool known=ReadShortcutWornItems(actor,worn);
    const ULONGLONG now=GetTickCount64();
    const bool checkBookUnlock=actor && buffBookLevel && !BuffBookCanOpen() && BuffBookHovered();
    bool changed=false;
    {
        Lock lock;
        const auto& state=buffFeature.snapshot;
        if (actor!=shortcutBuffActor) {
            shortcutBuffActor=actor;
            shortcutBuffRetry=0;
            shortcutOwnershipRefresh=now+15000;
            shortcutWornItemsKnown=false;
            CloseFeature(buffFeature);
            buffFeature.snapshot={};
        }
        if (known) {
            if (shortcutWornItemsKnown && worn!=shortcutWornItems) {
                ++buffFeature.equipmentRevision;
                shortcutBuffRetry=0;
                changed=true;
            }
            shortcutWornItems=worn;
            shortcutWornItemsKnown=true;
        }
        const bool upToDate=state.kind==2 &&
            buffFeature.snapshotEquipmentRevision==buffFeature.equipmentRevision;
        buffBookLevel=actor && state.kind==2?state.roleLevel:0;
        bool hasSelectedSkill=false;
        if (actor && upToDate) {
            for (unsigned index=0;index<state.pages.size();++index) {
                const auto& page=state.pages[index];
                const unsigned skillId=page.skill;
                if (!skillId) continue;
                hasSelectedSkill=true;
                if (page.registered.empty()) continue;
                const auto entry=std::find_if(state.skills.begin(),state.skills.end(),
                    [skillId](const auto& item){return item.id==skillId;});
                if (entry!=state.skills.end()) {
                    selected[index]={skillId,std::clamp(entry->levelDelta,-255,255)};
                }
            }
        }
        if (actor && !buffFeature.busy && !addingBuffEquipment && now>=shortcutBuffRetry &&
            (!upToDate || checkBookUnlock || (hasSelectedSkill && now>=shortcutOwnershipRefresh))) {
            buffFeature.kind=2;
            QueueFeature({35},buffFeature);
            shortcutBuffRetry=now+3000;
            shortcutOwnershipRefresh=now+15000;
        }
    }
    bool levelChanged=false;
    for (unsigned index=0;index<selected.size();++index) {
        const auto [skillId,delta]=selected[index];
        void* skill=delta?NativeBuffSkill(skillId):nullptr;
        const ShortcutBuffLevel level=skill?ShortcutBuffLevel{skill,delta}:ShortcutBuffLevel{};
        levelChanged|=shortcutBuffLevels[index]!=level;
        shortcutBuffLevels[index]=level;
    }
    if (actor && (changed || levelChanged)) {
        uintptr_t skill=0;
        unsigned mode=0;
        auto* manager=Manager(Base());
        if (manager && Read(Base()+SkillTipModeSlot,mode) && mode<=1 &&
            Read(Base()+SkillTipDataSlot,skill) && skill && FindSkillTip(manager)) {
            using CloseWindow=void(__thiscall*)(void*,unsigned,int,unsigned);
            AdventureUI::Function<CloseWindow>(CloseFn)(manager,BuffSkillTipType,-1,0);
        }
    }
}

static void* __fastcall OpenShortcutSkillTip(void* manager,void*,unsigned type,void* skill,unsigned mode) {
    using OpenWindow=void*(__thiscall*)(void*,unsigned,void*,unsigned);
    const int delta=type==BuffSkillTipType && mode<=1?FindShortcutBuffLevel(skill).delta:0;
    BuffPreviewLevel projected(skill,delta);
    auto* tip=AdventureUI::Function<OpenWindow>(OpenFn)(manager,type,skill,mode);
    if (delta && tip) LogResult("shortcut projected skill tooltip",2,true);
    return tip;
}

static bool PatchShortcutCall(uintptr_t call,uintptr_t destination,uintptr_t replacement) {
    const auto site=Base()+call;
    std::array<BYTE,5> original{};
    if (!Read(site,original) || original[0]!=0xe8) return false;
    uint32_t previous=0;
    memcpy(&previous,original.data()+1,sizeof(previous));
    if (site+original.size()+previous!=Base()+destination) return false;
    const auto next=static_cast<uint32_t>(replacement-site-original.size());
    DWORD protection=0;
    auto* address=reinterpret_cast<BYTE*>(site);
    if (!VirtualProtect(address,original.size(),PAGE_EXECUTE_READWRITE,&protection)) return false;
    memcpy(address+1,&next,sizeof(next));
    FlushInstructionCache(GetCurrentProcess(),address,original.size());
    DWORD ignored=0;
    VirtualProtect(address,original.size(),protection,&ignored);
    return true;
}

static void UpdateShortcutBuffState() {
    static bool attempted=false;
    if (!attempted) {
        attempted=true;
        bool tipHooked=false;
        for (const auto call:ShortcutTipCalls)
            if (PatchShortcutCall(call,OpenFn,reinterpret_cast<uintptr_t>(&OpenShortcutSkillTip))) tipHooked=true;
        LogResult("shortcut skill tooltip hook",2,tipHooked);
        LogResult("shortcut badge level hook",2,PatchShortcutCall(
            ShortcutBadgeCall,LearnedSkillLevel,reinterpret_cast<uintptr_t>(&DrawShortcutBuffLevel)));
    }
    RefreshShortcutBuffLevels(CurrentBuffActor());
}

static const char* lastBuffTipResult=nullptr;
static void BuffTipResult(const char* outcome) {
    if (lastBuffTipResult==outcome) return;
    lastBuffTipResult=outcome;
    LogResult(outcome,2,true);
}

static void UpdateBuffSkillTip() {
    auto* manager=Manager(Base());
    if (!manager) return;
    POINT cursor{};
    RECT bounds{};
    const ShownBuffSkill* hovered=nullptr;
    if (!buffHelpVisible && !addingBuffEquipment && Root(2) && BuffPointer(cursor)) {
        for (const auto& skill:shownBuffSkills) {
            if (!ControlBounds(skill.icon,bounds)) continue;
            const RECT hit{bounds.left-4,bounds.top-3,bounds.right+4,bounds.bottom+17};
            if (!Inside(hit,cursor.x,cursor.y)) continue;
            hovered=&skill;
            break;
        }
    }
    void* skill=hovered?NativeBuffSkill(hovered->id):nullptr;
    if (!hovered) {
        lastBuffTipResult=nullptr;
    } else if (!skill) {
        BuffTipResult("native skill unavailable");
    }
    if (!skill) {
        if (buffSkillTip) CloseBuffSkillTip(manager);
        return;
    }
    const int delta=hovered->levelDelta;
    if (skill==buffSkillTipData && delta==buffSkillTipDelta && OwnsBuffSkillTip(manager) &&
        EqualRect(&bounds,&buffSkillTipBounds)) return;
    if (buffSkillTip) CloseBuffSkillTip(manager);
    using OpenWindow=void*(__thiscall*)(void*,unsigned,void*,unsigned);
    BuffPreviewLevel projected(skill,delta);
    auto* tip=AdventureUI::Function<OpenWindow>(OpenFn)(manager,BuffSkillTipType,skill,BuffSkillTipMode);
    if (!AdventureUI::HasType(tip,BuffSkillTipVtable)) {
        BuffTipResult(tip?"skill tooltip type mismatch":"skill tooltip open returned no window");
        return;
    }
    using Position=void(__thiscall*)(void*,int,int,int,int);
    AdventureUI::Function<Position>(BuffSkillTipAnchor)(
        tip,bounds.left,bounds.top,bounds.right-bounds.left,bounds.bottom-bounds.top);
    buffSkillTip=tip;
    buffSkillTipData=skill;
    buffSkillTipDelta=delta;
    buffSkillTipBounds=bounds;
    BuffTipResult("native skill tooltip opened");
}

static constexpr unsigned BuffSlots[]{
    0,1,2,3,4,5,6,7,8,9,10,12,13,14,15,16,17,18,19,20,21,22,23,25,26
};

static void* BuffItem(void* root,unsigned slot) {
    wchar_t id[28]{};
    swprintf_s(id,L"bf_item_%u",slot);
    auto* control=WindowChild(root,id);
    return AdventureUI::HasType(control,AdventureUI::ItemVtable)?control:nullptr;
}

static void BuffStatus(void* root,const wchar_t* message) {
    SetCatalogText(root,L"bf_status",message);
}

static void BuffText(unsigned action,unsigned replyPage=0) {
    auto* root=Root(2);
    if (!root) return;
    std::wstring status;
    {
        Lock lock;
        if (buffFeature.kind!=2) return;
        buff=buffFeature.snapshot;
        status=buffFeature.status;
    }
    if (!action || (replyPage && replyPage!=buffPage)) {
        action=0;
        status.clear();
    }
    if (action==37)
        SetBuffAdding(status.empty() && buff.choicePage==buffPage &&
                      buff.choiceSlot==NoInventorySlot);
    else if (action)
        SetBuffAdding(false);
    const bool multiSkill=buff.skills.size()>1;
    AdventureUI::Visible(buffTabs,multiSkill);
    HideBuffSkills(root);
    const auto& page=buff.pages[buffPage-1];
    unsigned selectedLevel=0;
    const int first=175-static_cast<int>(buff.skills.size())*22;
    constexpr int iconTop=28;
    auto move=AdventureUI::Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0);
    for (unsigned i=0;i<buff.skills.size();++i) {
        const auto& skill=buff.skills[i];
        const int learned=NativeBuffLearnedLevel(NativeBuffSkill(skill.id));
        const unsigned level=learned>0 && learned<=255 && skill.levelBonus!=INT32_MIN?
            static_cast<unsigned>(std::clamp(learned+std::clamp(skill.levelBonus,-255,255),1,255)):skill.level;
        if (skill.id==page.skill) selectedLevel=level;
        wchar_t name[48]{};
        swprintf_s(name,L"bf_skill_%u_%u_%u",buff.job,buff.grow,skill.id);
        auto* icon=WindowChild(root,name);
        const auto cap=std::find_if(std::begin(BuffSkillMastery::Caps),std::end(BuffSkillMastery::Caps),
            [&](const auto& value){return value.job==buff.job && value.grow==buff.grow && value.skill==skill.id;});
        const unsigned masteryLevel=learned>0?static_cast<unsigned>(learned):level;
        const bool mastered=cap!=std::end(BuffSkillMastery::Caps) && masteryLevel>=cap->level;
        shownBuffSkills.push_back({name,icon,skill.id,level,skill.levelDelta,mastered,skill.id==page.skill});
        if (!icon) continue;
        move(icon,first+44*static_cast<int>(i),iconTop);
        AdventureUI::Visible(icon,!buffHelpVisible);
    }
    for (const unsigned slot:BuffSlots) {
        auto* control=BuffItem(root,slot);
        if (!control) continue;
        const auto entry=std::find_if(page.registered.begin(),page.registered.end(),
            [&](const FeatureEquip& item){return item.slot==slot;});
        const bool shown=entry!=page.registered.end();
        if (shown) {
            auto* itemId=reinterpret_cast<uint32_t*>(reinterpret_cast<uintptr_t>(control)+0x388);
            if (*itemId!=entry->item) {
                *itemId=entry->item;
                AdventureUI::Function<void(__thiscall*)(void*,void*)>(0x0141c6c0)(control,nullptr);
            }
            AdventureUI::Function<void(__thiscall*)(void*,uint32_t)>(0x01bc6d00)(control,255);
        }
        AdventureUI::Visible(control,shown);
    }
    if (action==37 && status.empty() && buff.choices.empty())
        status=L"没有可登记的装备";
    if (status.empty() && buff.kind==2) {
        const auto skill=std::find_if(buff.skills.begin(),buff.skills.end(),
            [&](const FeatureSkill& value){return value.id==page.skill;});
        if (buff.roleLevel && buff.roleLevel<70) status=L"达到Lv70即可使用。";
        else if (skill!=buff.skills.end()) status=skill->name+L" Lv."+std::to_wstring(selectedLevel);
        else status=buff.skills.empty()?L"没有已学习的Buff强化技能":L"请点击技能图标，选择要强化的技能。";
    }
    BuffStatus(root,status.c_str());
    if (action) LogResult("state applied",2,buff.kind==2);
}

static bool SetBuffTab(unsigned page) {
    constexpr uintptr_t TabSet=0x02cc5e10, TabType=0x03ce444c, GroupType=0x03ce3f04;
    constexpr std::array<BYTE,9> signature{0x55,0x8b,0xec,0x8a,0x45,0x08,0x83,0xec,0x0c};
    std::array<BYTE,9> observed{};
    if (!AdventureUI::HasType(buffTabs,GroupType) || !Read(Base()+TabSet,observed) ||
        observed!=signature) return false;
    auto* first=WindowChild(buffTabs,L"SwitchingTab0");
    auto* second=WindowChild(buffTabs,L"SwitchingTab1");
    if (!AdventureUI::HasType(first,TabType) || !AdventureUI::HasType(second,TabType)) return false;
    auto activate=AdventureUI::Function<void(__thiscall*)(void*,bool)>(TabSet);
    activate(first,page==1);
    activate(second,page==2);
    return true;
}

static bool ClickBuffTab(POINT point) {
    RECT group{};
    if (buff.skills.size()<2 || !ControlBounds(buffTabs,group)) return false;
    const RECT buttons{group.left+10,group.top,group.left+130,group.top+21};
    if (!Inside(buttons,point.x,point.y)) return false;
    const unsigned next=point.x<buttons.left+60?1:2;
    if (next!=buffPage && SetBuffTab(next)) {
        buffPage=next;
        SetBuffAdding(false);
        BuffText(0);
        LogResult("page changed",2,true);
    }
    return true;
}

static void OpenBuff() {
    auto* root=Root(2);
    if (!root) return;
    POINT origin{};
    if (FeatureInventoryOrigin(origin)) {
        AdventureUI::Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0)(
            root,std::max(10L,origin.x-359),std::max(24L,origin.y+9));
    }
    HideBuffSkills(root);
    for (const unsigned slot:BuffSlots) AdventureUI::Visible(BuffItem(root,slot),false);
    buffTabs=WindowChild(root,L"SwitchingTabGroup");
    buffPage=1;
    SetBuffTab(buffPage);
    buff={};
    SetBuffAdding(false);
    buffHelpVisible=false;
    AdventureUI::Visible(WindowChild(root,L"controlHelpTooltip"),false);
    AdventureUI::Visible(WindowChild(root,L"bf_status"),true);
    buffAddHintVisible=false;
    AdventureUI::Visible(WindowChild(root,L"bf_add_hint"),false);
    {
        Lock lock;
        CloseFeature(buffFeature);
        buffFeature.kind=2;
        buffFeature.snapshot={};
        QueueFeature({35},buffFeature);
    }
    AdventureUI::Visible(buffTabs,false);
    BuffStatus(root,L"正在读取…");
}

static bool BuffControlHit(void* control,POINT cursor) {
    RECT bounds{};
    return ControlBounds(control,bounds) && Inside(bounds,cursor.x,cursor.y);
}

static bool SendBuff(void* root,FeatureRequest request) {
    Lock lock;
    if (buffFeature.kind!=2 || buffFeature.busy) return false;
    QueueFeature(request,buffFeature);
    BuffStatus(root,L"正在读取…");
    return true;
}

static bool ClickBuff(void* root,POINT cursor) {
    if (ClickBuffTab(cursor)) return true;
    for (unsigned i=0;i<shownBuffSkills.size();++i) {
        if (!BuffControlHit(shownBuffSkills[i].icon,cursor)) continue;
        const auto& skill=buff.skills[i];
        const auto selected=buff.pages[buffPage-1].skill;
        SendBuff(root,{36,buffPage,selected==skill.id?0u:skill.id});
        return true;
    }
    if (!BuffControlHit(WindowChild(root,L"EquipmentRegister"),cursor)) return false;
    if (addingBuffEquipment) {
        SetBuffAdding(false);
        BuffText(0);
    } else if (buff.kind==2 && buff.pages[buffPage-1].skill) {
        SendBuff(root,{37,buffPage,NoInventorySlot});
    } else if (buff.kind==2) {
        BuffStatus(root,L"请先选择要强化的技能");
    }
    return true;
}

static bool BuffRightClick(POINT cursor) {
    if (Root(BuffCloseNotice)) return true;
    if (NativeMenuVisible()) return false;
    auto* root=Root(2);
    if (!root) return false;
    if (addingBuffEquipment) {
        SetBuffAdding(false);
        BuffText(0);
        return true;
    }
    if (buff.kind!=2) return false;
    for (const auto& item:buff.pages[buffPage-1].registered) {
        if (!BuffControlHit(BuffItem(root,item.slot),cursor)) continue;
        SendBuff(root,{39,buffPage,item.slot});
        return true;
    }
    return false;
}

static void* InventoryControl(uintptr_t control,uintptr_t type,POINT location,unsigned depth=0) {
    if (!control || depth>8) return nullptr;
    if (AdventureUI::HasType(reinterpret_cast<void*>(control),type)) {
        POINT origin{};
        if (Read(control+0x4c,origin) && origin.x==location.x && origin.y==location.y)
            return reinterpret_cast<void*>(control);
    }
    uintptr_t end=0,node=0;
    if (!Read(control+0x60,end) || !end || !Read(end,node)) return nullptr;
    for (unsigned i=0;node && node!=end && i<128;++i) {
        uintptr_t child=0;
        if (Read(node+8,child)) {
            if (auto* match=InventoryControl(child,type,location,depth+1)) return match;
        }
        if (!Read(node,node)) return nullptr;
    }
    return nullptr;
}

static bool ClickBuffInventory(POINT cursor) {
    if (!addingBuffEquipment || NativeMenuVisible()) return false;
    auto* root=Root(2);
    POINT invOrigin{};
    uintptr_t inventory=0;
    int topTab=-1;
    if (!root || !FeatureInventoryOrigin(invOrigin,-1,&inventory,&topTab) || topTab<0 || topTab>2) return false;
    struct BagPage { POINT tab, grid, thumb; unsigned list, columns, first, last; };
    constexpr BagPage pages[]{
        {{0,181},{0,206},{0,0},0,8,9,64},
        {{0,201},{8,230},{229,243},1,7,0,4095},
        {{2,182},{7,206},{228,219},7,7,0,139},
    };
    const auto& page=pages[topTab];
    auto origin=[&](POINT point){return POINT{invOrigin.x+point.x,invOrigin.y+point.y};};
    const POINT grid=origin(page.grid);
    const int x=cursor.x-grid.x,y=cursor.y-grid.y;
    if (x<0 || x>=static_cast<int>(page.columns*30) || y<0 || y>=210) return false;
    auto* tab=InventoryControl(inventory,0x03ce42ec,origin(page.tab));
    BYTE active=0;
    if (!tab || !Read(reinterpret_cast<uintptr_t>(tab)+0x3f1,active) || !active) return false;
    unsigned rowOffset=0;
    if (page.list) {
        auto* thumb=InventoryControl(inventory,AdventureUI::ThumbVtable,origin(page.thumb));
        if (!thumb) return false;
        rowOffset=AdventureUI::Function<unsigned(__thiscall*)(void*)>(0x02ceafa0)(thumb);
        if (rowOffset>page.last/page.columns) return true;
    }
    const unsigned bagSlot=page.first+(rowOffset+y/30)*page.columns+x/30;
    if (bagSlot>page.last) return true;
    const auto item=std::find_if(buff.choices.begin(),buff.choices.end(),
        [&](const FeatureChoice& choice){return choice.list==page.list && choice.source==bagSlot;});
    if (item==buff.choices.end()) {
        BuffStatus(root,L"请点击可用于登记的装备");
        return true;
    }
    if (SendBuff(root,{38,buffPage,item->list,item->source,item->item,item->instance}))
        SetBuffAdding(false);
    return true;
}
