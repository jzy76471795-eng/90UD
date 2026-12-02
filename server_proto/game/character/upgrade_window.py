"""Bind the four town upgrade panels to the existing settlement handlers."""
from __future__ import annotations

from functools import lru_cache
from hashlib import sha256
from math import floor
import json
import re
import struct

from control.contracts import ControlApiError
from game.character.amplify_option import (
    AMPLIFY_TYPES, get_amplify_option_config, parse_amplify_state,
)
from game.character.guild_medal_upgrade import (
    GUILD_MEDAL_CONTRIBUTION_ITEM_ID,
    guild_medal_four_stat_bonus,
    guild_medal_rule_for_target_level,
)
from game.character.item_metadata import (
    CHARACTER_JOB_LABELS,
    GUILD_MEDAL_INVENTORY_LIST_TYPE,
    resolve_item_metadata,
)
from game.character.upgrade_config import (
    get_amplify_upgrade_config,
    get_upgrade_config,
    is_upgrade_target_type,
    is_weapon_type,
    rarity_name_for_index,
)
from game.character.upgrade_ticket import find_upgrade_protection_ticket_rule
from game.character.weapon_forging import get_weapon_forging_config, parse_forging_level
from game.player_exchange import service_for
from pvf import pvf_runtime


ACTIONS = frozenset(("upgrade-window-prepare", "upgrade-window-apply"))
PREPARE = re.compile(r"([0-3])/([0-9]{1,3})")
APPLY = re.compile(r"([0-9]{1,20}/[1-9][0-9]{0,19}:[0-9]{1,20})/([0-3])/([0-9]{1,3})/([0-9a-f]{32})")
NORMAL, AMPLIFY, MEDAL, FORGE = range(4)
OPEN_WINDOW = 255
UPGRADE_RESULT = re.compile(r"; OK .*?level=(\d+)->(\d+) outcome=([0-3])\b")
FORGE_RESULT = re.compile(r"; S1/01B7 outcome=([01]) .*?level=(\d+)->(\d+)\b")
NATIVE_EQUIPMENT_TYPE = {
    "[weapon]": 12, "[coat]": 14, "[shoulder]": 15, "[pants]": 16,
    "[shoes]": 17, "[waist]": 18, "[amulet]": 19, "[wrist]": 20,
    "[ring]": 21, "[support]": 22, "[magic stone]": 23, "[earring]": 25,
}


def _reject(code: str, message: str, status: int = 409):
    raise ControlApiError(code, message, status=status)


def parse_target(action, target):
    match = (PREPARE if action == "upgrade-window-prepare" else APPLY).fullmatch(target) if isinstance(target, str) else None
    if not match:
        _reject("INVALID_REQUEST", "选择的装备位置无效", 400)
    if action == "upgrade-window-prepare":
        mode, slot = map(int, match.groups())
        if slot == OPEN_WINDOW and mode == MEDAL:
            _reject("INVALID_REQUEST", "此窗口没有装备筛选", 400)
        return "", mode, slot, ""
    connection, mode, slot, stamp = match.groups()
    return connection, int(mode), int(slot), stamp


@lru_cache(maxsize=4)
def _forge_status_rows(pvf_text):
    match = re.search(r"\[activestatus upgrade dungeon\]\s*(.*?)\s*\[/activestatus upgrade dungeon\]",
                      pvf_text, re.DOTALL | re.IGNORECASE)
    return tuple(map(int, match[1].split())) if match else ()


def _forge_preview(forge, item, level):
    tier = forge.tier_for_target_level(level)
    if tier is None:
        return 0, 0
    grade = item.grade or item.minimum_level
    rarity_weight = forge.stat_weights_by_rarity[min(len(forge.stat_weights_by_rarity) - 1, item.rarity)]
    # The 90US dungeon weapon matrix supplies one common weight for all
    # weapon families. 02E41E60 uses the equipment grade and rounds the output.
    weapon_weights = set(forge.weapon_weights)
    if len(weapon_weights) == 1:
        attack = floor((1.0 + grade / forge.level_weight) * tier.independent_attack_base
                       * rarity_weight * next(iter(weapon_weights)) + 0.5)
    else:
        attack = forge.independent_attack_for(minimum_level=grade, rarity=item.rarity, forging_level=level)

    # 02E2E8F0 and 02E2E970 multiply the dungeon PVF permille entry by
    # rarity and the equipment-grade correction, then show one decimal.
    rows = _forge_status_rows(pvf_runtime.read_text("etc/upgrade_separate.etc"))
    grade_weight = 1.0 - (85 - grade) / 240
    status = floor(rows[level - 1] * rarity_weight * grade_weight + 0.5) if level <= len(rows) else 0
    return attack, status


def _upgrade_stats(item, row, mode, level):
    def change(label, current, following, *, percent_digits=0):
        if current != following:
            data = {"label": label, "before": current, "after": following}
            if percent_digits:
                data["percent_digits"] = percent_digits
            stats.append(data)

    stats = []
    if mode == MEDAL:
        change("力量、智力、体力、精神", guild_medal_four_stat_bonus(level),
               guild_medal_four_stat_bonus(level + 1))
        return stats

    if mode == FORGE:
        forge = get_weapon_forging_config()
        attack, status = _forge_preview(forge, item, level)
        next_attack, next_status = _forge_preview(forge, item, level + 1)
        change("独立攻击力", attack, next_attack)
        change("异常状态攻击力", status, next_status, percent_digits=1)
    if mode == AMPLIFY:
        amp_type, _value = parse_amplify_state(row.get("extra_json"))
        labels = {1: "异次元体力", 2: "异次元精神", 3: "异次元力量", 4: "异次元智力"}
        if amp_type in labels:
            cfg = get_amplify_option_config()
            correction = get_amplify_upgrade_config().destroy.correction_grade_by_rarity.get(
                rarity_name_for_index(item.rarity), 0,
            )
            args = {
                "rarity": item.rarity, "amplify_type": amp_type,
                "grade": item.grade or item.minimum_level, "grade_correction": correction,
                "native_equipment_type": NATIVE_EQUIPMENT_TYPE.get(item.equipment_type, 0),
            }
            stats.append({
                "label": labels[amp_type],
                "before": cfg.displayed_attribute_value(level=level, **args),
                "after": cfg.displayed_attribute_value(level=level + 1, **args),
            })
    return stats


def _protection_held(repo, cid, mode, inventory, *, hardcore):
    if mode not in (NORMAL, AMPLIFY):
        return 0
    character = repo.get_character_level_job(cid)
    if character is None:
        return 0
    level, job = character
    total = 0
    for entry in inventory:
        if entry["item_kind"] != "stackable" or not entry["stack_count"]:
            continue
        rule = find_upgrade_protection_ticket_rule(entry["item_template_id"])
        if rule is not None and int(rule.mode) == mode and rule.is_usable(
            level=level, job=job, hardcore=hardcore
        )[0]:
            total += int(entry["stack_count"])
    return total


def _validate_target(row, mode, config=None):
    if not row or row["item_kind"] != "equipment" or row.get("seal_flag"):
        _reject("UPGRADE_TARGET", "此装备无法用于本次升级")
    item = resolve_item_metadata(int(row["item_template_id"]))
    if not item.is_equipment:
        _reject("UPGRADE_TARGET", "此装备无法用于本次升级")
    if mode == MEDAL:
        return item
    maximum_durability = int(item.durability or 0)
    if maximum_durability > 0 and int(row.get("durability") or 0) < maximum_durability:
        _reject("UPGRADE_DURABILITY", "请先将装备耐久度修满")
    if mode == FORGE:
        if not is_weapon_type(item.equipment_type):
            _reject("UPGRADE_TARGET", "请放入可锻造的武器")
        level = parse_forging_level(row.get("extra_json"))
        config = config or get_weapon_forging_config()
        if config.tier_for_target_level(level + 1) is None:
            _reject("UPGRADE_LIMIT", "该武器已达到锻造上限")
        return item
    if not is_upgrade_target_type(item.equipment_type) or item.is_guild_medal:
        _reject("UPGRADE_TARGET", "此装备无法用于本次升级")
    amplify_type, amplify_value = parse_amplify_state(row.get("extra_json"))
    amplified = amplify_type in AMPLIFY_TYPES and amplify_value > 0
    if mode == AMPLIFY and not amplified:
        _reject("UPGRADE_TARGET", "请放入带有异次元属性的装备")
    if mode == NORMAL and amplified:
        _reject("UPGRADE_TARGET", "该装备需要使用增幅器")
    config = config or (get_amplify_upgrade_config() if mode == AMPLIFY else get_upgrade_config())
    level = int(row.get("option_value") or 0) & 0x1F
    if level >= config.max_level(item.rarity) or not config.row_for_target_level(level + 1):
        _reject("UPGRADE_LIMIT", "该装备已达到升级上限")
    return item


def _eligible_slots(inventory, mode):
    if mode == FORGE:
        config = get_weapon_forging_config()
    elif mode == AMPLIFY:
        config = get_amplify_upgrade_config()
    else:
        config = get_upgrade_config()
    occupied = eligible = 0
    for row in inventory:
        slot = int(row["slot_index"])
        if not 9 <= slot <= 64:
            continue
        bit = 1 << (slot - 9)
        occupied |= bit
        try:
            _validate_target(row, mode, config)
        except ControlApiError:
            continue
        eligible |= bit
    return occupied, eligible


def _plan(repo, cid, mode, slot, *, hardcore=False, preview=False, item_uid=None):
    container = GUILD_MEDAL_INVENTORY_LIST_TYPE if mode == MEDAL else 0
    maximum_slot = 48 if mode == MEDAL else 64
    minimum_slot = 0 if mode == MEDAL else 9
    if not minimum_slot <= slot <= maximum_slot:
        _reject("UPGRADE_TARGET", "请将可用的装备放入强化器")
    row = repo.get_inventory_item_at(cid, list_type=container, slot_index=slot)
    if item_uid is not None and (not row or row["item_uid"] != item_uid):
        _reject("TARGET_CHANGED", "装备已移动或更换，请重新放入")
    item = _validate_target(row, mode)
    iid = item.item_id

    level = int(row.get("option_value") or 0) & 0x1F
    gold = 0
    if mode == MEDAL:
        if not item.is_guild_medal:
            _reject("UPGRADE_TARGET", "请放入公会勋章")
        rule = guild_medal_rule_for_target_level(level + 1)
        if rule is None:
            _reject("UPGRADE_LIMIT", "该勋章已达到强化上限")
        material, cost = GUILD_MEDAL_CONTRIBUTION_ITEM_ID, rule.contribution_cost
    elif mode == FORGE:
        level = parse_forging_level(row.get("extra_json"))
        config = get_weapon_forging_config()
        material, cost = config.material_for(grade=int(item.grade or item.minimum_level), target_level=level + 1)
    else:
        config = get_amplify_upgrade_config() if mode == AMPLIFY else get_upgrade_config()
        tier = config.row_for_target_level(level + 1)
        gold = config.gold_cost(minimum_level=item.minimum_level, rarity=item.rarity,
                                equipment_type=item.equipment_type, current_level=level)
        if gold is None:
            _reject("UPGRADE_TARGET", "此装备无法用于本次升级")
        material, cost = tier.material_item_id, tier.material_count

    inventory = repo.list_inventory_items(cid, list_type=0)
    stacks = [entry for entry in inventory if entry["item_template_id"] == material]
    owned = sum(int(entry["stack_count"]) for entry in stacks)
    sufficient = next((entry for entry in stacks if entry["stack_count"] >= cost), None)
    if mode == MEDAL and sufficient is None and stacks and owned >= cost:
        # The original medal settlement can draw contribution from multiple slots.
        sufficient = stacks[0]
    gold_held = 0
    if gold:
        okay, _, wallet = repo.get_account_wallet(cid)
        if okay:
            gold_held = int(wallet["gold"])
    digest_input = [row["item_uid"], iid, level, str(row.get("extra_json") or ""),
                    row.get("equipment_lock_id", 0), row.get("durability", 0), material, cost, gold]
    stamp = sha256(json.dumps(digest_input, separators=(",", ":")).encode("utf-8")).hexdigest()[:32]
    state = {
        "item": iid,
        "name": item.name,
        "level": level,
        "material": material,
        "material_name": resolve_item_metadata(material).name,
        "cost": int(cost),
        "gold": int(gold),
        "material_held": owned,
        "protection_held": _protection_held(repo, cid, mode, inventory, hardcore=hardcore),
        "gold_held": gold_held,
        "available": bool(sufficient) and gold_held >= gold,
    }
    if preview:
        state["stats"] = _upgrade_stats(item, row, mode, level)
        if mode in (NORMAL, AMPLIFY):
            state["equipment_type"] = NATIVE_EQUIPMENT_TYPE.get(item.equipment_type, 0)
            state["equipment_grade"] = item.grade or item.minimum_level
            state["equipment_rarity"] = item.rarity
            state["weapon_job"] = next((index for index, job in enumerate(CHARACTER_JOB_LABELS)
                                        if job in item.usable_jobs), 255)
            state["weapon_subtype"] = max(0, item.equipment_sub_type)
    return state, stamp, int(sufficient["slot_index"]) if sufficient else -1, row["item_uid"]


def execute(game, session, action, connection, requested):
    expected, mode, slot, stamp = requested
    if not connection or expected and connection != expected:
        _reject("TARGET_CHANGED", "当前角色已变化，请重新选择装备")
    cid = int(session.selected_character_id)
    repo = game._repo()
    hardcore = bool(getattr(session, "hardcore_mode", False) or getattr(session, "is_hardcore_mode", False))
    if action == "upgrade-window-prepare":
        if slot == OPEN_WINDOW:
            inventory = repo.list_inventory_items(cid, list_type=0)
            occupied, eligible = _eligible_slots(inventory, mode)
            return [], {
                "protection_held": _protection_held(repo, cid, mode, inventory, hardcore=hardcore),
                "occupied_slots": occupied,
                "eligible_slots": eligible,
            }, "upgrade window opening state"
        state, current, _, _uid = _plan(repo, cid, mode, slot, hardcore=hardcore, preview=True)
        state["target"] = f"{connection}/{mode}/{slot}/{current}"
        return [], state, "upgrade window prepared"

    exchange = service_for(game)
    with exchange.lock:
        if exchange.busy(exchange.owned(session)) or session.pending_disjoint_item_bodies:
            _reject("TRADE_ACTIVE", "请结束当前交易或分解后再操作")
        state, current, source, uid = _plan(repo, cid, mode, slot, hardcore=hardcore)
        if current != stamp:
            _reject("TARGET_CHANGED", "装备状态已变化，请重新选择")
        if source < 0:
            _reject("UPGRADE_MATERIAL", "升级材料不足")
        if state["gold_held"] < state["gold"]:
            _reject("UPGRADE_GOLD", "金币不足")
        item = state["item"]
        if mode == FORGE:
            body = struct.pack("<BHIHIB", 0, slot, item, source, 0, 0)
            packets, note = game._handle_item_dictionary_01b7(body, session=session)
            matched = FORGE_RESULT.search(note)
            if matched:
                outcome, before, after = map(int, matched.groups())
        else:
            container = GUILD_MEDAL_INVENTORY_LIST_TYPE if mode == MEDAL else 0
            body = struct.pack("<BBhIhhi", int(mode == AMPLIFY), container, slot, item, source, -1, 0)
            packets, note = game._handle_upgrade_item_0050(body + struct.pack("<i", -1), session=session)
            matched = UPGRADE_RESULT.search(note)
            if matched:
                before, after, outcome = map(int, matched.groups())
        if not matched or not packets:
            _reject("UPGRADE_FAILED", "升级操作未提交，请检查装备和消耗材料")
        result = {"before": before, "after": after, "outcome": outcome, "retained": False}
        if mode in (NORMAL, AMPLIFY):
            row = repo.get_inventory_item_at(cid, list_type=0, slot_index=slot)
            result["retained"] = bool(row and row["item_uid"] == uid)
            if result["retained"]:
                try:
                    following, next_stamp, _, _uid = _plan(
                        repo, cid, mode, slot, hardcore=hardcore, preview=True, item_uid=uid,
                    )
                except ControlApiError as exc:
                    result["preview_error"] = str(exc)
                else:
                    following["target"] = f"{connection}/{mode}/{slot}/{next_stamp}"
                    result["next"] = following
    # The panel consumes the authoritative result; publish the normal inventory refreshes.
    return packets[1:], result, note
