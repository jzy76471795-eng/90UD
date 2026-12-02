#pragma once

namespace NativeUpgradeWindow {
using AdventureUI::Child;
using AdventureUI::Function;
using NativeFeatureWindows::ControlBounds;

constexpr unsigned PrepareAction=42, ApplyAction=43;
constexpr UINT ReplyMessage=WM_APP+0x677;
constexpr unsigned InvalidSlot=~0u, OpeningSlot=255;
constexpr unsigned Strengthen=0, Amplify=1, Medal=2, Forge=3;
constexpr uintptr_t InventoryTabGroup=0x03ce3f04, InventoryGrid=0x03ce5744;
constexpr uint32_t InventoryGoldColor=0xff9bc8e6; // Native text colors store the red byte first.
constexpr ULONGLONG ProcessDisplayMs=5000; // CN upgradeuiparameter.etc draw time.
constexpr ULONGLONG ResultDisplayMs=2000; // CN result-effect interval (0x7d0).
constexpr ULONGLONG EligibilityRefreshMs=2000;
constexpr unsigned BagFirst=9;
constexpr int BagColumns=8, BagRows=7, BagPitch=30, BagTop=206;

struct Machine {
    unsigned type;
    const wchar_t* layout;
    const wchar_t* prompt;
};
constexpr Machine Machines[]{
    {0x2d8,L"UI/ItemUpgradeWindow/Strengthen90US.xui",L"请将要强化的装备放入强化器。"},
    {0x2a5,L"UI/ItemUpgradeWindow/Amplify90US.xui",L"请将要增幅的装备放入增幅器。"},
    {0x2a6,L"UI/ItemUpgradeWindow/Medal90US.xui",L"请放入需要强化的勋章"},
    {0x2b9,L"UI/ItemUpgradeWindow/Forge90US.xui",L"请将要锻造的武器放入锻造器。"},
};

struct Stat {
    std::wstring label;
    int32_t before=0, after=0;
    uint8_t percentDigits=0;
};

struct Preview {
    uint32_t item=0, level=0, material=0, cost=0, gold=0, available=0;
    uint32_t equipmentType=0, grade=0, rarity=0, weaponJob=0, weaponSubtype=0;
    uint64_t materialHeld=0, protectionHeld=0;
    std::wstring name, materialName;
    std::vector<Stat> stats;
};

struct ActiveWindow {
    unsigned mode=0, slot=InvalidSlot, serial=0, waiting=0, dragSlot=InvalidSlot;
    bool open=false, ready=false, confirmDown=false, retained=false, protectionKnown=false;
    uint64_t protection=0, occupiedSlots=0, eligibleSlots=0;
    POINT inventoryOrigin{};
    bool inventoryVisible=false, bagEquipmentPage=false, loggedBagShade=false, loggedWornShade=false;
    ULONGLONG processStart=0, resetAfter=0, nextEligibility=0;
    uint32_t resultBefore=0, resultAfter=0;
    bool trackingLogged=false, itemHiddenForFlash=false;
    Preview following;
    std::wstring previewError;
};

struct Response {
    unsigned serial=0, action=0;
    uint32_t before=0, after=0, outcome=0;
    uint64_t protection=0, occupiedSlots=0, eligibleSlots=0;
    bool valid=false, retained=false, opening=false;
    Preview preview;
    std::wstring error;
};

static ActiveWindow active;
static FeatureRequest pending;
static Response response;
static unsigned nextSerial=0;

static void* LayoutRoot(void* object) {
    const auto address=reinterpret_cast<uintptr_t>(object);
    BYTE visible=0;
    void* root=nullptr;
    if (address && Read(address+0x100,visible) && visible) Read(address+0x30,root);
    return root;
}

static void* Root() {
    if (!active.open) return nullptr;
    using namespace NativeFeatureWindows;
    const auto base=Base();
    auto* manager=Manager(base);
    return manager?LayoutRoot(Find(base,manager,Machines[active.mode].type)):nullptr;
}

static void* Panel(void* root) {
    auto* panel=Child(root,L"itemUpgradePanel");
    return panel?panel:Child(root,L"controlTargetSlot")?root:nullptr;
}

static void Label(void* panel,const wchar_t* id,const wchar_t* value) {
    AdventureUI::Text(Child(panel,id),value);
}

static void Item(void* object,uint32_t value,bool gold=false) {
    if (!AdventureUI::HasType(object,AdventureUI::ItemVtable)) return;
    if (!value && !gold) {
        AdventureUI::Visible(object,false);
        return;
    }
    const auto address=reinterpret_cast<uintptr_t>(object);
    auto* id=reinterpret_cast<uint32_t*>(address+0x388);
    void* instance=nullptr;
    if (!Read(address+0x394,instance)) return;
    if (*id!=value || !instance) {
        *id=value;
        Function<void(__thiscall*)(void*,void*)>(0x0141c6c0)(object,nullptr);
    }
    const bool ready=Read(address+0x394,instance) && instance;
    AdventureUI::Visible(object,ready);
    if (ready) {
        if (gold) {
            // Gold is the stock item 0 in stackable/gold.stk, without an item count tooltip.
            *reinterpret_cast<BYTE*>(address+0x4b9)=0;
            *reinterpret_cast<BYTE*>(address+0x4ba)=0;
        }
        Function<void(__thiscall*)(void*,uint32_t)>(0x01bc6d00)(object,255);
    }
}

static void Color(void* text,uint32_t argb) {
    if (AdventureUI::HasType(text,AdventureUI::TextVtable))
        *reinterpret_cast<uint32_t*>(reinterpret_cast<uintptr_t>(text)+0x3c8)=argb;
}

static uint32_t ItemColor(uint32_t item) {
    auto rarity=Function<uint32_t(__cdecl*)(uint32_t)>(0x014106c0)(item);
    return Function<uint32_t(__cdecl*)(uint32_t)>(0x01410710)(rarity);
}

static std::wstring Quantity(uint64_t amount) {
    auto text=std::to_wstring(amount);
    for (size_t offset=text.size(); offset>3;) {
        offset-=3;
        text.insert(offset,1,L',');
    }
    return text;
}

static void MaterialStock(void* control,uint64_t held) {
    if (!AdventureUI::HasType(control,AdventureUI::ItemVtable)) return;
    const auto address=reinterpret_cast<uintptr_t>(control);
    void* item=nullptr;
    if (!Read(address+0x394,item) || !item) return;
    const auto count=static_cast<uint32_t>(std::min(held,uint64_t{INT32_MAX}));
    *reinterpret_cast<BYTE*>(address+0x4ba)=1;
    *reinterpret_cast<uint32_t*>(address+0x4bc)=count;
    NativeBoxResult::Method<void(__thiscall*)(void*,uint32_t,int)>(item,0x3c)(item,count,1);
}

static void Fee(void* panel,const wchar_t* id,uint32_t item,uint32_t quantity,uint64_t held,const wchar_t* name) {
    auto* fee=Child(panel,id);
    auto* label=Child(fee,L"txtName");
    auto* icon=Child(fee,L"item");
    std::wstring text;
    Item(icon,quantity?item:0,quantity && !item);
    if (quantity && item) {
        text=L"[";
        text+=name;
        text+=L"]";
        text+=Quantity(quantity);
        text+=L"个";
        Color(label,ItemColor(item));
        MaterialStock(icon,held);
    } else if (quantity) {
        text=Quantity(quantity);
        text+=name;
        Color(label,InventoryGoldColor);
    }
    AdventureUI::Text(label,text.c_str());
}

static std::wstring Value(int64_t amount,unsigned percentDigits,bool signedPercent=false) {
    if (!percentDigits) return (amount>=0?L"+":L"")+std::to_wstring(amount);
    const int64_t scale=percentDigits==1?10:100;
    const auto magnitude=amount<0?-amount:amount;
    auto text=(amount<0?L"-":signedPercent?L"+":L"")+std::to_wstring(magnitude/scale);
    text+=L".";
    if (scale==100 && magnitude%scale<10) text+=L"0";
    return text+std::to_wstring(magnitude%scale)+L"%";
}

static void PreviewVisible(void* panel,bool visible) {
    AdventureUI::Visible(Child(panel,L"imgBoardOption"),visible);
    AdventureUI::Visible(Child(panel,L"controlUpgradeStats"),visible);
}

static void Options(void* panel,const std::vector<Stat>& stats,unsigned mode) {
    PreviewVisible(panel,false);
    auto* board=Child(panel,L"imgBoardOption");
    auto* table=Child(panel,L"controlUpgradeStats");
    if (!table || !AdventureUI::HasType(board,0x03ce29cc) || stats.empty()) return;
    constexpr const wchar_t* columns[]{L"Name",L"Before",L"Arrow",L"After",L"Gap"};
    constexpr unsigned MaxRows=5;
    const auto count=static_cast<unsigned>(std::min(stats.size(),size_t{MaxRows}));
    const auto append=Function<void(__thiscall*)(void*,const wchar_t*,uint32_t,int)>(0x02cb0da0);
    const auto remove=Function<void(__thiscall*)(void*,unsigned)>(0x02cb0dc0);
    const auto color=Function<void(__thiscall*)(void*,const wchar_t*,uint32_t)>(0x02cb1010);
    constexpr uint32_t ForgingPurple=0xffff6bb3, UpgradeCyan=0xffedd568;
    constexpr uint32_t OtherworldlyMagenta=0xffff00ff, GainGreen=0xff00ff00;
    unsigned otherworldlyRows=0;
    for (unsigned index=0;index<MaxRows;++index) {
        wchar_t name[48]{};
        swprintf_s(name,L"upgradeStatRow%u",index);
        auto* control=Child(table,name);
        if (!control) return;
        AdventureUI::Visible(control,index<count);
        if (index>=count) continue;
        const auto& row=stats[index];
        const auto before=Value(row.before,row.percentDigits);
        const auto after=Value(row.after,row.percentDigits);
        const auto delta=L"("+Value(int64_t(row.after)-row.before,row.percentDigits,true)+L")";
        const bool otherworldly=mode==Amplify && row.label.compare(0,3,L"异次元")==0;
        if (otherworldly) ++otherworldlyRows;
        uint32_t rowColor=UpgradeCyan;
        if (mode==Forge) rowColor=ForgingPurple;
        if (otherworldly) rowColor=OtherworldlyMagenta;
        const wchar_t* label=mode==Medal && row.label==L"力量、智力、体力、精神"?L"四维":row.label.c_str();
        const wchar_t* labels[]{label,before.c_str(),L"→",after.c_str(),delta.c_str()};
        for (unsigned column=0;column<_countof(columns);++column) {
            swprintf_s(name,L"textboxOption%ls%u",columns[column],index);
            auto* box=Child(control,name);
            if (!AdventureUI::HasType(box,0x03ce2dec)) return;
            uintptr_t lines=0,first=0,last=0;
            if (!Read(reinterpret_cast<uintptr_t>(box)+0x388,lines) ||
                !Read(lines+0x10,first) || !Read(lines+0x14,last) || last<first ||
                (last-first)%sizeof(void*) || (last-first)/sizeof(void*)>1) return;
            if (last!=first) remove(box,0);
            append(box,labels[column],0,1);
            color(box,labels[column],column==4 && mode!=Forge?GainGreen:rowColor);
        }
    }
    // The CN resize sets the sprite scale and the control dimensions. The text
    // is a sibling so the native scale setter leaves its font metrics intact.
    constexpr int BoardWidth=456, BoardBottom=185, SpriteHeight=24, RowHeight=14, Padding=10;
    const int height=RowHeight*count+Padding;
    Function<void(__thiscall*)(void*,float)>(0x02c99b60)(board,float(height)/SpriteHeight);
    Function<void(__thiscall*)(void*,int,int)>(0x02c99200)(board,BoardWidth,height);
    const auto move=Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0);
    const int textTop=BoardBottom-height;
    // The native image stretches around the center of its 24-pixel source.
    // Offset that center-based growth so the painted bottom stays on the baseline.
    const int spriteOverhang=(height-SpriteHeight)/2;
    move(board,0,textTop+spriteOverhang);
    move(table,0,textTop);
    PreviewVisible(panel,true);
    POINT origin{};
    SIZE size{};
    float scaleY=0;
    const auto address=reinterpret_cast<uintptr_t>(board);
    if (Read(address+0x34,origin) && Read(address+0x3c,size) && Read(address+0x48,scaleY)) {
        const long drawTop=origin.y-spriteOverhang;
        char line[184]{};
        sprintf_s(line,"UPGRADE attribute board mode=%u rows=%u drawTop=%ld drawBottom=%ld textTop=%d height=%ld scale=%.3f distinctTintRows=%u",
            mode,count,drawTop,drawTop+size.cy,textTop,size.cy,scaleY,otherworldlyRows);
        Log(line);
    }
}

static void Results(void* panel,bool show) {
    constexpr const wchar_t* controls[]{L"imgBoardBlack",L"txtResultNotice",L"txtResultBefore",
        L"txtResultAfter",L"controlBgResult",L"imgArrow"};
    for (auto* id:controls) AdventureUI::Visible(Child(panel,id),show);
}

struct MotionPack {
    const wchar_t* path;
    unsigned frames;
};

constexpr MotionPack MachineBackground[]{
    {L"Interface2/itemUpgrade/Upgrade_Bg.img",73},
    {L"Interface2/itemUpgrade/Amplifyupgraade_Bg.img",91},
    {nullptr,0},
    {L"Interface2/itemUpgrade/UpgradeSeparate_Bg.img",91},
};
constexpr MotionPack MachineEffect[]{
    {L"Interface2/itemUpgrade/Upgrade_Effect.img",91},
    {L"Interface2/itemUpgrade/Amplifyupgraade_Effect.img",91},
    {nullptr,0},
    {L"Interface2/itemUpgrade/UpgradeSeparate_Effect.img",91},
};
constexpr MotionPack ResultSuccess{L"Interface2/itemUpgrade/Result_Success.img",86};
constexpr MotionPack ResultFailure{L"Interface2/itemUpgrade/Result_Fail.img",44};

static bool UpdateFrame(void* image,const MotionPack& asset,unsigned frame) {
    constexpr uintptr_t ImageVtable=0x03ce29cc;
    if (!AdventureUI::HasType(image,ImageVtable) || !asset.path || frame>=asset.frames)
        return false;
    const auto address=reinterpret_cast<uintptr_t>(image);
    unsigned oldFrame=0;
    if (!Read(address+0x3bc,oldFrame)) return false;
    if (frame==oldFrame) return true;
    uintptr_t manager=0,table=0,load=0;
    if (!Read(AdventureUI::Address(0x043223e0),manager) || !manager ||
        !Read(manager,table) || !table || !Read(table+8,load) || !load) return false;
    using Shared=AdventureUI::Shared;
    Shared pack{},sprite{};
    reinterpret_cast<Shared*(__thiscall*)(void*,Shared*,const wchar_t*)>(load)(
        reinterpret_cast<void*>(manager),&pack,asset.path);
    const auto release=Function<void(__thiscall*)(Shared*)>(0x010a9b90);
    if (pack.child) {
        const auto region=reinterpret_cast<uintptr_t>(pack.child);
        uintptr_t first=0,last=0;
        if (Read(region+0x100,first) && Read(region+0x104,last) && last>=first &&
            frame<(last-first)/32) {
            Function<Shared*(__thiscall*)(void*,Shared*,unsigned)>(0x02c96f40)(pack.child,&sprite,frame);
        }
    }
    const bool found=sprite.child!=nullptr;
    if (found) {
        // The native image setter consumes the by-value shared frame.
        Function<void(__thiscall*)(void*,Shared)>(0x02cad080)(image,sprite);
        *reinterpret_cast<unsigned*>(address+0x3bc)=frame;
    } else {
        release(&sprite);
    }
    release(&pack);
    return found;
}

static unsigned PlayMotion(void* panel,const wchar_t* name,const MotionPack& asset,
                           ULONGLONG elapsed,ULONGLONG duration) {
    auto* image=Child(panel,name);
    const auto index=static_cast<unsigned>(std::min(elapsed,duration-1)*asset.frames/duration);
    if (UpdateFrame(image,asset,index)) AdventureUI::Visible(image,true);
    return index;
}

// Center of the target in each CN Upgrade_Effect2 frame, relative to the idle slot.
// The other two machines use the same movement. Frame 60 starts the finish flash.
constexpr POINT TargetMotion[]{
    { 0, 0}, { 0, 0}, { 0, 0}, { 0, 0}, { 0, 0}, { 0, 0}, { 0, 0}, { 0, 0}, {-1,-1}, {-1, 0},
    { 0, 1}, { 1, 3}, { 1, 4}, { 2, 6}, { 3, 7}, { 3, 9}, { 4, 9}, { 5, 9}, { 6, 9}, { 7, 9},
    { 7,10}, { 7, 9}, { 6, 7}, { 5, 5}, { 3, 5}, { 2, 4}, { 4, 5}, { 6, 6}, { 7, 8}, { 7, 8},
    { 6, 8}, { 6, 8}, { 4, 6}, { 1, 3}, { 2, 5}, { 3, 7}, { 6, 5}, { 7, 3}, { 8, 2}, { 8, 1},
    { 6, 1}, { 3, 2}, { 7, 5}, { 6,12}, { 4, 5}, { 6, 9}, { 8, 8}, { 7, 5}, { 4, 2}, { 2, 7},
    { 8, 7}, { 8, 1}, { 4, 6}, { 6, 8}, { 3, 5}, { 4, 7}, { 6, 9}, { 9, 6}, { 8, 7}, { 4, 7},
};

static bool PositionTarget(void* panel,void* item,POINT offset) {
    auto* slot=Child(panel,L"controlTargetSlot");
    POINT anchor{},current{};
    if (!slot || !AdventureUI::HasType(item,AdventureUI::ItemVtable) ||
        !Read(reinterpret_cast<uintptr_t>(slot)+0x34,anchor) ||
        !Read(reinterpret_cast<uintptr_t>(item)+0x34,current)) return false;
    const auto x=anchor.x+offset.x,y=anchor.y+offset.y;
    if (current.x==x && current.y==y) return false;
    Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0)(item,x,y);
    return true;
}

static void AnimateTarget(void* panel,unsigned frame) {
    auto* item=Child(panel,L"itemTarget");
    if (frame>=_countof(TargetMotion)) {
        if (!active.itemHiddenForFlash) {
            AdventureUI::Visible(item,false);
            active.itemHiddenForFlash=true;
        }
        return;
    }
    const auto offset=TargetMotion[frame];
    if (PositionTarget(panel,item,offset) && !active.trackingLogged) {
        active.trackingLogged=true;
        char line[112]{};
        sprintf_s(line,"UPGRADE equipment following machine mode=%u frame=%u offset=%ld,%ld",
            active.mode,frame,offset.x,offset.y);
        Log(line);
    }
}

static void StopMotion(void* panel) {
    constexpr const wchar_t* names[]{L"imgRunningBackground",L"imgRunningEffect",
        L"imgResultSuccess",L"imgResultFail"};
    for (auto* name:names) AdventureUI::Visible(Child(panel,name),false);
    auto* item=Child(panel,L"itemTarget");
    PositionTarget(panel,item,{});
    if (std::exchange(active.itemHiddenForFlash,false)) AdventureUI::Visible(item,true);
    active.trackingLogged=false;
}

static void Queue(unsigned action,unsigned slot);

static void ShowResult(void* panel,ULONGLONG now) {
    active.processStart=0;
    StopMotion(panel);
    Label(panel,L"txtPlacementNotice",L"");
    Results(panel,true);
    wchar_t before[16]{},after[16]{};
    swprintf_s(before,L"+%u",active.resultBefore);
    swprintf_s(after,L"+%u",active.resultAfter);
    Label(panel,L"txtResultBefore",before);
    Label(panel,L"txtResultAfter",after);
    Label(panel,L"txtResultNotice",active.resultAfter>active.resultBefore?L"成功":L"失败");
    Label(panel,L"txtNotice",L"");
    active.resetAfter=now+ResultDisplayMs;
    Log("UPGRADE result presented after the machine process");
}

static void AdvanceMotion(void* panel,ULONGLONG now) {
    if (active.processStart) {
        const auto elapsed=now-active.processStart;
        PlayMotion(panel,L"imgRunningBackground",MachineBackground[active.mode],elapsed,ProcessDisplayMs);
        const auto frame=PlayMotion(panel,L"imgRunningEffect",MachineEffect[active.mode],elapsed,ProcessDisplayMs);
        AnimateTarget(panel,frame);
        if (elapsed>=ProcessDisplayMs && !active.waiting) {
            // The server emits inventory updates and announcements during settlement.
            // Send the request once, after the last animation frame.
            char line[120]{};
            sprintf_s(line,"UPGRADE submit after animation mode=%u elapsed=%llu ms",active.mode,elapsed);
            Log(line);
            Queue(ApplyAction,active.slot);
        }
    }
    if (active.resetAfter>now && active.mode!=Medal) {
        const bool success=active.resultAfter>active.resultBefore;
        PlayMotion(panel,success?L"imgResultSuccess":L"imgResultFail",
            success?ResultSuccess:ResultFailure,now-(active.resetAfter-ResultDisplayMs),ResultDisplayMs);
    }
}

static void EnableConfirm(void* root,bool enable) {
    if (auto* button=Child(root,L"btnConfirm"))
        Function<void(__thiscall*)(void*,bool)>(0x019cf380)(button,enable);
}

static void Protection(void* panel) {
    if (active.mode>Amplify) {
        Label(panel,L"txtProtector",L"");
        return;
    }
    std::wstring value=active.mode==Strengthen?L"强化保护券 : ":L"增幅保护券 : ";
    value+=active.protectionKnown?Quantity(active.protection):L"…";
    Label(panel,L"txtProtector",value.c_str());
}

// The stock equipment recalculation calls 01AE44E0 with this scratch
// structure. Construct and destroy a private copy, leaving inventory intact.
template<class T>
static T ReadUpgradeNumber(void* number) {
    constexpr uintptr_t readers[]{0x02c66980,0x02c669f0,0x02c66a60,0x02c66ad0};
    const auto alignment=reinterpret_cast<uintptr_t>(number)&15;
    if (alignment%4) return {};
    T value{};
    Function<void(__thiscall*)(void*,void*,T*)>(readers[alignment/4])(
        number,static_cast<BYTE*>(number)+4,&value);
    return value;
}

static float WeaponUpgradeRate(unsigned job,unsigned subtype,unsigned channel) {
    if (job>=15 || subtype>=6) return 1.0f;
    alignas(16) BYTE number[8]{};
    Function<void(__thiscall*)(void*)>(0x02c67390)(number);
    Function<void*(__cdecl*)(void*,unsigned,unsigned,unsigned)>(
        0x0304abe0)(number,job,subtype,channel);
    const auto rate=ReadUpgradeNumber<float>(number);
    Function<void(__thiscall*)(void*)>(0x02c66970)(number);
    return rate;
}

static std::array<float,6> CalculateUpgrade(const Preview& preview,unsigned mode,unsigned level) {
    std::array<float,6> values{};
    if (!level || level>32 || preview.grade>=100 || preview.rarity>=7 ||
        preview.equipmentType<12 || preview.equipmentType>25) return values;
    // The native constructor initializes six eight-byte entries at +0x15c.
    alignas(16) BYTE stats[0x18c]{};
    Function<void(__thiscall*)(void*)>(0x02e29e10)(stats);
    const bool result=Function<bool(__cdecl*)(unsigned,void*,unsigned,unsigned,unsigned,unsigned)>(
        0x01ae44e0)(mode==Amplify?2:0,stats,preview.rarity,preview.grade,level-1,preview.equipmentType);
    if (result) {
        values={ReadUpgradeNumber<float>(stats),ReadUpgradeNumber<float>(stats+0x38),
            ReadUpgradeNumber<float>(stats+0x40),ReadUpgradeNumber<float>(stats+0x18),
            ReadUpgradeNumber<float>(stats+0x28),ReadUpgradeNumber<float>(stats+0x20)};
    }
    Function<void(__thiscall*)(void*)>(0x00a73230)(stats);
    return values;
}

static std::vector<Stat> PreviewStats(const Preview& preview,unsigned mode) {
    if (mode>Amplify || !preview.equipmentType || preview.grade>=100 || preview.rarity>=7)
        return preview.stats;
    Log("UPGRADE calculating the equipment's PVF preview");
    const auto current=CalculateUpgrade(preview,mode,preview.level);
    const auto following=CalculateUpgrade(preview,mode,preview.level+1);
    std::vector<Stat> stats;
    auto add=[&](const wchar_t* label,float before,float after,unsigned precision=0) {
        const auto safe=[](float value){return value>=-1000000.0f && value<=1000000.0f;};
        if (!safe(before) || !safe(after)) return;
        const auto display=[&](float value){return precision?int32_t(value*100.0f+(value<0?-0.5f:0.5f)):int32_t(value);};
        const auto first=display(before),next=display(after);
        if (first!=next) stats.push_back({label,first,next,static_cast<uint8_t>(precision)});
    };
    switch (preview.equipmentType) {
        case 12:
            if (preview.weaponJob<15 && preview.weaponSubtype<6) {
                auto damage=[&](unsigned channel,const wchar_t* label) {
                    const float factor=WeaponUpgradeRate(preview.weaponJob,preview.weaponSubtype,channel);
                    add(label,current[0]*factor,following[0]*factor);
                };
                damage(0,L"物理攻击力");
                damage(1,L"魔法攻击力");
            }
            break;
        case 14: case 15: case 16: case 17: case 18:
            add(L"额外减少物理伤害",current[1],following[1],2);
            break;
        case 19: case 20: case 21:
            add(L"额外减少魔法伤害",current[2],following[2],2);
            break;
        case 22: case 23:
            add(L"四维",current[3],following[3]);
            break;
        case 25:
            add(L"物理攻击力",current[4],following[4]);
            add(L"魔法攻击力",current[4],following[4]);
            add(L"独立攻击力",current[4],following[4]);
            break;
    }
    stats.insert(stats.end(),preview.stats.begin(),preview.stats.end());
    char line[360]{};
    _snprintf_s(line,_TRUNCATE,"UPGRADE PVF preview mode=%u item=%u nativeType=%u grade=%u level=%u lines=%u current=%.4f/%.4f/%.4f/%.4f/%.4f next=%.4f/%.4f/%.4f/%.4f/%.4f",
        mode,preview.item,preview.equipmentType,preview.grade,preview.level,static_cast<unsigned>(stats.size()),
        current[0],current[1],current[2],current[3],current[4],
        following[0],following[1],following[2],following[3],following[4]);
    Log(line);
    return stats;
}

static void RenderPreview(void* root,void* panel,const Preview& preview) {
    AdventureUI::Visible(Child(panel,L"imgTargetOutline"),false);
    Item(Child(panel,L"itemTarget"),preview.item);
    auto* name=Child(panel,L"txtItemName");
    Color(name,ItemColor(preview.item));
    std::wstring caption=preview.name;
    if (preview.level && active.mode!=Forge)
        caption=L"+"+std::to_wstring(preview.level)+L" "+caption;
    AdventureUI::Text(name,caption.c_str());
    constexpr const wchar_t* prompts[]{L"确定强化这装备吗？",L"确定增幅这装备吗？",
        L"确定强化这勋章吗？",L"确定要锻造以上武器吗？"};
    Label(panel,L"txtNotice",preview.available?prompts[active.mode]:L"所需材料或金币不足");
    Fee(panel,L"controlMaterial00",preview.material,preview.cost,preview.materialHeld,preview.materialName.c_str());
    Fee(panel,L"controlMaterial01",0,preview.gold,0,L"金币");
    active.protection=preview.protectionHeld;
    active.protectionKnown=true;
    Protection(panel);
    Label(panel,L"txtPlacementNotice",L"");
    Options(panel,PreviewStats(preview,active.mode),active.mode);
    active.ready=preview.available!=0;
    EnableConfirm(root,active.ready);
}

static void Empty(void* root,void* panel,unsigned mode) {
    EnableConfirm(root,false);
    Label(panel,L"txtItemName",L"");
    Protection(panel);
    AdventureUI::Visible(Child(panel,L"imgTargetOutline"),true);
    Label(panel,L"txtNotice",L"");
    Label(panel,L"txtPlacementNotice",Machines[mode].prompt);
    Fee(panel,L"controlMaterial00",0,0,0,L"");
    Fee(panel,L"controlMaterial01",0,0,0,L"");
    Item(Child(panel,L"itemTarget"),0);
    Results(panel,false);
    PreviewVisible(panel,false);
    AdventureUI::Visible(Child(panel,L"imgEventMark2"),false);
}

static void Close(void* manager,unsigned type) {
    Function<void(__thiscall*)(void*,unsigned,int,unsigned)>(NativeFeatureWindows::CloseFn)(manager,type,-1,1);
}

using OpenWindow=void*(__thiscall*)(void*,unsigned,uintptr_t,uintptr_t);

static void NextSerial() {
    if (++nextSerial==0) ++nextSerial;
    active.serial=nextSerial;
}

static void* OpenMachine(void* manager,unsigned mode) {
    const auto base=NativeFeatureWindows::Base();
    if (!FeatureTown() || !manager || manager!=NativeFeatureWindows::Manager(base)) return nullptr;
    auto visible=Function<bool(__thiscall*)(void*,unsigned)>(0x02788090);
    if (visible(manager,0x2a) || visible(manager,0x164) || visible(manager,0x165)) return nullptr;

    const auto& machine=Machines[mode];
    char trace[104]{};
    sprintf_s(trace,"UPGRADE entering NPC window mode=%u type=%03x",mode,machine.type);
    Log(trace);
    Function<OpenWindow>(NativeFeatureWindows::OpenFn)(manager,0xaf,0,mode==2?3:0);
    Log("UPGRADE inventory opened, loading original layout");
    auto* object=NativeBoxResult::OpenLayout(machine.type,machine.layout);
    auto* root=LayoutRoot(object);
    auto* panel=Panel(root);
    if (!root || !panel || !Child(root,L"btnConfirm") || !Child(panel,L"controlTargetSlot")) {
        if (root && (!active.open || active.mode!=mode)) Close(manager,machine.type);
        Log("UPGRADE original window controls missing");
        return nullptr;
    }
    if (active.open && active.mode!=mode) Close(manager,Machines[active.mode].type);
    active={};
    active.open=true;
    active.mode=mode;
    SIZE extent{};
    POINT origin{};
    const auto address=reinterpret_cast<uintptr_t>(root);
    const auto canvas=NativeCanvasSize({});
    if (Read(address+0x3c,extent) && Read(address+0x4c,origin) &&
        extent.cx>=400 && extent.cx<=500 && canvas.cx>=extent.cx) {
        constexpr LONG gap=8, padding=8, inventoryFrame=11, machineFrame=1;
        LONG x=std::clamp((canvas.cx-extent.cx)/2-154,LONG(0),canvas.cx-extent.cx);
        POINT inventoryOrigin{};
        uintptr_t inventory=0;
        SIZE inventorySize{};
        if (FeatureInventoryOrigin(inventoryOrigin,-1,&inventory) &&
            Read(inventory+0x3c,inventorySize) && inventorySize.cx>=240 && inventorySize.cx<=275) {
            const auto move=Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0);
            auto leftEdge=inventoryOrigin.x-inventoryFrame;
            const auto rightEdge=inventoryOrigin.x+inventorySize.cx;
            const auto left=leftEdge-gap-extent.cx-machineFrame;
            if (left>=padding) {
                x=std::min(x,left);
            } else if (rightEdge+gap+extent.cx+machineFrame<=canvas.cx-padding) {
                x=rightEdge+gap+machineFrame;
            } else if (extent.cx+inventoryFrame+inventorySize.cx+gap+2*padding+machineFrame<=canvas.cx) {
                inventoryOrigin.x=canvas.cx-padding-inventorySize.cx;
                move(reinterpret_cast<void*>(inventory),inventoryOrigin.x,inventoryOrigin.y);
                leftEdge=inventoryOrigin.x-inventoryFrame;
                x=leftEdge-gap-extent.cx-machineFrame;
            }
            _snprintf_s(trace,_TRUNCATE,"UPGRADE window layout mode=%u machine=%ld..%ld inventory=%ld..%ld",
                mode,x,x+extent.cx,leftEdge,inventoryOrigin.x+inventorySize.cx);
            Log(trace);
        }
        Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0)(root,x,origin.y);
    }
    Log("UPGRADE original layout loaded, setting opening state");
    Empty(root,panel,mode);
    if (mode!=Medal) {
        NextSerial();
        Queue(PrepareAction,OpeningSlot);
    }
    char line[112]{};
    sprintf_s(line,"UPGRADE original window open at NPC entry mode=%u type=%03x",mode,machine.type);
    Log(line);
    return object;
}

static void* __fastcall OpenShared(void* manager,void*,unsigned kind,uintptr_t npc) {
    if (kind==0 || kind==12 || kind==21) {
        if (auto* object=OpenMachine(manager,kind==0?0:kind==12?1:2)) return object;
    }
    return Function<void*(__thiscall*)(void*,unsigned,uintptr_t)>(0x0278d120)(manager,kind,npc);
}

static void* __fastcall OpenForge(void* manager,void*,unsigned type,uintptr_t a,uintptr_t b) {
    if (type==0x55) if (auto* object=OpenMachine(manager,3)) return object;
    return Function<OpenWindow>(NativeFeatureWindows::OpenFn)(manager,type,a,b);
}

static uintptr_t forgeContinue=0;
static __declspec(naked) void ForgeNpcEntry() {
    __asm {
        call OpenForge
        jmp dword ptr [forgeContinue]
    }
}

static bool RedirectInstruction(uintptr_t site,const std::array<BYTE,5>& expected,
                                BYTE opcode,uintptr_t replacement) {
    const auto base=NativeFeatureWindows::Base();
    auto* instruction=reinterpret_cast<BYTE*>(base+site);
    std::array<BYTE,5> current{};
    if (!Read(reinterpret_cast<uintptr_t>(instruction),current) || current!=expected) return false;
    const uint32_t displacement=static_cast<uint32_t>(replacement-reinterpret_cast<uintptr_t>(instruction)-5);
    std::array<BYTE,5> updated{opcode};
    memcpy(updated.data()+1,&displacement,sizeof(displacement));
    DWORD protection=0;
    if (!VirtualProtect(instruction,current.size(),PAGE_EXECUTE_READWRITE,&protection)) return false;
    memcpy(instruction,updated.data(),updated.size());
    const bool ok=FlushInstructionCache(GetCurrentProcess(),instruction,current.size())!=0;
    if (!ok) {
        memcpy(instruction,current.data(),current.size());
        FlushInstructionCache(GetCurrentProcess(),instruction,current.size());
    }
    DWORD ignored=0;
    VirtualProtect(instruction,current.size(),protection,&ignored);
    return ok;
}

static bool Redirect(uintptr_t site,BYTE opcode,uintptr_t expected,uintptr_t replacement) {
    std::array<BYTE,5> instruction{opcode};
    const uint32_t displacement=static_cast<uint32_t>(expected-site-5);
    memcpy(instruction.data()+1,&displacement,sizeof(displacement));
    return RedirectInstruction(site,instruction,opcode,replacement);
}

static bool EquipmentPage(uintptr_t inventory,POINT origin) {
    auto* tab=NativeFeatureWindows::InventoryControl(inventory,0x03ce42ec,{origin.x,origin.y+181});
    BYTE open=0;
    return tab && Read(reinterpret_cast<uintptr_t>(tab)+0x3f1,open) && open;
}

static unsigned BagSlot(POINT point,POINT gridOrigin) {
    const int x=point.x-gridOrigin.x,y=point.y-gridOrigin.y;
    if (x<0 || y<0 || x>=BagColumns*BagPitch || y>=BagRows*BagPitch) return InvalidSlot;
    return BagFirst+(y/BagPitch)*BagColumns+x/BagPitch;
}

static bool __stdcall ShadeUpgradeSlot(void* cell,unsigned index,void* view) {
    if (!active.open || active.mode==Medal || !active.inventoryVisible || !active.protectionKnown ||
        !active.bagEquipmentPage)
        return false;
    POINT point{};
    if (!cell || !Read(reinterpret_cast<uintptr_t>(cell)+0x4c,point)) return false;
    const POINT origin=active.inventoryOrigin;
    // The stock grid places each cell one pixel above and left of its item icon.
    if (BagSlot({point.x+1,point.y+1},{origin.x,origin.y+BagTop})==InvalidSlot) return false;
    // The native drawer uses the index plus its container offset to load the item.
    unsigned first=0;
    if (!view || !Read(reinterpret_cast<uintptr_t>(view)+0x0c,first)) return false;
    const auto slot=uint64_t(first)+index;
    if (slot<BagFirst || slot>=BagFirst+BagColumns*BagRows) return false;
    const uint64_t mask=uint64_t{1}<<(slot-BagFirst);
    if (!(active.occupiedSlots&~active.eligibleSlots&mask)) return false;
    if (!std::exchange(active.loggedBagShade,true)) {
        char line[128]{};
        sprintf_s(line,"UPGRADE original inventory slot shade drawn mode=%u bag slot=%u",
            active.mode,static_cast<unsigned>(slot));
        Log(line);
    }
    return true;
}

static uintptr_t stockSlotCheck=0, stockSlotShade=0;
static __declspec(naked) void InventoryShadeEntry() {
    __asm {
        pushfd
        pushad
        push dword ptr [ebp - 14h]
        push dword ptr [ebp + 8h]
        push dword ptr [ebp + 0ch]
        call ShadeUpgradeSlot
        test al, al
        jnz shade
        popad
        popfd
        mov eax, dword ptr [esi]
        mov edx, dword ptr [eax + 28h]
        jmp dword ptr [stockSlotCheck]
    shade:
        popad
        popfd
        jmp dword ptr [stockSlotShade]
    }
}

static void __fastcall DrawWornUpgradeShade(void* item,void*,int x,int y,int style) {
    Function<void(__thiscall*)(void*,int,int,int)>(0x01b20fe0)(item,x,y,style);
    if (!active.open || active.mode==Medal || !active.inventoryVisible || !active.protectionKnown)
        return;
    using AdventureUI::Shared;
    void* manager=nullptr;
    void* renderer=nullptr;
    if (!Read(AdventureUI::Address(0x04187b50),manager) || !manager ||
        !Read(AdventureUI::Address(0x04321f40),renderer) || !renderer) return;
    const auto release=Function<void(__thiscall*)(Shared*)>(0x010a9b90);
    Shared pack{},sprite{};
    Function<Shared*(__thiscall*)(void*,Shared*,int)>(0x02cc9940)(manager,&pack,3);
    if (pack.child)
        Function<Shared*(__thiscall*)(void*,Shared*,unsigned)>(0x02c96f40)(pack.child,&sprite,49);
    if (sprite.child) {
        // Same Inventory.img frame, tint and draw arguments as the stock bag shade.
        constexpr float NativeDefault=1.0e38f;
        using Draw=void(__thiscall*)(void*,int,int,Shared,float,float,float,uint32_t,float,float,float,float,float);
        Function<Draw>(0x02c78870)(renderer,x,y,sprite,1.0f,1.0f,0.0f,0xc0ffffff,
            NativeDefault,NativeDefault,0.0f,1.0f,1.0f);
        if (!std::exchange(active.loggedWornShade,true))
            Log("UPGRADE original inventory slot shade drawn for a worn item");
    } else {
        release(&sprite);
    }
    release(&pack);
}

static void Tick() {
    static const bool enabled=NativeFeatureWindows::Enabled();
    if (!enabled || !FeatureTown()) {
        active={};
        return;
    }
    if (active.open) {
        auto* root=Root();
        const auto now=GetTickCount64();
        uintptr_t inventory=0;
        active.inventoryVisible=root && active.mode!=Medal &&
            FeatureInventoryOrigin(active.inventoryOrigin,0,&inventory);
        active.bagEquipmentPage=active.inventoryVisible && EquipmentPage(inventory,active.inventoryOrigin);
        if (!root) active={};
        else if (active.resetAfter && now>=active.resetAfter) {
            active.resetAfter=0;
            if (auto* panel=Panel(root)) {
                StopMotion(panel);
                Results(panel,false);
                if (!active.retained) {
                    active.slot=InvalidSlot;
                    Empty(root,panel,active.mode);
                } else if (active.following.item) {
                    RenderPreview(root,panel,active.following);
                    Log("UPGRADE selected equipment retained with the next quote");
                } else {
                    Fee(panel,L"controlMaterial00",0,0,0,L"");
                    Fee(panel,L"controlMaterial01",0,0,0,L"");
                    Label(panel,L"txtNotice",active.previewError.empty()?L"当前装备无法继续升级":active.previewError.c_str());
                }
            }
            active.following={};
        } else if (active.processStart || active.resetAfter) {
            if (auto* panel=Panel(root)) AdvanceMotion(panel,now);
        } else if (active.inventoryVisible && !active.waiting && now>=active.nextEligibility) {
            Queue(PrepareAction,OpeningSlot);
        }
    }
    static bool installed=false;
    const auto base=NativeFeatureWindows::Base();
    if (installed || !NativeFeatureWindows::Manager(base)) return;
    installed=true;
    unsigned count=0;
    // These NPC menu branches share the original machine wrapper and ignore
    // its returned legacy pointer. Ticket and portable-item branches keep it.
    constexpr uintptr_t sharedNpcCalls[]{0x02a14045,0x02a1407c,0x02a141cc,0x02a157eb};
    for (auto site:sharedNpcCalls)
        count+=Redirect(site,0xe8,0x0278d120,reinterpret_cast<uintptr_t>(&OpenShared));
    forgeContinue=base+0x02a1783f;
    const bool forge=Redirect(0x02a14c7f,0xe9,0x02a1783a,reinterpret_cast<uintptr_t>(&ForgeNpcEntry));
    // The stock inventory draws Inventory.img frame 49 after this predicate.
    stockSlotCheck=base+0x01a3d2ac;
    stockSlotShade=base+0x01a3d2fa;
    const bool shade=RedirectInstruction(0x01a3d2a7,{0x8b,0x06,0x8b,0x50,0x28},0xe9,
        reinterpret_cast<uintptr_t>(&InventoryShadeEntry));
    const bool worn=Redirect(0x01a406a4,0xe8,0x01b20fe0,reinterpret_cast<uintptr_t>(&DrawWornUpgradeShade));
    char line[156]{};
    sprintf_s(line,"UPGRADE NPC redirects installed shared=%u/%u forge=%u stockSlotShade=%u wornShade=%u",count,
        static_cast<unsigned>(_countof(sharedNpcCalls)),forge?1u:0u,shade?1u:0u,worn?1u:0u);
    Log(line);
}

static void* FindThumb(uintptr_t control,unsigned depth=0) {
    if (!control || depth>6) return nullptr;
    if (AdventureUI::HasType(reinterpret_cast<void*>(control),AdventureUI::ThumbVtable))
        return reinterpret_cast<void*>(control);
    uintptr_t end=0,node=0;
    if (!Read(control+0x60,end) || !end || !Read(end,node)) return nullptr;
    for (unsigned i=0;node && node!=end && i<128;++i) {
        uintptr_t child=0;
        if (Read(node+8,child)) {
            if (auto* thumb=FindThumb(child,depth+1)) return thumb;
        }
        if (!Read(node,node)) return nullptr;
    }
    return nullptr;
}

static unsigned SlotAt(POINT cursor,unsigned mode) {
    POINT inventoryOrigin{};
    uintptr_t inventory=0;
    const bool medal=mode==Medal;
    if (!FeatureInventoryOrigin(inventoryOrigin,medal?3:0,&inventory)) return InvalidSlot;
    if (!medal) {
        if (!EquipmentPage(inventory,inventoryOrigin)) return InvalidSlot;
        return BagSlot(cursor,{inventoryOrigin.x,inventoryOrigin.y+BagTop});
    }
    auto* root=reinterpret_cast<void*>(inventory);
    POINT gridOrigin{inventoryOrigin.x+8,inventoryOrigin.y+240};
    auto* grid=Child(root,L"3940");
    if (!AdventureUI::HasType(grid,InventoryGrid))
        grid=NativeFeatureWindows::InventoryControl(inventory,InventoryGrid,gridOrigin);
    BYTE shown=0;
    const auto address=reinterpret_cast<uintptr_t>(grid);
    if (!address || !Read(address+0x30,shown) || !shown || !Read(address+0x4c,gridOrigin))
        return InvalidSlot;
    auto* tab=Child(root,L"4000");
    if (!AdventureUI::HasType(tab,InventoryTabGroup))
        tab=NativeFeatureWindows::InventoryControl(inventory,InventoryTabGroup,{inventoryOrigin.x+2,inventoryOrigin.y+213});
    if (!AdventureUI::HasType(tab,InventoryTabGroup)) return InvalidSlot;
    // CNTabGroup stores the active tab at helper + 0x0c, and its ordinal at + 0x394.
    uintptr_t group=0,selectedTab=0;
    unsigned selected=~0u;
    if (!Read(reinterpret_cast<uintptr_t>(tab)+0x3a0,group) || !group ||
        !Read(group+0x0c,selectedTab) || !selectedTab ||
        !Read(selectedTab+0x394,selected) || selected!=0) return InvalidSlot;
    constexpr int columns=7, rows=5;
    const int x=cursor.x-gridOrigin.x,y=cursor.y-gridOrigin.y;
    if (x<0 || y<0 || x>=columns*30 || y>=rows*30) return InvalidSlot;
    unsigned scroll=0;
    if (auto* thumb=FindThumb(reinterpret_cast<uintptr_t>(grid)))
        scroll=Function<unsigned(__thiscall*)(void*)>(0x02ceafa0)(thumb);
    if (scroll>2) return InvalidSlot;
    return (scroll+y/30)*columns+x/30;
}

static void Queue(unsigned action,unsigned slot) {
    active.waiting=action;
    if (slot==OpeningSlot) active.nextEligibility=GetTickCount64()+EligibilityRefreshMs;
    else active.ready=false;
    {
        Lock lock;
        pending={action,active.mode,slot,0,0,active.serial};
    }
    if (wake) SetEvent(wake);
}

static bool Hit(void* root,const wchar_t* id,POINT point) {
    RECT bounds{};
    return ControlBounds(Child(root,id),bounds) && Inside(bounds,point.x,point.y);
}

static bool DropOnMachine(void* panel,POINT point) {
    return Hit(panel,L"controlTargetSlot",point) || Hit(panel,L"imgTargetOutline",point);
}

static void Submit(void* root,void* panel) {
    EnableConfirm(root,false);
    Label(panel,L"txtNotice",L"");
    PreviewVisible(panel,false);
    if (active.mode!=Medal) {
        constexpr const wchar_t* running[]{L"强化中…",L"增幅中…",L"",L"锻造中…"};
        active.ready=false;
        active.processStart=GetTickCount64();
        Label(panel,L"txtPlacementNotice",running[active.mode]);
        Log("UPGRADE original machine process started");
        return;
    }
    Queue(ApplyAction,active.slot);
}

static bool Space(UINT msg,WPARAM key,LPARAM flags) {
    static bool captured=false;
    if (key!=VK_SPACE) return false;
    if (msg==WM_KEYUP) return std::exchange(captured,false);
    if (msg!=WM_KEYDOWN) return false;
    if (captured) return true;
    if ((flags&0x40000000) || !active.ready || active.waiting || NativeMenuVisible() || !GameForeground())
        return false;
    auto* root=Root();
    auto* panel=Panel(root);
    if (!panel) return false;
    captured=true;
    Submit(root,panel);
    return true;
}

static void Input(HWND hwnd,UINT msg,LPARAM lp) {
    if (!active.open || active.processStart || active.resetAfter ||
        (msg!=WM_LBUTTONDOWN && msg!=WM_LBUTTONUP && msg!=WM_CANCELMODE)) return;
    if (msg==WM_CANCELMODE) {
        active.dragSlot=InvalidSlot;
        active.confirmDown=false;
        return;
    }
    POINT point{short(LOWORD(lp)),short(HIWORD(lp))};
    if (!ClientToCanvas(hwnd,point)) return;
    auto* root=Root();
    auto* panel=Panel(root);
    if (!panel) return;
    if (msg==WM_LBUTTONDOWN) {
        active.confirmDown=active.ready && !active.waiting && Hit(root,L"btnConfirm",point);
        active.dragSlot=(active.waiting || active.confirmDown)?InvalidSlot:SlotAt(point,active.mode);
        return;
    }
    if (std::exchange(active.confirmDown,false) && active.ready && !active.waiting && Hit(root,L"btnConfirm",point)) {
        Submit(root,panel);
        return;
    }
    const unsigned slot=std::exchange(active.dragSlot,InvalidSlot);
    if (active.waiting || slot==InvalidSlot || !DropOnMachine(panel,point)) return;
    char line[112]{};
    sprintf_s(line,"UPGRADE equipment dropped mode=%u slot=%u canvas=%ld,%ld",active.mode,slot,point.x,point.y);
    Log(line);
    active.slot=slot;
    active.resetAfter=0;
    active.following={};
    active.retained=false;
    NextSerial();
    Empty(root,panel,active.mode);
    Queue(PrepareAction,slot);
    return;
}

static bool ReadPreview(FeatureReader& reader,Preview& preview) {
    preview.item=reader.number<uint32_t>();
    preview.level=reader.number<uint32_t>();
    preview.material=reader.number<uint32_t>();
    preview.cost=reader.number<uint32_t>();
    preview.gold=reader.number<uint32_t>();
    preview.available=reader.number<uint32_t>();
    preview.materialHeld=reader.number<uint64_t>();
    preview.protectionHeld=reader.number<uint64_t>();
    preview.equipmentType=reader.number<uint32_t>();
    preview.grade=reader.number<uint32_t>();
    preview.rarity=reader.number<uint32_t>();
    preview.weaponJob=reader.number<uint32_t>();
    preview.weaponSubtype=reader.number<uint32_t>();
    preview.name=reader.text();
    preview.materialName=reader.text();
    const auto count=reader.count(5);
    for (unsigned i=0;i<count;++i) {
        auto label=reader.text();
        const auto before=reader.number<int32_t>();
        const auto after=reader.number<int32_t>();
        const auto digits=reader.number<uint8_t>();
        if (digits>2) return false;
        preview.stats.push_back({std::move(label),before,after,digits});
    }
    return reader.done() && preview.item && preview.available<=1;
}

static void Reply(const FeatureRequest& request,bool completed,const BYTE* bytes,DWORD size) {
    Response result{};
    result.serial=static_cast<unsigned>(request.instance);
    result.action=request.action;
    result.opening=request.b==OpeningSlot;
    uint32_t envelope[3]{};
    if (completed && size>=sizeof(envelope)) {
        memcpy(envelope,bytes,sizeof(envelope));
        const auto* body=bytes+sizeof(envelope);
        const size_t length=size-sizeof(envelope);
        if (envelope[0]==Magic && envelope[2]==length) {
            FeatureReader reader(body,length);
            if (envelope[1]!=0 && length && length<=512) {
                const auto* value=reinterpret_cast<const char*>(body);
                const int count=MultiByteToWideChar(CP_UTF8,MB_ERR_INVALID_CHARS,value,static_cast<int>(length),nullptr,0);
                if (count) {
                    result.error.resize(count);
                    MultiByteToWideChar(CP_UTF8,MB_ERR_INVALID_CHARS,value,static_cast<int>(length),result.error.data(),count);
                }
            } else if (!envelope[1] && request.action==PrepareAction) {
                if (result.opening) {
                    result.protection=reader.number<uint64_t>();
                    result.occupiedSlots=reader.number<uint64_t>();
                    result.eligibleSlots=reader.number<uint64_t>();
                    result.valid=reader.done();
                } else {
                    result.valid=ReadPreview(reader,result.preview);
                    result.before=result.preview.level;
                }
            } else if (!envelope[1]) {
                result.before=reader.number<uint32_t>();
                result.after=reader.number<uint32_t>();
                result.outcome=reader.number<uint32_t>();
                const auto retained=reader.number<uint8_t>();
                const auto hasNext=reader.number<uint8_t>();
                result.retained=retained==1;
                if (hasNext==1 && result.retained)
                    result.valid=ReadPreview(reader,result.preview);
                else if (hasNext==0) {
                    result.error=reader.text();
                    result.valid=reader.done() && retained<=1;
                }
            }
        }
    }
    {
        Lock lock;
        response=std::move(result);
    }
    if (window) PostMessageW(window,ReplyMessage,static_cast<WPARAM>(request.instance),request.action);
}

static void OnReply(unsigned serial,unsigned action) {
    if (!active.open || serial!=active.serial || action!=active.waiting) return;
    auto* root=Root();
    auto* panel=Panel(root);
    if (!panel) return;
    Response result{};
    {
        Lock lock;
        if (response.serial!=serial || response.action!=action) return;
        result=std::exchange(response,{});
    }
    active.waiting=0;
    char line[128]{};
    sprintf_s(line,"UPGRADE reply mode=%u slot=%u action=%u ok=%u level=%u->%u outcome=%u",
        active.mode,active.slot,action,result.valid?1u:0u,result.before,result.after,result.outcome);
    if (!result.opening || !result.valid) Log(line);
    if (result.opening) {
        if (result.valid) {
            const bool changed=!active.protectionKnown || active.occupiedSlots!=result.occupiedSlots ||
                active.eligibleSlots!=result.eligibleSlots || active.protection!=result.protection;
            active.protection=result.protection;
            active.occupiedSlots=result.occupiedSlots;
            active.eligibleSlots=result.eligibleSlots;
            active.protectionKnown=true;
            if (changed) {
                Protection(panel);
                char mask[128]{};
                sprintf_s(mask,"UPGRADE inventory eligibility mode=%u occupied=%llx eligible=%llx",
                    active.mode,active.occupiedSlots,active.eligibleSlots);
                Log(mask);
            }
        }
        return;
    }
    if (!result.valid) {
        active.processStart=0;
        StopMotion(panel);
        Label(panel,L"txtPlacementNotice",L"");
        Label(panel,action==PrepareAction?L"txtPlacementNotice":L"txtNotice",
            result.error.empty()?L"操作未确认，请重新放入装备":result.error.c_str());
        return;
    }
    if (action==PrepareAction) {
        RenderPreview(root,panel,result.preview);
        return;
    }
    active.retained=result.retained;
    active.following=std::move(result.preview);
    active.previewError=std::move(result.error);
    active.resultBefore=result.before;
    active.resultAfter=result.after;
    ShowResult(panel,GetTickCount64());
}
}
