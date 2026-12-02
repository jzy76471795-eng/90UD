#pragma once

#pragma comment(lib, "ole32.lib")

static IDirect3DTexture9* cnStyleTextures[cnStyleResourceCount]{};

static void ReleaseCnStyleTextures() {
    for (auto& texture : cnStyleTextures) {
        if (texture) texture->Release();
        texture = nullptr;
    }
}

static bool LoadCnStyle(IDirect3DDevice9* device, unsigned index) {
    if (index >= std::size(cnStyleTextures)) return false;
    HRSRC loc = FindResourceW(module, MAKEINTRESOURCEW(201 + index), RT_RCDATA);
    if (!loc) return false;
    const DWORD length = SizeofResource(module, loc);
    HGLOBAL loaded = LoadResource(module, loc);
    const void* bytes = LockResource(loaded);
    if (!length || !bytes) return false;
    HGLOBAL storage = GlobalAlloc(GMEM_MOVEABLE, length);
    if (!storage) return false;
    void* buffer = GlobalLock(storage);
    if (!buffer) { GlobalFree(storage); return false; }
    memcpy(buffer, bytes, length);
    GlobalUnlock(storage);

    IStream* stream = nullptr;
    if (FAILED(CreateStreamOnHGlobal(storage, TRUE, &stream))) { GlobalFree(storage); return false; }
    ULONG_PTR graphics = 0;
    Gdiplus::GdiplusStartupInput settings;
    bool uploaded = false;
    if (Gdiplus::GdiplusStartup(&graphics, &settings, nullptr) == Gdiplus::Ok) {
        {
            Gdiplus::Bitmap image(stream, FALSE);
            const bool tooltip = index == cnStyleTooltip;
            const bool itemAtlas = index == cnCollectIconAtlas;
            const int w = tooltip ? cnStyleTooltipWidth : itemAtlas ? cnCollectIconWidth : index ? 371 : 356;
            const int h = tooltip ? cnStyleTooltipHeight : itemAtlas ? cnCollectIconHeight : index ? 411 : 318;
            if (image.GetLastStatus() == Gdiplus::Ok && image.GetWidth() == unsigned(w)
                && image.GetHeight() == unsigned(h)) {
                Gdiplus::Rect rect(0, 0, w, h);
                Gdiplus::BitmapData pixels{};
                if (image.LockBits(&rect, Gdiplus::ImageLockModeRead, PixelFormat32bppARGB, &pixels) == Gdiplus::Ok) {
                    const auto* first = static_cast<const BYTE*>(pixels.Scan0);
                    std::vector<BYTE> packed(static_cast<size_t>(w) * h * 4);
                    for (int y = 0; y < h; ++y) {
                        memcpy(packed.data() + size_t(y) * w * 4, first + ptrdiff_t(y) * pixels.Stride, w * 4);
                    }
                    uploaded = UploadTexture(device, packed.data(), w, h, &cnStyleTextures[index]);
                    image.UnlockBits(&pixels);
                }
            }
        }
        Gdiplus::GdiplusShutdown(graphics);
    }
    stream->Release();
    return uploaded;
}

static void DrawCnStyle(IDirect3DDevice9* device) {
    const unsigned index = feature.kind == 2 ? 0 : cnStyleResourceIndex[feature.page - 1][feature.offset];
    if (index >= std::size(cnStyleTextures)) return;
    if (!cnStyleTextures[index] && !LoadCnStyle(device, index)) return;
    Quad(device, cnStyleTextures[index], feature.bounds);
}

static void DrawCnStyleTooltip(IDirect3DDevice9* device, int x, int bottom) {
    const int left = std::clamp(x, 0, int(screenW) - cnStyleTooltipWidth);
    const int top = std::max(0, bottom - cnStyleTooltipHeight);
    auto& texture = cnStyleTextures[cnStyleTooltip];
    if (!texture && !LoadCnStyle(device, cnStyleTooltip)) return;
    Quad(device, texture, {left, top, left + cnStyleTooltipWidth, top + cnStyleTooltipHeight});
}
