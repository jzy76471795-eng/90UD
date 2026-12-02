"""Settle the ordinary Stage3 equipment repair command using the active PVF."""
from functools import lru_cache
from math import isfinite
import re
import struct
from time import time
from uuid import uuid4

from game.character.item_metadata import resolve_item_metadata
from game.native_mailbox import identity
from game.quest.adventure_season1 import record_game_actions
from pvf.pvf_runtime import read_text


OPCODE = 0x0017
WEAR_OPCODE = 0x0030
REQUEST = struct.Struct("<BhhBB")
RESPONSE = struct.Struct("<BIBhh")


def _section(text: str, key: str) -> str:
    field = re.search(r"(?im)^\[" + re.escape(key) + r"\][^\S\n]*\n([^\[]+)", text)
    if field is None:
        raise ValueError(f"missing {key}")
    return field[1].strip()


@lru_cache(maxsize=1)
def _rates() -> tuple[float, tuple[float, ...]]:
    rate = float(_section(read_text("equipment/pricetable.tbl"), "repair cost"))
    reinforcement_rates = tuple(map(float, _section(read_text("etc/upgrade.etc"),
                                                   "repair cost rate by upgrade level").split()))
    if not reinforcement_rates or any(not isfinite(value) or value <= 0 for value in (rate, *reinforcement_rates)):
        raise ValueError("invalid repair rate")
    return rate, reinforcement_rates


def _f32(value):
    return struct.unpack("<f", struct.pack("<f", value))[0]


def _quote(item_id, durability, option):
    meta = resolve_item_metadata(item_id)
    maximum = meta.durability
    if not meta.is_equipment or meta.is_avatar or meta.is_pet_inventory_item or not 0 <= durability < maximum:
        return None
    text = read_text(meta.source_path)
    price = int(_section(text, "repair price"))
    grade = int(_section(text, "grade"))
    level = option & 0x1F
    rate, reinforcement = _rates()
    if price <= 0 or grade < 0 or level >= len(reinforcement):
        raise ValueError("invalid repair item cost")
    base = price * (grade + 5) // 10
    fee = _f32(_f32(_f32(_f32(base * rate) / maximum) * (maximum - durability)) * reinforcement[level])
    if not 0 <= fee < 0x80000000:
        raise ValueError("invalid repair fee")
    return (int(fee), maximum)


def _equipped(conn, cid, slot, now):
    row = conn.execute(
        """SELECT item_id,raw_entry,option_value FROM character_equipped_entries
           WHERE character_id=? AND slot=? AND (expire_time=0 OR expire_time>?)""", (cid, slot, now),
    ).fetchone()
    if row is not None:
        item, raw, option = row
        if not raw or len(raw) < 12 or raw[0] != slot or struct.unpack_from("<I", raw, 1)[0] != item:
            raise ValueError("invalid equipped record")
        durability, = struct.unpack_from("<H", raw, 10)
        return item, raw, option, durability
    return None


def _with_durability(raw, value):
    return raw[:10] + struct.pack("<H", value) + raw[12:]


def _repair(server, session, space, slot):
    repo = server._repo()
    now = time()
    with repo.inventory_transaction_scope() as conn:
        cid = identity(server, session, conn)
        repairs = []
        if space == 0:
            rows = conn.execute(
                """SELECT item_uid,item_template_id,durability,option_value FROM character_items
                   WHERE owner_scope='character' AND owner_id=? AND character_id=? AND list_type=0
                   AND item_kind='equipment' AND slot_index>=3 AND (?=-1 OR slot_index=?)
                   AND (expire_time=0 OR expire_time>?) ORDER BY slot_index""", (cid, cid, slot, slot, now),
            )
            for uid, item, durability, option in rows:
                if quote := _quote(item, durability, option):
                    fee, maximum = quote
                    repairs.append((fee, "UPDATE character_items SET durability=?,updated_at=CURRENT_TIMESTAMP WHERE item_uid=?",
                                    (maximum, uid)))
        else:
            row = _equipped(conn, cid, slot, now)
            if row is not None:
                item, raw, option, durability = row
                if quote := _quote(item, durability, option):
                    fee, maximum = quote
                    repairs.append((fee, "UPDATE character_equipped_entries SET raw_entry=? WHERE character_id=? AND slot=?",
                                    (_with_durability(raw, maximum), cid, slot)))
        if not repairs:
            raise ValueError("no damaged equipment to repair")
        cost = sum(fee for fee, _, _ in repairs)
        if cost >= 0x80000000:
            raise ValueError("repair price outside client range")
        paid, _, gold = repo.spend_wallet_gold(cid, cost)
        if not paid:
            raise ValueError("insufficient gold")
        for _, statement, params in repairs:
            if conn.execute(statement, params).rowcount != 1:
                raise ValueError("equipment changed during repair")
        record_game_actions(conn, session.account_id, "equipment_repair", (uuid4().hex,), now=now)
        return gold, len(repairs), cost


def handle_repair_equipment(server, body, session):
    try:
        if len(body) != REQUEST.size or not getattr(session, "enter_seria_settled", False):
            raise ValueError("invalid repair request")
        if (session.in_dungeon_run or session.in_dungeon_select or session.channel_move_settled
                or getattr(session, "enter_seria_in_progress", False)):
            raise ValueError("repair requires town")
        space, slot, material_slot, automatic, quick = REQUEST.unpack(body)
        if (space == 0 and slot != -1 and slot < 3) or (space == 3 and not 0 <= slot < 32) or space not in (0, 3):
            raise ValueError("invalid repair target")
        if material_slot != -1 or automatic or quick:
            raise ValueError("unsupported repair mode")
        from game.player_exchange import service_for

        exchange = service_for(server)
        with exchange.lock:
            if exchange.busy(exchange.owned(session)):
                raise ValueError("repair unavailable during trade")
            gold, count, cost = _repair(server, session, space, slot)
    except (OSError, OverflowError, ValueError) as error:
        return [server._codec_response(1, OPCODE, b"\x00\x0a")], f"repair rejected: {error}"
    ack = RESPONSE.pack(1, min(gold, 0x7FFFFFFF), space, slot, 0)
    return [server._codec_response(1, OPCODE, ack)], f"repair settled count={count} cost={cost}"


def handle_equipment_wear(server, body, session):
    try:
        if (len(body) != 1 or body[0] >= 32 or not getattr(session, "in_dungeon_run", False)
                or getattr(session, "in_dungeon_select", False) or getattr(session, "channel_move_settled", False)):
            raise ValueError("wear requires an equipped slot in an active dungeon")
        slot = body[0]
        with server._repo().inventory_transaction_scope() as conn:
            cid = identity(server, session, conn)
            row = _equipped(conn, cid, slot, time())
            if row is None:
                raise ValueError("equipped item not found")
            item, raw, _, durability = row
            maximum = resolve_item_metadata(item).durability
            if not 0 < durability <= maximum:
                raise ValueError("item has no remaining durability")
            conn.execute("UPDATE character_equipped_entries SET raw_entry=? WHERE character_id=? AND slot=?",
                         (_with_durability(raw, durability - 1), cid, slot))
    except ValueError as error:
        return [server._codec_response(1, WEAR_OPCODE, b"\x00")], f"equipment wear rejected: {error}"
    return [server._codec_response(1, WEAR_OPCODE, b"\x01" + body)], f"equipment wear slot={slot}"
