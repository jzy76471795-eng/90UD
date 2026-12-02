#include "raid_native_item_tip.inc"

constexpr const wchar_t* kRaidStyleTitles[] = {L"安徒恩", L"卢克", L"战利品商店"};
constexpr const wchar_t* kRaidStyleGuides[] = {
    L"[魔能吸食阻断装置礼盒]只能在安徒恩攻坚战频道中购买。",
    L"[黑白的守护礼盒]只能在卢克攻坚战频道中购买。",
    L"战利品商店购买数量限制于每周四重置。",
};
constexpr uint32_t kRaidUnavailableNameColor = 0xff646464u;
constexpr uint32_t kRaidShortageColor = 0xff3232ffu;

const RaidShopCategory& ActiveRaidCategory() {
    return gShop.raid_return ? kRaidReturnCategories[gShop.selected] : kRaidCategories[gShop.selected];
}

bool CanBuyRaidProduct(const RaidShopRow& row) {
    const auto& raid = gShop.snapshot.raid;
    return raid.present && raid.available[row.request_index];
}

void ShowRaidIcon(const RaidIconControls& choices, RaidIcon selected) {
    for (size_t i = 0; i < choices.size(); ++i) {
        auto* child = choices[i];
        const bool visible = static_cast<int>(i) == selected.sheet;
        if (visible) {
            SetStockImage(child, selected.frame);
        }
        SetStockVisible(reinterpret_cast<uintptr_t>(child), visible);
    }
}

bool RaidPriceBalance(const RaidPrice& price, uint32_t& balance) {
    if (!price.quantity || !gShop.snapshot.raid.present) {
        return false;
    }
    const auto& raid = gShop.snapshot.raid;
    if (price.material == 10304529) {
        balance = raid.balance;
        return true;
    }
    if (!raid.price_balances_present) {
        return false;
    }
    const auto* id = std::lower_bound(std::begin(kRaidMaterials), std::end(kRaidMaterials), price.material);
    if (id == std::end(kRaidMaterials) || *id != price.material) {
        return false;
    }
    balance = raid.price_balances[id - std::begin(kRaidMaterials)];
    return true;
}

uint32_t RaidPriceMissing(const RaidPrice& price) {
    uint32_t balance = 0;
    return RaidPriceBalance(price, balance) && balance < price.quantity ? price.quantity - balance : 0;
}

void FormatRaidQuantity(wchar_t (&display)[24], uint32_t quantity) {
    wchar_t digits[16]{};
    const int length = swprintf_s(digits, L"%u", quantity);
    int out = 0;
    for (int i = 0; i < length; ++i) {
        if (i && (length - i) % 3 == 0) {
            display[out++] = L',';
        }
        display[out++] = digits[i];
    }
    display[out] = 0;
}

void PaintRaidPrice(const RaidPriceControl& control, const RaidPrice& price, bool can_buy) {
    SetStockVisible(control.text, price.quantity != 0);
    for (size_t i = 0; i < control.materials.size(); ++i) {
        SetStockVisible(control.materials[i], price.quantity && kRaidMaterials[i] == price.material);
    }
    if (!price.quantity) {
        return;
    }

    wchar_t display[24]{};
    FormatRaidQuantity(display, price.quantity);
    SetStockText(control.text, display);
    uint32_t balance = 0;
    const bool enough = RaidPriceBalance(price, balance) ? balance >= price.quantity : can_buy;
    SetStockTextColor(control.text, enough ? 0xffffffffu : kRaidShortageColor);
}

void RestoreCrystalSlot(const ShopSlot& slot) {
    SetStockVisible(reinterpret_cast<uintptr_t>(slot.icon), true);
    SetStockVisible(slot.cost, true);
    SetStockVisible(slot.level, true);
    SetStockVisible(slot.limit, true);
    SetStockVisible(slot.raid_materials, false);
    ShowRaidIcon(slot.raid_icons, {-1, 0});
    for (const auto& price : slot.raid_prices) {
        PaintRaidPrice(price, {}, false);
    }
}

void OpenRaidShopConfirmation(int product_index) {
    const auto& category = ActiveRaidCategory();
    if (!gShop.buy_dialog.panel || product_index < 0 || product_index >= category.count) {
        return;
    }
    const auto& product = category.rows[product_index];
    if (!CanBuyRaidProduct(product)) {
        return;
    }
    wchar_t cost[144]{};
    const auto& first = product.prices[0];
    const auto& second = product.prices[1];
    if (second.quantity) {
        swprintf_s(cost, L"%u × %ls\n%u × %ls", first.quantity, first.label, second.quantity, second.label);
    } else {
        swprintf_s(cost, L"%u × %ls", first.quantity, first.label);
    }
    SetStockText(gShop.confirm_name, product.name);
    SetStockTextColor(gShop.confirm_name, StockRarityColor(product.rarity));
    SetStockText(gShop.confirm_cost, cost);
    BeginShopConfirmation(kAdventureBuy, kRaidFirstRequest + product.request_index);
    SetStockVisible(reinterpret_cast<uintptr_t>(gShop.confirm_icon), false);
    ShowRaidIcon(gShop.raid_confirm_icons, product.icon);
}

void HideRaidHoverTooltips();

void RefreshRaidShelf() {
    const auto& category = ActiveRaidCategory();
    const int maximum = ShopScrollMaximum();
    const bool was_ready = gShop.raid_scroll_ready;
    gShop.raid_scroll_ready = ApplyScrollRange(gShop.scroll, maximum);
    int scroll = 0;
    if (gShop.raid_scroll_ready) {
        auto* control = reinterpret_cast<void*>(gShop.scroll);
        if (!was_ready) {
            using ScrollStepsFn = void (__thiscall*)(void*, int, int);
            reinterpret_cast<ScrollStepsFn>(Address(kSetShopScrollSteps))(control, 1, 1);
            reinterpret_cast<SetScrollFn>(Address(kSetScrollPosition))(control, 0, false);
        }
        scroll = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition))(control);
    }
    gShop.raid_rendered_scroll = std::clamp(scroll, 0, maximum);
    const int top = gShop.raid_rendered_scroll * 2;
    SetStockImage(gShop.raid_title, gShop.selected);
    const bool show_balance = gShop.selected == 2 && gShop.snapshot.raid.present;
    if (show_balance) {
        wchar_t balance[40]{};
        swprintf_s(balance, L"宿命之恒 %u个", gShop.snapshot.raid.balance);
        SetStockText(gShop.caption, balance);
    }
    SetStockVisible(gShop.caption, show_balance);
    SetStockVisible(reinterpret_cast<uintptr_t>(gShop.raid_fate_wallet_icon), show_balance);
    const bool show_weekly = show_balance && gShop.snapshot.raid.weekly_limit != 0;
    if (show_weekly) {
        wchar_t earned[56]{};
        swprintf_s(earned, L"每周获得数量   %u / %u", gShop.snapshot.raid.weekly_earned, gShop.snapshot.raid.weekly_limit);
        SetStockText(gShop.raid_weekly, earned);
    }
    SetStockVisible(gShop.raid_weekly, show_weekly);
    SetStockText(gShop.description, kRaidStyleGuides[gShop.selected]);
    HideRaidHoverTooltips();
    const size_t section = gShop.selected < 2
        ? static_cast<size_t>(gShop.selected * 2 + (gShop.raid_return ? 1 : 0)) : 4;
    for (size_t i = 0; i < gShop.raid_sections.size(); ++i) {
        SetStockVisible(gShop.raid_sections[i], i == section);
    }
    for (int index = 0; index < kRaidSlots; ++index) {
        const auto& slot = gShop.slots[index];
        const int product = top + index;
        SetStockVisible(slot.panel, product < category.count);
        SetStockVisible(slot.hover, false);
        if (product >= category.count) {
            continue;
        }
        const auto& row = category.rows[product];
        const bool can_buy = CanBuyRaidProduct(row);
        const bool wrong_channel = row.required_channel && row.required_channel != gShop.snapshot.raid.channel;
        SetStockText(slot.name, row.name);
        SetStockTextColor(slot.name, wrong_channel ? kRaidUnavailableNameColor : StockRarityColor(row.rarity));
        SetStockVisible(reinterpret_cast<uintptr_t>(slot.icon), false);
        SetStockVisible(reinterpret_cast<uintptr_t>(slot.currency), false);
        SetStockVisible(slot.cost, false);
        SetStockVisible(slot.level, false);
        const bool show_trophy_limit = gShop.selected == 2 && gShop.snapshot.raid.trophy_limit != 0;
        if (show_trophy_limit) {
            wchar_t limit[40]{};
            swprintf_s(limit, L"(角色1周 %u/%u个)", gShop.snapshot.raid.trophy_used, gShop.snapshot.raid.trophy_limit);
            SetStockText(slot.limit, limit);
            SetStockTextColor(slot.limit, StockRarityColor(row.rarity));
        }
        SetStockVisible(slot.limit, show_trophy_limit);
        SetStockVisible(slot.raid_materials, false);
        ShowRaidIcon(slot.raid_icons, row.icon);

        const auto& first = row.prices[0];
        const auto& second = row.prices[1];
        if (second.quantity) {
            PaintRaidPrice(slot.raid_prices[0], first, can_buy);
            PaintRaidPrice(slot.raid_prices[1], second, can_buy);
        } else {
            PaintRaidPrice(slot.raid_prices[0], {}, can_buy);
            PaintRaidPrice(slot.raid_prices[1], first, can_buy);
        }
    }
    gShop.hover = -1;
}

void HideRaidHoverTooltips() {
    SetStockVisible(gShop.raid_shortage, false);
    SetStockVisible(gShop.raid_shortage_narrow, false);
    SetStockVisible(gShop.raid_shortage_gold, false);
    UpdateNativeRaidTooltip(0);
}

void UpdateRaidShortageTooltip(int hovered, const POINT& cursor) {
    if (hovered < 0 || !gShop.raid_origin || !gShop.snapshot.raid.present) {
        HideRaidHoverTooltips();
        return;
    }
    const auto& category = ActiveRaidCategory();
    const auto scroll = reinterpret_cast<ScrollPositionFn>(Address(kScrollPosition))(
        reinterpret_cast<void*>(gShop.scroll));
    const int index = std::clamp(scroll, 0, ShopScrollMaximum()) * 2 + hovered;
    RECT slot{}, origin{};
    if (index >= category.count || !ControlRect(gShop.slots[hovered].panel, slot)
        || !ControlRect(gShop.raid_origin, origin)) {
        HideRaidHoverTooltips();
        return;
    }

    const auto& row = category.rows[index];
    const auto& first = row.prices[0];
    const auto& second = row.prices[1];
    const auto position = reinterpret_cast<SetPositionFn>(Address(kSetLocalPosition));
    const auto& controls = gShop.slots[hovered];
    const RaidPrice* hovered_price = nullptr;
    uint32_t tooltip_item = 0;
    RECT anchor{};
    const RaidPrice* prices[] = {second.quantity ? &first : nullptr, second.quantity ? &second : &first};
    for (size_t side = 0; side < std::size(prices); ++side) {
        if (!prices[side] || !prices[side]->quantity) {
            continue;
        }
        const auto* material = std::lower_bound(std::begin(kRaidMaterials), std::end(kRaidMaterials), prices[side]->material);
        if (material != std::end(kRaidMaterials) && *material == prices[side]->material
            && ControlRect(controls.raid_prices[side].materials[material - std::begin(kRaidMaterials)], anchor)
            && PtInRect(&anchor, cursor)) {
            hovered_price = prices[side];
            tooltip_item = *material;
            break;
        }
    }
    if (!hovered_price && row.icon.sheet >= 0
        && ControlRect(reinterpret_cast<uintptr_t>(controls.raid_icons[row.icon.sheet]), anchor)
        && PtInRect(&anchor, cursor)) {
        tooltip_item = kRaidProductItems[row.request_index];
    }
    UpdateNativeRaidTooltip(tooltip_item, anchor);

    const RaidPrice* shortage = hovered_price;
    if (!shortage || !RaidPriceMissing(*shortage)) {
        shortage = RaidPriceMissing(first) ? &first : &second;
    }
    const uint32_t difference = RaidPriceMissing(*shortage);
    const bool gold = shortage->material == 0;
    const bool narrow = difference < 100;
    const uintptr_t box = gold ? gShop.raid_shortage_gold
        : narrow ? gShop.raid_shortage_narrow : gShop.raid_shortage;
    const uintptr_t text = gold ? gShop.raid_shortage_gold_text
        : narrow ? gShop.raid_shortage_narrow_text : gShop.raid_shortage_text;
    SetStockVisible(gShop.raid_shortage, difference && box == gShop.raid_shortage);
    SetStockVisible(gShop.raid_shortage_narrow, difference && box == gShop.raid_shortage_narrow);
    SetStockVisible(gShop.raid_shortage_gold, difference && box == gShop.raid_shortage_gold);
    if (!difference || !box || !text) {
        return;
    }
    wchar_t amount[24]{}, message[64]{};
    FormatRaidQuantity(amount, difference);
    swprintf_s(message, gold ? L"金币不足 : %ls金币" : L"材料不足 : %ls个", amount);
    SetStockText(text, message);
    SetStockTextColor(text, kRaidShortageColor);
    position(reinterpret_cast<void*>(box), slot.right - origin.left - (gold ? 155 : narrow ? 94 : 106),
             slot.top - origin.top - 22);
}

int RaidTabHit(const POINT& cursor) {
    if (gShop.selected < 0 || gShop.selected >= 2) {
        return -1;
    }
    const auto section = gShop.selected * 2 + (gShop.raid_return ? 1 : 0);
    RECT bounds{};
    if (!ControlRect(gShop.raid_sections[section], bounds) || !PtInRect(&bounds, cursor)) {
        return -1;
    }
    constexpr int kTabMainWidths[] = {84, 72};
    const auto x = cursor.x - bounds.left;
    const int width = kTabMainWidths[gShop.selected];
    return x < width ? kRaidShopMain : x >= width + 3 ? kRaidShopReturns : -1;
}

void SelectRaidTab(bool show_returns) {
    if (gShop.raid_return == show_returns || gShop.selected >= 2) {
        return;
    }
    gShop.raid_return = show_returns;
    if (ApplyScrollRange(gShop.scroll, ShopScrollMaximum())) {
        reinterpret_cast<SetScrollFn>(Address(kSetScrollPosition))(reinterpret_cast<void*>(gShop.scroll), 0, false);
    }
    RefreshRaidShelf();
}

RaidIconControls BindRaidIcons(void* root, const wchar_t* prefix) {
    RaidIconControls handles{};
    for (size_t i = 0; i < handles.size(); ++i) {
        wchar_t id[64]{};
        swprintf_s(id, L"%ls_%zu", prefix, i);
        handles[i] = FindImage(root, id);
    }
    return handles;
}
