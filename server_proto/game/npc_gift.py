"""Persist native NPC gifts for the legacy town affinity tables."""
from functools import lru_cache
import re
from time import time

from game.character.enchant_by_bead import _field_body, _parse_lst_id_path_map
from game.character.monster_card import _stackable_paths
from game.native_mailbox import identity
from game.quest.adventure_season1 import CHINA_TIME, record_game_actions
from pvf.pvf_runtime import read_text
from datetime import datetime, timedelta


@lru_cache(maxsize=1)
def _npc_paths():
    return _parse_lst_id_path_map(read_text("npc/npc.lst"))


@lru_cache(maxsize=1)
def _town_paths():
    return _parse_lst_id_path_map(read_text("town/town.lst"))


@lru_cache(maxsize=128)
def _area_npcs(town, area):
    path = _town_paths().get(town)
    if not path:
        return frozenset()
    areas = dict(re.findall(r"\[area\]\s*(\d+)\s*\x60([^\x60]+)\x60", read_text("town/" + path), re.I))
    relative = areas.get(str(area))
    if not relative:
        return frozenset()
    block = _field_body(read_text("map/" + relative), "npc") or ""
    return frozenset(map(int, re.findall(r"(?m)^\s*(\d+)\s*\n\s*\x60\[(?:left|right)\]\x60", block, re.I)))


@lru_cache(maxsize=256)
def _npc_rule(npc):
    path = _npc_paths().get(npc)
    if not path:
        return None
    text = read_text("npc/" + path)
    if "[favorable relationship]" not in text.lower():
        return None
    default = _field_body(text, "default favor")
    limit = _field_body(text, "max gift per day")
    preferred = _field_body(text, "prefer item group") or ""
    groups = {}
    for _, name, quantity, points in re.findall(r"(\d+)\s+\x60([^\x60]+)\x60\s+(\d+)\s+(\d+)", preferred):
        if int(quantity) > 0 and int(points) > 0:
            groups.setdefault(name.lower(), (int(quantity), int(points)))
    if not default or not limit or not groups:
        return None
    return int(default), int(limit), groups


@lru_cache(maxsize=512)
def _gift_group(item):
    path = _stackable_paths().get(item)
    if not path:
        return None
    text = read_text("stackable/" + path)
    if "[npc gift disallowance]" in text.lower():
        return None
    value = _field_body(text, "item group name")
    if value:
        return value.strip(" \t\r\n\x60").lower()
    return None


def settle_gift(server, session, npc, slot, item, quantity, event_key):
    now = time()
    day = (datetime.fromtimestamp(now, CHINA_TIME) - timedelta(hours=6)).date().isoformat()
    if not 0 < npc < 1100 or slot < 3:
        raise ValueError("NPC 或赠礼栏位无效")
    if npc not in _area_npcs(session.town_id, session.area_id):
        raise ValueError("NPC 不在当前区域")
    rule = _npc_rule(npc)
    if rule is None:
        raise ValueError("NPC 未开放此赠礼")
    initial, limit, groups = rule
    bundle = groups.get(_gift_group(item))
    if bundle is None or quantity != bundle[0]:
        raise ValueError("请使用此 NPC 配置的礼物及数量")

    repo = server._repo()
    with repo.inventory_transaction_scope() as conn:
        cid = identity(server, session, conn)
        row = repo.get_inventory_item_at(cid, list_type=0, slot_index=slot)
        if (row is None or row["item_kind"] != "stackable" or row["item_template_id"] != item
                or row["stack_count"] < quantity or row.get("equipment_lock_id") or row.get("sort_lock_flag")
                or 0 < int(row.get("expire_time") or 0) <= now):
            raise ValueError("礼物不存在、数量不足、已锁定或过期")

        mysql = getattr(conn, "dialect", None) == "mysql"
        if not mysql:
            conn.execute(
                """CREATE TABLE IF NOT EXISTS npc_favor_gift_state (
                   character_id INTEGER NOT NULL REFERENCES characters(character_id) ON DELETE CASCADE,
                   npc_id INTEGER NOT NULL, favor INTEGER NOT NULL, day TEXT NOT NULL, gifts INTEGER NOT NULL,
                   PRIMARY KEY(character_id,npc_id))""",
            )
        state = conn.execute(
            "SELECT favor,day,gifts FROM npc_favor_gift_state WHERE character_id=? AND npc_id=?",
            (cid, npc),
        ).fetchone()
        used = state[2] if state is not None and state[1] == day else 0
        if used >= limit:
            raise ValueError("该 NPC 的今日赠礼次数已用完")

        accepted, _, stock = repo.consume_inventory_item(cid, list_type=0, slot_index=slot, count=quantity)
        if not accepted or stock["removed"] != quantity:
            raise ValueError("赠礼库存扣除失败")
        favor = min(0xFFFF, (initial if state is None else int(state[0])) + bundle[1])
        insert = "INSERT INTO npc_favor_gift_state (character_id,npc_id,favor,day,gifts) VALUES (?,?,?,?,?)"
        if mysql:
            conflict = (" AS incoming ON DUPLICATE KEY UPDATE "
                        "favor=incoming.favor,day=incoming.day,gifts=incoming.gifts")
        else:
            conflict = (" ON CONFLICT(character_id,npc_id) DO UPDATE "
                        "SET favor=excluded.favor,day=excluded.day,gifts=excluded.gifts")
        conn.execute(insert + conflict, (cid, npc, favor, day, used + 1))
        record_game_actions(conn, session.account_id, "npc_gift", (event_key,), now=now)
        return stock["remaining"], favor
