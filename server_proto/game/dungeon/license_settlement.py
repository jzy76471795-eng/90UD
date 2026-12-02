"""Native result and material claim for licensed no-result dungeons."""

from dataclasses import dataclass, replace
from functools import lru_cache
import re
import struct
from time import monotonic

from game.chain_loader import load_chain
from game.quest.no_result_clear import licensed_clear_proof
from pvf import pvf_runtime


REPORT = 0x032D
CLAIM = 0x032E
RESULT = 0x02FF
_license = load_chain("helper-dungeon_license_boss.py")


@dataclass(frozen=True)
class _Settlement:
    run: tuple[int, int, float | None]
    items: tuple[tuple[int, int], tuple[int, int]]
    confirmed: bool = False
    claimed: bool = False


@lru_cache(maxsize=1)
def _rewards():
    text = pvf_runtime.read_text(_license.LICENSE_DUNGEON_INFO_PATH)
    rows = _license._int_values(_license._tag_body(text, "dungeon license info"))
    reward_text = _license._tag_body(text, "license dungeon reward info")
    daily_rows = _license._int_values(_license._tag_body(reward_text, "daily clear reward"))
    by_star = {}
    for block in re.findall(r"(?ims)^\[license\]\s*\n(.*?)^\[/license\]", reward_text):
        star = int(block.splitlines()[0].strip())
        item, count = _license._int_values(_license._tag_body(block, "dungeon clear reward"))
        by_star[star] = (item, count)
    daily = {did: (item, count) for did, item, count in zip(
        daily_rows[::3], daily_rows[1::3], daily_rows[2::3], strict=True
    )}
    return {
        did: (daily[did], by_star[star])
        for _, did, star, _, _ in zip(
            rows[::5], rows[1::5], rows[2::5], rows[3::5], rows[4::5], strict=True
        )
    }


def _accept_body(body, logical_length):
    # The game codec may pad the decoded body to an eight-byte block.
    padded_length = (logical_length + 7) & ~7
    return len(body) in (logical_length, padded_length) and not any(body[logical_length:])


def handle(server, opcode, body, session):
    tag = f"C1/{opcode:04X} licensed_dungeon"
    if session is None or not getattr(session, "in_dungeon_run", False):
        return [], tag + " reject=not_in_run"
    if opcode == REPORT:
        if not body or body[0] > 8 or not _accept_body(body, 5 + 6 * body[0]):
            return [], tag + " reject=invalid_report"
    elif not _accept_body(body, 0):
        return [], tag + " reject=invalid_claim"

    cid = int(getattr(session, "selected_character_id", 0) or 0)
    did = int(getattr(session, "cur_dungeon_id", 0) or getattr(session, "selected_dungeon_id", 0) or 0)
    started = getattr(session, "dungeon_run_started_monotonic", None)
    run = (cid, did, started)
    settlement = getattr(session, "license_settlement", None)
    if settlement is None:
        if opcode != REPORT or getattr(session, "dungeon_clear_phase", 0) != 1:
            return [], tag + " reject=clear_required"
        context, note = licensed_clear_proof(session)
        if context is None:
            return [], tag + " " + note
        items = _rewards().get(context.dungeon_id)
        if items is None:
            return [], tag + " reject=unconfigured_dungeon"
        elapsed_ms = max(0, int((monotonic() - started) * 1000)) if started is not None else 0
        # The standard result contains the area and star-level material rewards.
        packet = server._codec_response(0, RESULT, struct.pack("<BIIIII", 0, elapsed_ms, *items[0], *items[1]))
        session.license_settlement = _Settlement(run, items)
        return [packet], tag + " native_result"

    if settlement.run != run:
        return [], tag + " reject=run_changed"
    ack = server._codec_response(1, opcode, b"\x01")
    if opcode == REPORT:
        session.license_settlement = replace(settlement, confirmed=True)
        return [ack], tag + " result_confirmed"
    if not settlement.confirmed:
        return [], tag + " reject=result_unconfirmed"
    if settlement.claimed:
        return [ack], tag + " claim_replay"

    repo = server._repo()
    items = settlement.items
    with repo.inventory_transaction_scope():
        granted, mailed, _ = repo.grant_quest_items(cid, items, reason="licensed_dungeon_clear")
        if sum(count for _, _, count in granted) + sum(count for _, count in mailed) != sum(count for _, count in items):
            raise RuntimeError("incomplete licensed dungeon reward")
        changed_slots = {slot for slot, _, _ in granted}
        updates = server.gm_item_commands.inventory_grant_packets(session, 0, changed_slots) if changed_slots else []
    session.license_settlement = replace(settlement, claimed=True)
    session.dungeon_clear_phase = 2
    return [ack, *updates], tag + f" reward_granted dungeon={did}"
