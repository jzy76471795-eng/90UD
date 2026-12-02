#pragma once

static POINT CollectionCursor() {
    POINT mouse{};
    if (!CursorInCanvas(mouse)) return {-1, -1};
    return {mouse.x - feature.bounds.left, mouse.y - feature.bounds.top};
}

static RECT CollectionScreen(RECT local) {
    OffsetRect(&local,feature.bounds.left,feature.bounds.top);
    return local;
}

static std::wstring CollectionBonusText() {
    const auto& v = feature.snapshot.collectionBonus;
    wchar_t text[96]{};
    if (feature.page == 1) {
        swprintf_s(text,L"力量 +%d、 智力 +%d、 体力 +%d、 精神 +%d",v[0],v[1],v[2],v[3]);
    } else if (v[4] == v[5]) {
        swprintf_s(text,L"物理、魔法攻击力 +%d、 独立攻击力 +%d",v[4],v[6]);
    } else {
        swprintf_s(text,L"物理攻击力 +%d、 魔法攻击力 +%d、 独立攻击力 +%d",v[4],v[5],v[6]);
    }
    return text;
}

static std::wstring CollectionTimeText(uint64_t deadline) {
    const auto now = static_cast<uint64_t>(time(nullptr));
    if (deadline <= now) return L"收集箱的使用期限已结束";
    const auto hours = (deadline - now) / 3600;
    return L"有效期限还剩" + std::to_wstring(hours / 24) + L"天 " + std::to_wstring(hours % 24) + L"小时";
}

static void CollectionText(HDC dc, const std::wstring& text, RECT area, COLORREF color, UINT flags) {
    SetTextColor(dc,color);
    DrawTextW(dc,text.c_str(),int(text.size()),&area,flags | DT_NOPREFIX);
}

static RECT CollectionHintBounds(const FeatureBead* bead, bool help) {
    if (help) return {52,49,361,160};
    if (!bead) return {};
    RECT cell = CollectionCard(*bead);
    const int x = std::clamp(int(cell.left),105,181);
    const int y = std::clamp(int(cell.bottom)+1,88,330);
    return {x,y,x+179,y+41};
}

static void PaintCollectionContent(IDirect3DDevice9* d, const FeatureBead* bead, bool help) {
    constexpr int width = 371, height = 411;
    BITMAPINFO info{};
    info.bmiHeader = {sizeof(BITMAPINFOHEADER),width,-height,1,32,BI_RGB};
    HDC dc = CreateCompatibleDC(nullptr);
    if (!dc) return;
    void* pixels = nullptr;
    HBITMAP bitmap = CreateDIBSection(dc,&info,DIB_RGB_COLORS,&pixels,nullptr,0);
    if (bitmap) {
        HGDIOBJ oldBitmap = SelectObject(dc,bitmap);
        HFONT font = CreateFontW(-12,0,0,0,FW_NORMAL,FALSE,FALSE,FALSE,DEFAULT_CHARSET,
                    OUT_DEFAULT_PRECIS,CLIP_DEFAULT_PRECIS,NONANTIALIASED_QUALITY,DEFAULT_PITCH,L"宋体");
        HGDIOBJ oldFont = font ? SelectObject(dc,font) : nullptr;
        Fill(dc,0,0,width,height,RGB(1,0,1));
        SetBkMode(dc,TRANSPARENT);
        const auto flags = DT_SINGLELINE | DT_VCENTER;
        if (CollectionReady()) {
            const auto& boxes = feature.snapshot.boxes;
            const auto box = std::find_if(boxes.begin(),boxes.end(),[](const FeatureBox& v){return v.id==feature.page;});
            if (box!=boxes.end()) {
                CollectionText(dc,CollectionBonusText(),{100,42,368,55},RGB(255,255,0),flags|DT_CENTER);
                CollectionText(dc,CollectionTimeText(box->expires),{100,68,356,81},RGB(255,0,0),flags|DT_CENTER);
                const std::wstring progress = L"已登记 " + std::to_wstring(box->registered) + L"/" +
                                              std::to_wstring(box->total);
                CollectionText(dc,progress,{231,379,351,395},RGB(221,197,147),flags|DT_RIGHT);
            }
        }
        if (!feature.status.empty()) {
            CollectionText(dc,feature.status,{3,395,360,410},RGB(255,235,175),flags|DT_END_ELLIPSIS);
        }
        if (bead || help) {
            const RECT box = CollectionHintBounds(bead,help);
            Fill(dc,box.left,box.top,box.right-box.left,box.bottom-box.top,RGB(179,159,120));
            Fill(dc,box.left+1,box.top+1,box.right-box.left-2,box.bottom-box.top-2,RGB(3,3,3));
            if (help) {
                CollectionText(dc,cnCollectHelp[feature.page-1],
                    {box.left+8,box.top+7,box.right-8,box.bottom-4},RGB(255,255,255),DT_WORDBREAK);
            } else {
                CollectionText(dc,bead->name,{box.left+8,box.top+3,box.right-5,box.top+20},
                               RGB(255,255,255),flags|DT_END_ELLIPSIS);
                const wchar_t* detail = bead->registered ? L"已登记" :
                    bead->source != NoInventorySlot ? L"点击登记" : L"背包中暂无该道具";
                CollectionText(dc,detail,{box.left+8,box.top+20,box.right-5,box.bottom-2},
                               RGB(221,197,147),flags);
            }
        }
        GdiFlush();
        auto* rgba=static_cast<DWORD*>(pixels);
        for (int i=0;i<width*height;++i) {
            const auto color=rgba[i]&0xffffffu;
            rgba[i]=color==0x010001u ? 0 : 0xff000000u|color;
        }
        if (feature.texture) { feature.texture->Release(); feature.texture=nullptr; }
        UploadTexture(d,pixels,width,height,&feature.texture);
        if (oldFont) SelectObject(dc,oldFont);
        if (font) DeleteObject(font);
        SelectObject(dc,oldBitmap);
        DeleteObject(bitmap);
    }
    DeleteDC(dc);
}

static void DrawCollectionIcon(IDirect3DDevice9* device, IDirect3DTexture9* atlas, const FeatureBead& bead) {
    if (!bead.registered && bead.source == NoInventorySlot) return;
    auto item=std::lower_bound(std::begin(cnCollectItemIcons),std::end(cnCollectItemIcons),bead.id,
        [](const CnCollectItemIcon& row,unsigned id){return row.id<id;});
    if (item==std::end(cnCollectItemIcons)||item->id!=bead.id) return;
    const RECT frame=CollectionCard(bead);
    const int x=int((frame.left+frame.right-item->w)/2), y=int((frame.top+frame.bottom-item->h)/2);
    const RECT art={x,y,x+item->w,y+item->h};
    RECT painted{};
    if (!IntersectRect(&painted,&art,&cnCollectGrids[feature.page-1].clip)) return;
    const float u0=float(item->x+painted.left-art.left)/cnCollectIconWidth;
    const float u1=float(item->x+painted.right-art.left)/cnCollectIconWidth;
    const float v0=float(item->y+painted.top-art.top)/cnCollectIconHeight;
    const float v1=float(item->y+painted.bottom-art.top)/cnCollectIconHeight;
    painted=CanvasToBack(CollectionScreen(painted));
    const DWORD color=bead.registered?0xffffffffu:0xaaffffffu;
    Vertex vertices[]={
        {float(painted.left)-.5f,float(painted.top)-.5f,0,1,color,u0,v0},
        {float(painted.right)-.5f,float(painted.top)-.5f,0,1,color,u1,v0},
        {float(painted.left)-.5f,float(painted.bottom)-.5f,0,1,color,u0,v1},
        {float(painted.right)-.5f,float(painted.bottom)-.5f,0,1,color,u1,v1},
    };
    device->SetTexture(0,atlas);
    device->DrawPrimitiveUP(D3DPT_TRIANGLESTRIP,2,vertices,sizeof(Vertex));
}

static void DrawCollectionContent(IDirect3DDevice9* device) {
    if (CollectionReady()) {
        auto& atlas=cnStyleTextures[cnCollectIconAtlas];
        if (atlas || LoadCnStyle(device,cnCollectIconAtlas)) {
            for (const auto& bead:feature.snapshot.beads) DrawCollectionIcon(device,atlas,bead);
        }
    }
    const POINT mouse=CollectionCursor();
    const FeatureBead* hovered=CollectionHit(mouse);
    const bool help=Inside({336,22,358,46},mouse.x,mouse.y);
    static unsigned lastHover=0,lastPage=0,lastOffset=0;
    static bool lastHelp=false;
    const unsigned hoveredId=hovered?hovered->id:0;
    if (feature.dirty || !feature.texture || lastHover!=hoveredId || lastPage!=feature.page ||
        lastOffset!=feature.offset || lastHelp!=help) {
        PaintCollectionContent(device,hovered,help);
        feature.dirty=false;
        lastHover=hoveredId;
        lastPage=feature.page;
        lastOffset=feature.offset;
        lastHelp=help;
    }
    Quad(device,feature.texture,feature.bounds);
}
