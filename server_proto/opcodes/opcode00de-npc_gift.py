"""C1/00DE legacy NPC favor gift."""
from struct import Struct, pack
import sqlite3
from uuid import uuid4

from game.chain_loader import load_chain
from game.npc_gift import settle_gift
from game.player_assist import _town_target


REQUEST = Struct("<HBHII")


def _rejection_errors(server):
    errors = (KeyError, ValueError, sqlite3.Error)
    if getattr(server._repo(), "mysql_backend", None) is not None:
        from mysql_backend import MySQLWriteGateUnavailable
        from pymysql import MySQLError

        errors += (MySQLError, MySQLWriteGateUnavailable)
    return errors


def handle_npc_gift(server, session, body, sequence):
    if not _town_target(session) or sequence is None or len(body) != REQUEST.size:
        return [server._codec_response(1, 0x00DE, b"\x00\x13")], "C1/00DE rejected invalid context"
    npc, inventory, slot, item, quantity = REQUEST.unpack(body)
    last = getattr(session, "npc_gift_sequence", None)
    if last is not None and not 0 < ((sequence - last) & 0xFFFF) < 0x8000:
        return [], "C1/00DE replay ignored"
    session.npc_gift_sequence = sequence
    try:
        if inventory != 0:
            raise ValueError("请从背包赠送道具")
        remaining, favor = settle_gift(server, session, npc, slot, item, quantity, uuid4().hex)
    except _rejection_errors(server) as exc:
        return [server._codec_response(1, 0x00DE, b"\x00\x13")], f"C1/00DE rejected {exc}"

    # Stage3's normal-gift reader consumes these scalars; no bonus-reward tail.
    result = pack("<BBHBBBHIIBBBBH", 1, 0, npc, 0, 0, inventory, slot, item, remaining, 1, 0, 1, 0, favor)
    payloads = load_chain("helper-dungeon_payloads.py")
    if remaining:
        stock = payloads.build_item_list_update_000e([(slot, item, remaining, 0)], list_type=0)
    else:
        stock = payloads.build_item_list_clear_slot_000e(slot, list_type=0)
    return [server._codec_response(1, 0x00DE, result), server._codec_response(0, 0x000E, stock)], "C1/00DE gift settled"
