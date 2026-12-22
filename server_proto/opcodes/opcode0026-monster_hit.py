"""Stage3's C1/0026 cast notice, formerly treated as an ignored hit report."""
from __future__ import annotations

import sqlite3
import struct
from typing import Any

from game.chain_loader import load_chain
from game.game_codec import codec10_xor_dword
from game.quest.adventure_season1 import record_quick_standing, settle_colorless_skill


SKILL_REPORT = struct.Struct("<BHHHB")
QUICK_STANDING = 190


def is_quick_standing_report(body: bytes) -> bool:
    if len(body) not in (SKILL_REPORT.size, SKILL_REPORT.size + 4):
        return False
    if SKILL_REPORT.unpack_from(body)[1] == QUICK_STANDING:
        return True
    # Older Stage3 clients send a plain eight-byte cast with a four-byte
    # transport trailer. The legacy receive skeleton applies codec 10.
    return (len(body) == SKILL_REPORT.size + 4
            and SKILL_REPORT.unpack_from(codec10_xor_dword(body))[1] == QUICK_STANDING)


class MonsterHit0026Service:
    def __init__(self, server: Any) -> None:
        self.server = server

    def handle(self, body: bytes, *, session: Any = None, sequence: int | None = None,
               legacy_xor: bool = False) -> tuple[list[bytes], str]:
        in_run = bool(getattr(session, "in_dungeon_run", False))
        if in_run:
            native = codec10_xor_dword(body) if legacy_xor else body
            size = len(native)
            skill_id = (SKILL_REPORT.unpack_from(native)[1]
                        if size in (8, 10, 12) and (size != 10 or any(native[8:])) else 0)
            quick = skill_id == QUICK_STANDING or (sequence is None and is_quick_standing_report(body))
            try:
                if quick:
                    recorded = record_quick_standing(self.server, session)
                    return [], "C1/0026 QUICK_STANDING recorded=%d" % recorded
                if sequence is not None and skill_id > 0:
                    result = settle_colorless_skill(self.server, session, skill_id, sequence)
                    if result is not None:
                        consumed, stock = result
                        amount = stock["remaining"]
                        slot = stock["slot_index"]
                        payloads = load_chain("helper-dungeon_payloads.py")
                        body_e = (payloads.build_item_list_update_000e([(slot, 3037, amount, 0)], list_type=0)
                                  if amount > 0 else payloads.build_item_list_clear_slot_000e(slot, list_type=0))
                        packet = self.server._codec_response(0, 0x000E, body_e)
                        return [packet], "C1/0026 COLORLESS_SKILL skill=%d spent=%d prepaid=%d accepted=%d" % (
                            skill_id, stock["removed"], stock.get("prepaid", 0), consumed)
            except (OSError, ValueError, sqlite3.Error) as exc:
                return [], "C1/0026 quest skill rejected=%s" % type(exc).__name__
        note = (
            "C1/0026 SKILL_USE plain_len=%s in_run=%s ignored; "
            "chain_file=game/chains/opcode0026-monster_hit.py"
            % (len(body or b""), in_run)
        )
        return [], note
