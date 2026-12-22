"""Native limited-cube conversion and the Stage3 result dialog."""
from __future__ import annotations

import secrets
import struct
from collections.abc import Callable
from typing import Any

from game.character.character_db import InventoryGrantSpec
from game.character.inventory_item_view import InventoryItemView
from game.character.item_metadata import resolve_item_metadata
from game.character.payloads import build_item_list_mode0
from game.native_chat import system_notice
from game.town_cera_rooms import get_cera_room_for_town
from pvf.limited_cube_index import resolve_limited_cube


OPCODE = 0x0152
BEAST_PET_BEAD_VOUCHER = 490701734
# The client writes the selected target slot and template, then the slot of
# the ticket that opened the dialog.
REQUEST = struct.Struct("<HIH")
# sub_160FC30 reads the second field but does not use it.
RESULT = struct.Struct("<BIHI")


def _place(session: Any) -> str:
    if getattr(session, "in_dungeon_run", False):
        return ""
    town = getattr(session, "cur_town_id", None)
    area = getattr(session, "cur_area_id", None)
    if town is None or area is None:
        return ""
    room = get_cera_room_for_town(town)
    if (town, area) == (room.town_id, room.area_id):
        return "[seria room]"
    return "[village]"


def handle_use_limit_cube(
    server: Any,
    body: bytes,
    *,
    session: Any = None,
    randbelow: Callable[[int], int] = secrets.randbelow,
) -> tuple[list[bytes], str]:
    def failure(reason: str, notice: str = "") -> tuple[list[bytes], str]:
        packets = [server._codec_response(1, OPCODE, b"\x00\x01")]
        if notice:
            packets.append(system_notice(server, notice))
        return packets, f"C1/0152 failed {reason}"

    # The native transport may zero-pad the eight-byte request to one block.
    padded = len(body) == 16 and not any(body[REQUEST.size:])
    if len(body) != REQUEST.size and not padded:
        return failure("invalid_length")
    target_slot, target_id, ticket_slot = REQUEST.unpack_from(body)
    cid = int(getattr(session, "selected_character_id", 0) or 0)
    aid = int(getattr(session, "account_id", 0) or 0)
    place = _place(session)
    if not (cid and aid and place and target_id) or 0xFFFF in (ticket_slot, target_slot):
        return failure("invalid_selection")
    if ticket_slot == target_slot:
        return failure("identical_slots")

    repo = server._repo()
    # Read only the ticket slot here. Inventory snapshot helpers purge expired
    # rows and would erase a valid expired bead before the rule can inspect it.
    with repo.open() as conn:
        ticket = conn.execute(
            "SELECT i.item_template_id FROM character_items i "
            "JOIN characters c ON c.character_id = i.character_id "
            "WHERE i.character_id = ? AND c.account_id = ? AND c.delete_flag = 0 "
            "AND i.list_type = 0 AND i.slot_index = ? AND i.item_kind = 'stackable'",
            (cid, aid, ticket_slot),
        ).fetchone()
    if ticket is None:
        return failure("ticket_missing")
    ticket_id = int(ticket[0])
    rule = resolve_limited_cube(ticket_id)
    if rule is None:
        return failure("rule_rejected")
    # The client allows this pet-bead voucher's window in Seria's room even
    # though its PVF lists only the general town location.
    beast_voucher_in_seria_room = (
        ticket_id == BEAST_PET_BEAD_VOUCHER
        and place == "[seria room]"
        and "[village]" in rule.places
    )
    if place not in rule.places and not beast_voucher_in_seria_room:
        notice = ("请离开赛丽亚房间后在城镇使用这张变更券。" if place == "[seria room]"
                  else "请在赛丽亚房间内使用这张变更券。")
        return failure("rule_rejected place", notice)
    if target_id not in rule.targets:
        return failure("rule_rejected target", "这张变更券无法变更所选宝珠或装备。")

    result_id = rule.draw(randbelow)
    target_metadata = resolve_item_metadata(target_id)
    output_metadata = resolve_item_metadata(result_id)
    if (
        target_metadata.item_kind not in {"equipment", "stackable"}
        or target_metadata.item_kind != output_metadata.item_kind
        or target_metadata.inventory_list_type() != repo.INVENTORY_LIST_MAIN
        or output_metadata.inventory_list_type() != repo.INVENTORY_LIST_MAIN
    ):
        return failure("unsupported_result_container")

    ok, note, detail = repo.compound_item_recipe(
        cid,
        recipe_item_id=ticket_id,
        recipe_source_slot=ticket_slot,
        materials=((target_id, 1), *rule.materials),
        rewards=(InventoryGrantSpec(item_id=result_id, count=1, metadata=output_metadata),),
        equipment_transform=(target_id, result_id) if target_metadata.is_equipment else None,
        limited_cube_target=(target_slot, target_id, rule.accepts_expired_target),
        expected_account_id=aid,
    )
    if not ok:
        return failure(note)

    result_slot = int(detail["reward_rows"][0]["slot_index"])
    rows, list_param16 = repo.load_main_inventory_snapshot(cid)
    refresh = build_item_list_mode0(
        [InventoryItemView(row) for row in rows], list_type=0, list_param16=list_param16,
    )
    # The reader fetches the result slot and compares its item template before
    # reopening the native dialog, so its inventory notification goes first.
    return [
        server._codec_response(0, 0x000D, refresh),
        server._codec_response(1, OPCODE, RESULT.pack(1, result_id, 0, result_slot)),
    ], f"C1/0152 ticket={ticket_id} target={target_id} result={result_id} slot={result_slot}"
