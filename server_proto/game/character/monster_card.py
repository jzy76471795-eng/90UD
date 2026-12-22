"""Settle the native card binder request against the paired PVF."""
from collections import Counter
from functools import lru_cache
import json
import re
import sqlite3
from secrets import randbelow
from time import time

from game.character.enchant_by_bead import (
    _field_body, _parse_lst_id_path_map, merge_enchant_state, parse_enchant_card_rule, parse_enchant_upgrade_count,
)
from game.character.item_metadata import resolve_item_metadata
from game.native_mailbox import identity
from game.quest.adventure_season1 import record_game_actions
from pvf.pvf_runtime import read_text


# Tier-up rates from the local 90-compatible reference. The active PVF owns
# the input limits and weighted output pools.
TIER_UP_PERCENT = {0: (20, 40, 60, 80), 1: (10, 25, 40), 2: (5, 15), 3: (0,)}


def settlement_rejection_errors(repo):
    errors = (ValueError, sqlite3.Error)
    if getattr(repo, "mysql_backend", None) is not None:
        from pymysql import MySQLError
        from mysql_backend import MySQLWriteGateUnavailable

        errors += (MySQLError, MySQLWriteGateUnavailable)
    return errors


@lru_cache(maxsize=1)
def _stackable_paths():
    return _parse_lst_id_path_map(read_text("stackable/stackable.lst"))


@lru_cache(maxsize=2048)
def _material(item_id):
    relative = _stackable_paths().get(item_id)
    if relative is None:
        return None, False
    text = read_text("stackable/" + relative)
    card = (_field_body(text, "item category") or "").strip(" \r\n`[]").lower() == "monster card"
    rarity = (_field_body(text, "rarity") or "").strip()
    binder = (_field_body(text, "monstercard bind") or "").strip() in ("0", "1", "2")
    return int(rarity) if card and rarity.isdecimal() else None, binder


@lru_cache(maxsize=1)
def _pools():
    text = read_text("etc/monstercardcontents.etc")
    body = text.partition("[bind result infos]")[2].partition("[/bind result infos]")[0]
    pools = {}
    for row in body.split("[bind result info]")[1:]:
        values = tuple(map(int, re.findall(r"-?\d+", row)))
        if len(values) < 5 or (len(values) - 3) % 2:
            raise ValueError("怪物卡片奖池数据无效")
        rarity, _, maximum, *items = values
        entries = tuple((item, weight) for item, weight in zip(items[::2], items[1::2])
                        if item > 0 and weight > 0 and _material(item)[0] == rarity)
        if rarity in pools or maximum < 2 or not entries:
            raise ValueError("怪物卡片奖池数据无效")
        pools[rarity] = (maximum, entries)
    return pools


def _take_reward(entries):
    choice = randbelow(sum(weight for _, weight in entries))
    for item, weight in entries:
        if choice < weight:
            return item
        choice -= weight
    raise ValueError("怪物卡片奖池为空")


def _inventory_row(repo, character_id, slot, count, now):
    row = repo.get_inventory_item_at(character_id, list_type=0, slot_index=slot)
    if (row is None or row["item_kind"] != "stackable" or row["stack_count"] < count
            or row.get("equipment_lock_id") or row.get("sort_lock_flag")
            or 0 < int(row.get("expire_time") or 0) <= now):
        raise ValueError("怪物卡片或合成器数量不足、已上锁或过期")
    return row


def settle_compound(server, session, binder_slot, card_slots, sequence):
    now = time()
    counts = Counter(card_slots)
    if binder_slot < 3 or binder_slot in counts or any(slot < 3 for slot in counts):
        raise ValueError("合成器或怪物卡片栏位无效")
    repo = server._repo()
    with repo.inventory_transaction_scope() as conn:
        character_id = identity(server, session, conn)
        binder = _inventory_row(repo, character_id, binder_slot, 1, now)
        if not _material(binder["item_template_id"])[1]:
            raise ValueError("无效的怪物卡片合成器")
        tiers = {
            _material(_inventory_row(repo, character_id, slot, count, now)["item_template_id"])[0]
            for slot, count in counts.items()
        }
        if len(tiers) != 1:
            raise ValueError("只能合成同品质怪物卡片")
        rarity = tiers.pop()
        table = TIER_UP_PERCENT.get(rarity, ())
        limit, _ = _pools().get(rarity, (0, ()))
        size = len(card_slots)
        if not 2 <= size <= min(limit, len(table) + 1):
            raise ValueError("怪物卡片数量超出当前品质限制")
        output_rarity = rarity + int(randbelow(100) < table[size - 2])
        _, entries = _pools().get(output_rarity, (0, ()))
        if not entries:
            raise ValueError("怪物卡片奖池为空")
        item = _take_reward(entries)
        counts[binder_slot] = 1
        for slot, count in counts.items():
            ok, _, detail = repo.consume_inventory_item(character_id, list_type=0, slot_index=slot, count=count)
            if not ok or detail["removed"] != count:
                raise ValueError("怪物卡片或合成器扣除失败")
        granted, _, reward_slot = repo.grant_inventory_item(
            character_id, item, 1, metadata=resolve_item_metadata(item), require_full_capacity=True,
        )
        if not granted or reward_slot < 0:
            raise ValueError("背包空间不足，怪物卡片合成已取消")
        changed = [(slot, repo.get_inventory_item_at(character_id, list_type=0, slot_index=slot))
                   for slot in sorted(set(counts) | {reward_slot})]
        record_game_actions(conn, session.account_id, "monster_card_compound", (sequence,), now=now)
    return item, changed


@lru_cache(maxsize=256)
def _card_stages(item_id):
    path = "stackable/" + _stackable_paths()[item_id]
    return parse_enchant_card_rule(item_id=item_id, source_path=path, text=read_text(path)).upgrade_counts


@lru_cache(maxsize=1)
def _upgrade_chances():
    text = read_text("etc/monstercardcontents.etc")
    body = text.partition("[upgrade infos]")[2].partition("[/upgrade infos]")[0]
    result = {}
    for section in body.split("[upgrade info]")[1:]:
        tier, chance = map(int, section.split())
        if not 0 <= chance <= 100 or tier in result:
            raise ValueError("怪物卡片升级概率无效")
        result[tier] = chance
    return result


def _upgrade_slot(conn, character_id, target, material):
    occupied = {row[0] for row in conn.execute(
        "SELECT slot_index FROM character_items WHERE character_id=? AND list_type=0",
        (character_id,),
    )}
    start, end = resolve_item_metadata(target["item_template_id"]).slot_range()
    candidates = set(range(start, end + 1)) - occupied
    if target["slot_index"] != material["slot_index"] and material["stack_count"] == 1:
        if start <= material["slot_index"] <= end:
            candidates.add(material["slot_index"])
    if not candidates:
        raise ValueError("背包空间不足，无法保留升级卡片")
    return min(candidates)


def settle_upgrade(server, session, target_slot, material_slot, event_key):
    now = time()
    if target_slot < 3 or material_slot < 3:
        raise ValueError("怪物卡片栏位无效")
    repo = server._repo()
    with repo.inventory_transaction_scope() as conn:
        character_id = identity(server, session, conn)
        same = target_slot == material_slot
        target = _inventory_row(repo, character_id, target_slot, 2 if same else 1, now)
        material = target if same else _inventory_row(repo, character_id, material_slot, 1, now)
        item = target["item_template_id"]
        material_id = material["item_template_id"]
        tier, _ = _material(item)
        if tier is None or _material(material_id)[0] != tier:
            raise ValueError("目标与材料必须为同品质怪物卡片")

        stage = parse_enchant_upgrade_count(target.get("extra_json"))
        stage_order = _card_stages(item)
        material_stage = parse_enchant_upgrade_count(material.get("extra_json"))
        if stage not in stage_order or material_stage not in _card_stages(material_id):
            raise ValueError("怪物卡片升级状态无效")
        upper = next((value for value in sorted(stage_order) if value > stage), None)
        rate = _upgrade_chances().get(tier)
        if upper is None or rate is None:
            raise ValueError("目标卡片已达升级上限")

        split = target["stack_count"] - int(same) > 1
        result_slot = _upgrade_slot(conn, character_id, target, material) if split else target_slot
        ok, _, consumed = repo.consume_inventory_item(character_id, list_type=0, slot_index=material_slot, count=1)
        if not ok or consumed["removed"] != 1:
            raise ValueError("怪物卡片升级材料扣除失败")
        succeeded = randbelow(100) < rate
        if succeeded:
            updated = json.loads(merge_enchant_state(target.get("extra_json"), 0, upper))
            updated["monster_card_upgrade"] = True
            extra = json.dumps(updated, ensure_ascii=False, separators=(",", ":"))
            if split:
                ok, _, consumed = repo.consume_inventory_item(character_id, list_type=0, slot_index=target_slot, count=1)
                if not ok or consumed["removed"] != 1:
                    raise ValueError("无法拆出升级卡片")
                repo._insert_character_item_from_row_tx(
                    conn, character_id, 0, result_slot, dict(target, extra_json=extra), stack_count=1, instance_value=1,
                )
            else:
                conn.execute("UPDATE character_items SET extra_json=?,updated_at=CURRENT_TIMESTAMP WHERE item_uid=?",
                             (extra, target["item_uid"]))
        changed = [(slot, repo.get_inventory_item_at(character_id, list_type=0, slot_index=slot))
                   for slot in sorted({target_slot, material_slot, result_slot} if succeeded
                                      else {target_slot, material_slot})]
        record_game_actions(conn, session.account_id, "monster_card_upgrade", (event_key,), now=now)
    return succeeded, changed
