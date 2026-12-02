#pragma once

namespace NativeBoxResult {
using NativeFeatureWindows::NativeLayoutChild;
using NativeFeatureWindows::NativeLayoutString;
using NativeFeatureWindows::WindowVector;
using AdventureUI::Function;

constexpr unsigned Type=0x372;
constexpr uintptr_t ListTable=0x03cb1ba4, ItemRowTable=0x039accac;
constexpr size_t PaintSlot=0xdc/sizeof(uintptr_t);
constexpr size_t DetailSlot=0xd8/sizeof(uintptr_t);
constexpr size_t RowMethods=0xec/sizeof(uintptr_t);
constexpr unsigned ResultRowSize=119, ResultRowLimit=64;
constexpr const wchar_t* Layout=L"UI/RandomBox/RandomBoxExpandResult_CHN.xui";
constexpr const wchar_t* Children[]{L"normalResultList",L"boosterResultLisst"};

struct Reward {
    uint32_t item;
    uint32_t count;
};
struct Result {
    std::array<Reward,ResultRowLimit> rows[2]{};
    unsigned sizes[2]{};
};

static bool Decode(const BYTE* data,size_t size,Result& result) {
    // The native CN reply starts with the page and repeat count, then two
    // vectors of full inventory records separated by the reserved word.
    if (size<15 || data[0]!=4 || data[1]!=4 || data[2]>1 || data[3]!=10 || data[4])
        return false;
    const bool hasBonus=data[2]!=0;
    size_t position=9;
    for (unsigned column=0;column<2;++column) {
        if (size-position<2) return false;
        uint16_t rows=0;
        memcpy(&rows,data+position,sizeof(rows));
        position+=sizeof(rows);
        if (rows>ResultRowLimit || rows>(size-position)/ResultRowSize) return false;
        result.sizes[column]=rows;
        for (unsigned index=0;index<rows;++index) {
            auto& row=result.rows[column][index];
            memcpy(&row.item,data+position+2,sizeof(row.item));
            memcpy(&row.count,data+position+6,sizeof(row.count));
            if (!row.item || !row.count || row.count>INT32_MAX) return false;
            position+=ResultRowSize;
        }
        if (column==0) {
            if (size-position<2 || data[position] || data[position+1]) return false;
            position+=2;
        }
    }
    const auto padding=size-position;
    // Opcode 0x0468 uses codec 8. Its decoded buffer can include up to
    // seven zero bytes from the server's eight-byte block alignment.
    const bool correctEnd=padding==0 || (padding<8 && size%8==0 &&
        std::all_of(data+position,data+size,[](BYTE value) { return value==0; }));
    return correctEnd && result.sizes[0] && hasBonus==(result.sizes[1]!=0);
}

static uintptr_t Vtable(void* object) {
    return *static_cast<uintptr_t*>(object);
}

template<class Callback>
static Callback Method(void* object,unsigned offset) {
    return *reinterpret_cast<Callback*>(Vtable(object)+offset);
}

static void __fastcall PaintRow(void* row,void*) {
    const auto own=reinterpret_cast<uintptr_t>(row);
    void* item=*reinterpret_cast<void**>(own+0x388);
    if (!item) return;
    const auto x=Function<int(__thiscall*)(void*)>(0x027617d0)(row);
    const auto y=Function<int(__thiscall*)(void*)>(0x02c83af0)(row);
    Method<void(__thiscall*)(void*,int,int,int,int,int)>(item,0x10)(item,x+5,y+5,0,1,1);

    // Use CN result-row offsets and format, with the matching 90US native
    // item name, rarity color and text renderer used by the stock list rows.
    auto* meta=Method<BYTE*(__thiscall*)(void*)>(item,0x24)(item);
    const auto count=Method<int(__thiscall*)(void*)>(item,0x44)(item);
    if (!meta) return;
    Function<void(__cdecl*)(void*,int,int,int)>(0x0319c7e0)(meta+0x14,4,0x32,1);
    uint32_t id=0;
    memcpy(&id,meta+0x14,sizeof(id));
    const auto* name=Function<const wchar_t*(__cdecl*)(uint32_t)>(0x01411210)(id);
    const auto* unit=Function<const wchar_t*(__cdecl*)(int)>(0x02e088a0)(0x4adb);
    const auto rarity=Function<uint32_t(__cdecl*)(uint32_t)>(0x014106c0)(id);
    const auto color=Function<uint32_t(__cdecl*)(uint32_t)>(0x01410710)(rarity);
    wchar_t text[256]{};
    if (!name || !unit || _snwprintf_s(text,_countof(text),_TRUNCATE,L"%ls %d%ls",name,count,unit)==0)
        return;
    void* font=nullptr;
    if (!Read(NativeFeatureWindows::Base()+0x04321f40,font) || !font) return;
    Method<void(__thiscall*)(void*,const void*)>(font,0x60)(font,reinterpret_cast<void*>(own+0x38c));
    Method<void(__thiscall*)(void*,int,int,uint32_t,const wchar_t*)>(font,0x6c)(font,x+41,y+15,color,text);
    Method<void(__thiscall*)(void*)>(font,0x64)(font);
}

static void __fastcall ShowRowDetail(void* row,void*) {
    const auto own=reinterpret_cast<uintptr_t>(row);
    void* list=*reinterpret_cast<void**>(own+0x3ac);
    void* item=*reinterpret_cast<void**>(own+0x388);
    if (!list || !item) return;
    const auto x=Function<int(__thiscall*)(void*)>(0x027617d0)(row);
    const auto y=Function<int(__thiscall*)(void*)>(0x02c83af0)(row);
    Function<void*(__cdecl*)(void*,int,int,void*,void*,unsigned)>(0x028a0090)(item,x+5,y+5,list,nullptr,0x3c);
}

static bool Append(void* list,Reward reward) {
    const auto base=NativeFeatureWindows::Base();
    static std::array<uintptr_t,RowMethods+1> table{};
    if (!table[0]) {
        auto* original=reinterpret_cast<const uintptr_t*>(base+ItemRowTable);
        if (original[PaintSlot]!=base+0x01eb1c50 || original[DetailSlot]!=base+0x01eb02d0 ||
            original[0xe8/sizeof(uintptr_t)]!=base+0x01eafcf0)
            return false;
        std::copy_n(original-1,table.size(),table.begin());
        table[1+PaintSlot]=reinterpret_cast<uintptr_t>(&PaintRow);
        table[1+DetailSlot]=reinterpret_cast<uintptr_t>(&ShowRowDetail);
    }
    auto* item=Function<void*(__cdecl*)(uint32_t)>(0x00d50760)(reward.item);
    if (!item) return false;
    Method<void(__thiscall*)(void*,uint32_t,int)>(item,0x3c)(item,reward.count,1);
    NativeLayoutChild row{};
    Function<NativeLayoutChild*(__cdecl*)(NativeLayoutChild*,void*)>(0x01eb0ce0)(&row,item);
    if (!row.object || !row.reference || Vtable(row.object)!=base+ItemRowTable) {
        Function<void(__thiscall*)(NativeLayoutChild*)>(0x010a9b90)(&row);
        return false;
    }
    *static_cast<uintptr_t*>(row.object)=reinterpret_cast<uintptr_t>(table.data()+1);
    // The list owns this row. The detail binding borrows its address for a
    // synchronous native tooltip call, so clearing the list releases the row.
    *reinterpret_cast<void**>(reinterpret_cast<uintptr_t>(row.object)+0x3ac)=list;
    // The native add consumes the incoming shared reference, and retains a
    // separate reference in its linked list until the rows are cleared.
    Function<void(__thiscall*)(void*,void*,void*)>(0x02ac0c90)(list,row.object,row.reference);
    return true;
}

static void* CreateLayout(uintptr_t base,void* manager,unsigned type,const wchar_t* layout) {
    constexpr std::array<BYTE,12> expected{0x55,0x8b,0xec,0x6a,0xff,0x68,0x26,0xe0,0x38,0x03,0x64,0xa1};
    std::array<BYTE,expected.size()> observed{};
    if (!Read(base+0x01ec5b50,observed) || observed!=expected) return nullptr;
    void* storage=Function<void*(__cdecl*)(size_t)>(0x02c72360)(0x1a0);
    if (!storage) return nullptr;
    NativeLayoutString name{};
    Function<NativeLayoutString*(__thiscall*)(NativeLayoutString*,const wchar_t*)>(0x00471490)(&name,layout);
    auto* object=Function<void*(__thiscall*)(void*,void*,unsigned,NativeLayoutString,uint32_t)>(0x01ec5b50)(
        storage,manager,type,name,0);
    if (object==storage && NativeFeatureWindows::MatchesObject(base,object)) return object;
    if (object==storage) Function<void*(__thiscall*)(void*,unsigned)>(0x014f7890)(object,1);
    return nullptr;
}

static void* OpenLayout(unsigned type,const wchar_t* layout) {
    using namespace NativeFeatureWindows;
    const auto base=Base();
    auto* manager=Manager(base);
    if (!manager || !AvailableType(base,type)) return nullptr;
    auto* object=Find(base,manager,type);
    if (!object) {
        const auto start=reinterpret_cast<uintptr_t>(manager)+BytesPerType*type;
        WindowVector active{},pool{};
        if (!Read(start+ActiveOffset,active) || !Read(start+PoolOffset,pool) ||
            !active.proxy || !pool.proxy || active.end!=active.begin || pool.end<pool.begin ||
            pool.end-pool.begin>sizeof(void*)) return nullptr;
        if (pool.end==pool.begin) {
            object=CreateLayout(base,manager,type,layout);
            if (!object) return nullptr;
            Function<void(__thiscall*)(void*,void* const*)>(AddToPoolFn)(reinterpret_cast<void*>(start+PoolOffset),&object);
        } else if (!Read(pool.begin,object) || !MatchesObject(base,object)) return nullptr;
        object=Function<void*(__thiscall*)(void*,unsigned,uintptr_t,uintptr_t)>(OpenFn)(manager,type,0,0);
        if (!MatchesObject(base,object) || Find(base,manager,type)!=object) return nullptr;
    }
    return object;
}

static bool Display(const Result& result) {
    const auto base=NativeFeatureWindows::Base();
    auto* object=OpenLayout(Type,Layout);
    void* root=nullptr;
    if (!object || !Read(reinterpret_cast<uintptr_t>(object)+0x30,root) || !root) return false;
    SIZE extent{};
    const auto canvas=NativeCanvasSize({});
    // 90US centers the content root inside its default 800x580 viewport.
    // Its padding already accounts for the XUI title and alignment offsets.
    if (AdventureUI::HasType(root,0x03cee0ec) && Read(reinterpret_cast<uintptr_t>(root)+0x3c,extent) &&
        extent.cx>=480 && extent.cy>=340 && canvas.cx>=extent.cx && canvas.cy>=extent.cy) {
        const int x=(canvas.cx-extent.cx)/2;
        const int y=(canvas.cy-extent.cy)/2;
        Function<void(__thiscall*)(void*,int,int)>(0x02c83fc0)(root,x,y);
        char line[128]{};
        sprintf_s(line,"NATIVE_BOX_RESULT centered at %d,%d on %ldx%ld",x,y,canvas.cx,canvas.cy);
        Log(line);
    }
    const auto get=Function<NativeLayoutChild*(__thiscall*)(void*,NativeLayoutChild*,const wchar_t*)>(0x02c84b50);
    const auto release=Function<void(__thiscall*)(NativeLayoutChild*)>(0x010a9b90);
    const auto clear=Function<void(__thiscall*)(void*)>(0x02ac0730);
    const auto reset=Function<void(__thiscall*)(void*,unsigned)>(0x02ac10c0);
    unsigned shown[2]{};
    for (unsigned column=0;column<2;++column) {
        NativeLayoutChild child{};
        get(root,&child,Children[column]);
        if (child.object && Vtable(child.object)==base+ListTable) {
            clear(child.object);
            for (unsigned i=0;i<result.sizes[column];++i) {
                if (Append(child.object,result.rows[column][i])) ++shown[column];
            }
            reset(child.object,0);
        }
        release(&child);
    }
    char line[128]{};
    sprintf_s(line,"NATIVE_BOX_RESULT added %u/%u normal and %u/%u bonus",
        shown[0],result.sizes[0],shown[1],result.sizes[1]);
    Log(line);
    return shown[0]==result.sizes[0] && shown[1]==result.sizes[1];
}

constexpr unsigned Opcode=0x0468;
static SRWLOCK resultLock=SRWLOCK_INIT;
static Result receivedResult;
static bool resultPending=false;

static void __cdecl Receive(unsigned opcode,unsigned status,unsigned,void*) {
    if (opcode!=Opcode || BYTE(status)!=4) return;
    const auto base=NativeFeatureWindows::Base();
    const BYTE* cursor=nullptr;
    int remaining=0;
    constexpr size_t maximum=15+ResultRowLimit*ResultRowSize*2+7;
    if (!Read(base+0x04321f00,cursor) || !cursor || !Read(base+0x04321f04,remaining) ||
        remaining<14 || static_cast<size_t>(remaining)>maximum) return;
    std::array<BYTE,maximum+1> packet{};
    SIZE_T copied=0;
    if (!ReadProcessMemory(GetCurrentProcess(),cursor,packet.data()+1,remaining,&copied) || copied!=remaining)
        return;
    Result result{};
    // Some dispatch paths report the leading status separately while still
    // leaving it on the read cursor. The complete shape disambiguates them.
    if (!Decode(packet.data()+1,copied,result)) {
        packet[0]=BYTE(status);
        result={};
        if (copied==maximum || !Decode(packet.data(),copied+1,result)) {
            char line[128]{};
            sprintf_s(line,"NATIVE_BOX_RESULT unsupported 0468 body len=%d prefix=%02x%02x%02x%02x%02x",
                remaining,packet[1],packet[2],packet[3],packet[4],packet[5]);
            Log(line);
            return;
        }
    }
    AcquireSRWLockExclusive(&resultLock);
    receivedResult=result;
    resultPending=true;
    ReleaseSRWLockExclusive(&resultLock);
    Log("NATIVE_BOX_RESULT accepted 0468 reply");
}

static bool InstallReceiver(uintptr_t base) {
    using Lookup=void*(__thiscall*)(void*,unsigned);
    using Callback=void(__cdecl*)(unsigned,unsigned,unsigned,void*);
    using Register=void(__thiscall*)(void*,unsigned,Callback,void*);
    void* dispatcher=nullptr;
    if (!Read(base+0x041893f8,dispatcher) || !dispatcher) return false;
    const auto lookup=Function<Lookup>(0x01ab4000);
    void* single=lookup(dispatcher,0x00d0);
    uintptr_t handler=0;
    if (!single || !Read(reinterpret_cast<uintptr_t>(single),handler) || handler!=base+0x01606da0) return false;
    if (auto* present=lookup(dispatcher,Opcode)) {
        return Read(reinterpret_cast<uintptr_t>(present),handler) && handler==reinterpret_cast<uintptr_t>(&Receive);
    }
    Function<Register>(0x01ab3f40)(dispatcher,Opcode,&Receive,nullptr);
    auto* installed=lookup(dispatcher,Opcode);
    return installed && Read(reinterpret_cast<uintptr_t>(installed),handler) &&
        handler==reinterpret_cast<uintptr_t>(&Receive);
}

static bool Tick() {
#if !defined(ASSIST_TEST) && !defined(ASSIST_HARNESS) && !defined(ASSIST_INPUT_REGRESSION)
    if (!FeatureTown() || !NativeFeatureWindows::Enabled()) return false;
    static bool ready=false;
    if (!ready && InstallReceiver(NativeFeatureWindows::Base())) {
        ready=true;
        Log("NATIVE_BOX_RESULT 0468 receiver registered");
    }
    Result result{};
    AcquireSRWLockExclusive(&resultLock);
    const bool pending=resultPending;
    if (pending) {
        result=receivedResult;
        resultPending=false;
    }
    ReleaseSRWLockExclusive(&resultLock);
    if (pending) Display(result);
    return ready;
#else
    return false;
#endif
}
}
