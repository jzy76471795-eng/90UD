"""Settle a Stage3 purification book on contaminated Main inventory equipment."""
from secrets import choice
import struct

from game.character.amplify_option import (
    AMPLIFY_TYPES,
    AMPLIFY_TYPE_UNIDENTIFIED,
    get_amplify_option_config,
    merge_amplify_state,
    parse_amplify_state,
)
from game.character.item_metadata import resolve_item_metadata
from game.native_mailbox import identity


OPCODE = 0x00CC
PURIFICATION_BOOK = 1183
PURIFICATION_PATH = "stackable/purifyingbook_outerworldvigor.stk"
REQUEST = struct.Struct("<HIHI")
SUCCESS = struct.Struct("<BHIHBH")


def _purify(server, session, target_slot, target_id, book_slot):
    repo = server._repo()
    with repo.inventory_transaction_scope() as conn:
        cid = identity(server, session, conn)
        target = repo.get_inventory_item_at(cid, list_type=0, slot_index=target_slot)
        book = repo.get_inventory_item_at(cid, list_type=0, slot_index=book_slot)
        if (target is None or target["item_template_id"] != target_id or target["item_kind"] != "equipment"
                or target["seal_flag"] or target["equipment_lock_id"]):
            raise ValueError("invalid purification target")
        if (book is None or book["item_template_id"] != PURIFICATION_BOOK
                or book["item_kind"] != "stackable" or book["stack_count"] < 1):
            raise ValueError("purification book missing")
        book_meta = resolve_item_metadata(PURIFICATION_BOOK)
        if not book_meta.is_stackable or book_meta.source_path.casefold() != PURIFICATION_PATH:
            raise ValueError("invalid purification book definition")
        config = get_amplify_option_config()
        meta = resolve_item_metadata(target_id)
        if (not meta.is_equipment or meta.is_avatar or meta.is_pet_inventory_item or meta.is_guild_medal
                or meta.minimum_level < config.equip_level_const or meta.rarity < 2):
            raise ValueError("equipment is not eligible for purification")
        old_type, _ = parse_amplify_state(target["extra_json"])
        hidden = old_type & 0x7F
        if not (old_type & AMPLIFY_TYPE_UNIDENTIFIED) or (hidden != 0 and hidden not in AMPLIFY_TYPES):
            raise ValueError("equipment does not have unidentified dimensional energy")

        stat = hidden or choice(tuple(sorted(AMPLIFY_TYPES)))
        value = config.initial_attribute_value(meta.rarity, stat)
        if not 0 < value <= 0xFFFF:
            raise ValueError("invalid purification attribute value")
        ok, _, detail = repo.consume_inventory_item(cid, list_type=0, slot_index=book_slot, count=1)
        if not ok or detail["item_template_id"] != PURIFICATION_BOOK:
            raise ValueError("purification book changed")
        result = conn.execute(
            """UPDATE character_items SET extra_json=?,updated_at=CURRENT_TIMESTAMP
               WHERE item_uid=? AND character_id=? AND list_type=0 AND slot_index=?""",
            (merge_amplify_state(target["extra_json"], stat, value), target["item_uid"], cid, target_slot),
        )
        if result.rowcount != 1:
            raise ValueError("purification target changed")
        return book["stack_count"] - 1, stat, value


def handle_purify_equipment(server, body, session):
    from game.player_assist import _town_target
    from game.player_exchange import service_for

    try:
        if len(body) != REQUEST.size or session is None or not _town_target(session):
            raise ValueError("purification requires the selected town character")
        target, item, book_slot, book = REQUEST.unpack(body)
        if target < 3 or book_slot < 3 or target == book_slot or item <= 0 or book != PURIFICATION_BOOK:
            raise ValueError("invalid purification request")
        exchange = service_for(server)
        with exchange.lock:
            if exchange.busy(exchange.owned(session)):
                raise ValueError("purification unavailable during trade")
            remaining, stat, value = _purify(server, session, target, item, book_slot)
    except (OSError, ValueError) as error:
        return [server._codec_response(1, OPCODE, b"\x00\x01")], f"purification rejected: {error}"
    ack = SUCCESS.pack(1, book_slot, remaining, target, stat, value)
    return [server._codec_response(1, OPCODE, ack)], "purification settled"
