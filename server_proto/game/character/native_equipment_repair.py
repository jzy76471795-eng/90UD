"""Settle Stage3 equipment repair using the active PVF."""
from functools import lru_cache
from math import isfinite
import re
import sqlite3
import struct
from time import time
from uuid import uuid4

from game.chain_loader import load_chain
from game.character.character_db import current_equipment_durability
from game.character.item_metadata import resolve_item_metadata
from game.native_mailbox import identity
from game.quest.adventure_season1 import record_game_actions
from game.shop import devil_contract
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


@lru_cache(maxsize=1)
def _quick_rate():
    rate = int(_section(read_text("equipment/pricetable.tbl"), "quick repair cost rate"))
    if rate <= 0:
        raise ValueError("invalid quick repair rate")
    return rate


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
    return conn.execute(
        """SELECT item_id,option_value,durability FROM character_equipped_entries
           WHERE character_id=? AND slot=? AND (expire_time=0 OR expire_time>?)""", (cid, slot, now),
    ).fetchone()


def _equipped_refresh(repo, character_id, slot):
    helper = load_chain("helper-equip_itemlist.py")
    body, count, _ = helper.build_equipment_bar_update_000e_body(repo, character_id, only_slot=slot)
    if count != 1:
        raise ValueError("updated equipped item cannot be projected")
    return body


def _transaction_errors(repo):
    if getattr(repo, "mysql_backend", None) is None:
        return (sqlite3.Error,)

    from mysql_backend import MySQLWriteGateUnavailable
    from pymysql import MySQLError

    return sqlite3.Error, MySQLError, MySQLWriteGateUnavailable


def _repair(repo, server, session, space, slot, *, quick=False):
    now = time()
    repair_all = (space, slot) == (0, -1)
    with repo.inventory_transaction_scope() as conn:
        cid = identity(server, session, conn)
        repairs = []
        worn_slots = []
        if space == 0 and not quick:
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
        if space == 3 or repair_all:
            rows = conn.execute(
                """SELECT slot,item_id,option_value,durability FROM character_equipped_entries
                   WHERE character_id=? AND (? OR slot=?) AND (expire_time=0 OR expire_time>?) ORDER BY slot""",
                (cid, repair_all, slot, now),
            )
            for worn_slot, item, option, stored in rows:
                durability = current_equipment_durability(stored, resolve_item_metadata(item).durability)
                if quote := _quote(item, durability, option):
                    fee, maximum = quote
                    repairs.append((fee, "UPDATE character_equipped_entries SET durability=? WHERE character_id=? AND slot=?",
                                    (maximum, cid, worn_slot)))
                    worn_slots.append(worn_slot)
        if not repairs:
            raise ValueError("no damaged equipment to repair")
        cost = sum(fee for fee, _, _ in repairs)
        if quick:
            cost = cost * _quick_rate() // 100
        if cost >= 0x80000000:
            raise ValueError("repair price outside client range")
        paid, _, gold = repo.spend_wallet_gold(cid, cost)
        if not paid:
            raise ValueError("insufficient gold")
        for _, statement, params in repairs:
            if conn.execute(statement, params).rowcount != 1:
                raise ValueError("equipment changed during repair")
        record_game_actions(conn, session.account_id, "equipment_repair", (uuid4().hex,), now=now)
        refresh = [_equipped_refresh(repo, cid, worn_slot) for worn_slot in worn_slots]
        return gold, len(repairs), cost, refresh


def handle_repair_equipment(server, body, session):
    errors = (OSError, OverflowError, ValueError, sqlite3.Error)
    try:
        if len(body) != REQUEST.size or not getattr(session, "enter_seria_settled", False):
            raise ValueError("invalid repair request")
        space, slot, material_slot, automatic, quick = REQUEST.unpack(body)
        if (space == 0 and slot != -1 and slot < 3) or (space == 3 and not 0 <= slot < 32) or space not in (0, 3):
            raise ValueError("invalid repair target")
        if material_slot != -1 or automatic or quick not in (0, 1) or (quick and (space, slot) != (0, -1)):
            raise ValueError("unsupported repair mode")
        if (session.in_dungeon_select or session.channel_move_settled
                or getattr(session, "enter_seria_in_progress", False)):
            raise ValueError("repair unavailable while changing scenes")
        if session.in_dungeon_run:
            if not quick:
                raise ValueError("repair requires town")
            if not getattr(session, "dungeon_finish_loading", False):
                raise ValueError("quick repair requires a loaded dungeon")
        from game.player_exchange import service_for

        repo = server._repo()
        errors = (OSError, OverflowError, ValueError) + _transaction_errors(repo)
        exchange = service_for(server)
        with exchange.lock:
            if exchange.busy(exchange.owned(session)):
                raise ValueError("repair unavailable during trade")
            gold, count, cost, refresh = _repair(repo, server, session, space, slot, quick=bool(quick))
    except errors as error:
        return [server._codec_response(1, OPCODE, b"\x00\x0a")], f"repair rejected: {error}"
    ack = RESPONSE.pack(1, min(gold, 0x7FFFFFFF), space, slot, 0)
    packets = [server._codec_response(1, OPCODE, ack)]
    packets.extend(server._codec_response(0, 0x000E, payload) for payload in refresh)
    return packets, f"repair settled count={count} cost={cost}"


def handle_equipment_wear(server, body, session):
    errors = (OSError, ValueError, sqlite3.Error)
    automatic_repair = None
    try:
        if (len(body) != 1 or body[0] >= 32 or not getattr(session, "in_dungeon_run", False)
                or getattr(session, "in_dungeon_select", False) or getattr(session, "channel_move_settled", False)):
            raise ValueError("wear requires an equipped slot in an active dungeon")
        slot = body[0]
        repo = server._repo()
        errors = (OSError, ValueError) + _transaction_errors(repo)
        now = int(time())
        with repo.inventory_transaction_scope() as conn:
            cid = identity(server, session, conn)
            row = _equipped(conn, cid, slot, now)
            if row is None:
                raise ValueError("equipped item not found")
            item, _, stored = row
            maximum = resolve_item_metadata(item).durability
            durability = current_equipment_durability(stored, maximum)
            if not 0 < durability <= maximum:
                raise ValueError("item has no remaining durability")
            remaining = durability - 1
            if remaining == 0 and devil_contract.consume_daily(
                conn, int(session.account_id), cid, devil_contract.REPAIR, now,
            ):
                remaining = maximum
                _, _, gold, _, _ = repo.get_character_economy(cid)
                automatic_repair = RESPONSE.pack(1, min(gold, 0x7FFFFFFF), 3, slot, 0)
            conn.execute("UPDATE character_equipped_entries SET durability=? WHERE character_id=? AND slot=?",
                         (remaining, cid, slot))
            if automatic_repair is not None:
                refresh = _equipped_refresh(repo, cid, slot)
    except errors as error:
        return [server._codec_response(1, WEAR_OPCODE, b"\x00")], f"equipment wear rejected: {error}"
    packets = [server._codec_response(1, WEAR_OPCODE, b"\x01" + body)]
    if automatic_repair is not None:
        # The wear ACK queues a relative decrement in the client. Let that
        # event run before sending the absolute repair and equipment refresh.
        server.queue_delayed_response_packets([
            (server._codec_response(1, OPCODE, automatic_repair), "contract automatic repair"),
            (server._codec_response(0, 0x000E, refresh), "contract repaired equipment"),
        ])
    return packets, f"equipment wear slot={slot} durability={durability}->{remaining} auto_repair={int(automatic_repair is not None)}"
