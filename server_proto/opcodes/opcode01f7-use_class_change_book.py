"""C1/01F7 uses a Main inventory slot and a one-based new branch."""
from __future__ import annotations

import logging
import struct
from typing import Any

from game.chain_loader import load_chain
from game.character.class_change_books import apply_class_change_book
from game.guild.guild_benefits import has_active_guild_membership, pack_guild_membership_status_rows
from game.player_assist import _town_target
from game.player_exchange import service_for as exchange_service
from game.quest.quest_session import pack_quest_refresh_packets

_OPCODE = 0x01F7
_LOG = logging.getLogger(__name__)
_ERROR_CODES = {
    "class_change_same_profession": 3,
    "class_change_book_missing_or_expired": 17,
    "class_change_not_advanced": 19,
    "class_change_profession_quest_active": 22,
    "class_change_book_job_not_allowed": 23,
    "class_change_book_level_not_allowed": 23,
    "class_change_wrong_book": 23,
    "class_change_invalid_awakening": 27,
    "class_change_invalid_profession": 27,
    "class_change_requires_town": 30,
    "class_change_trade_active": 217,
}


def _failure(server: Any, reason: str) -> tuple[list[bytes], str]:
    body = bytes((0, _ERROR_CODES.get(reason, 1)))
    return [server._codec_response(1, _OPCODE, body)], f"C1/01F7 CLASS_CHANGE reject={reason}"


def handle(server: Any, body: bytes, *, session: Any = None) -> tuple[list[bytes], str]:
    raw = bytes(body)
    if len(raw) not in (3, 8) or any(raw[3:]):
        return _failure(server, "class_change_invalid_request")
    slot, target_branch = struct.unpack_from("<HB", raw)
    if session is None or not _town_target(session) or getattr(session, "raid_id", None):
        return _failure(server, "class_change_requires_town")
    cid = int(session.selected_character_id)
    account_id = int(getattr(server, "account_id", 0) or 0)
    if not account_id or getattr(session, "account_id", None) != account_id:
        return _failure(server, "class_change_character_not_owned")

    repo = server._repo()
    exchange = exchange_service(server)
    with exchange.lock:
        if any(trade.active and any(owner[0].session is session for owner in trade.owners)
               for trade in exchange.trades.values()):
            return _failure(server, "class_change_trade_active")
        result = apply_class_change_book(
            repo, account_id=account_id, character_id=cid, slot_index=slot, target_branch=target_branch,
            expected_previous_grow_type=getattr(session, "character_grow_type", None),
        )
    if not result.ok:
        return _failure(server, result.note)

    session.character_job = result.job
    session.character_grow_type = result.new_grow_type
    session.character_level = result.level
    session.ordinary_skill_point_snapshot = None
    session.skill_remain_sp = result.remaining_sp
    session.skill_remain_tp = result.remaining_tp

    job_change = load_chain("helper-job_change.py")
    item_updates = load_chain("helper-dungeon_payloads.py")
    if result.remaining:
        item_body = item_updates.build_item_list_update_000e(
            [(slot, result.item_id, result.remaining)], list_type=0
        )
    else:
        item_body = item_updates.build_item_list_clear_slot_000e(slot, list_type=0)
    skills = job_change.pack_job_change_skillinfo(
        server, character_id=int(cid), skills=result.skills, remaining_sp=result.remaining_sp, remaining_tp=result.remaining_tp
    )
    inventory = server._codec_response(0, 0x000E, item_body)
    ack = server._codec_response(1, _OPCODE, b"\x01")
    packets = []
    try:
        record = next(row for row in repo.list_by_account(account_id, maintain_inventory=False)
                      if row.character_id == cid)
        packets.extend((
            job_change.pack_job_change_userinfo0(server, record=record, equipment=record.equipped_entries),
            job_change.pack_job_change_avatar_visibility(server, record=record),
            skills,
            job_change.pack_job_change_userinfo1(server, repo=repo, record=record, skills=result.skills),
        ))
        guild_active = has_active_guild_membership(repo, record)
        packets.extend(packet for packet, _ in pack_guild_membership_status_rows(
            server, guild_active, session=session
        ))
        quests, _ = pack_quest_refresh_packets(
            server, character_id=cid, job=result.job, level=result.level,
            grow_type=result.new_grow_type, session=session,
        )
        packets.extend(quests)
        note = "refresh=ok"
    except Exception:
        # A committed purchase cannot be reported as rejected if reconstruction fails.
        _LOG.exception("Profession-change live refresh failed for character %s", cid)
        if skills not in packets:
            packets.append(skills)
        note = "refresh=reconnect"
    packets.extend((inventory, ack))
    return packets, (
        f"C1/01F7 CLASS_CHANGE ok item={result.item_id} slot={slot} remain={result.remaining} "
        f"grow={result.previous_grow_type}->{result.new_grow_type} {note}"
    )
