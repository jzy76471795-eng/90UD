"""C1/019E native monster-card binder submit."""
from struct import unpack_from
from uuid import uuid4

from game.chain_loader import load_chain
from game.character.inventory_item_view import InventoryItemView
from game.character.monster_card import settle_compound, settlement_rejection_errors
from game.character.payloads import build_item_list_update_000e
from game.player_assist import _town_target


def inventory_updates(server, changed):
    payloads = load_chain("helper-dungeon_payloads.py")
    updates = []
    for slot, row in changed:
        if row is None:
            body = payloads.build_item_list_clear_slot_000e(slot, list_type=0)
        else:
            body = build_item_list_update_000e([InventoryItemView(row)], list_type=0)
        updates.append(server._codec_response(0, 0x000E, body))
    return updates


def handle_monster_card_compound(server, session, body: bytes, sequence: int | None):
    if not _town_target(session) or sequence is None or len(body) < 3:
        return [], "C1/019E rejected invalid context"
    binder, count = unpack_from("<HB", body)
    if not 2 <= count <= 5 or len(body) != 3 + count * 2:
        return [], "C1/019E rejected invalid length"
    last = getattr(session, "monster_card_compound_sequence", None)
    if last is not None and not 0 < ((sequence - last) & 0xFFFF) < 0x8000:
        return [], "C1/019E replay ignored"

    slots = unpack_from(f"<{count}H", body, 3)
    # Store an independent key because a connection sequence wraps.
    try:
        item, changed = settle_compound(server, session, binder, slots, uuid4().hex)
    except settlement_rejection_errors(server._repo()) as exc:
        session.monster_card_compound_sequence = sequence
        reason = str(exc) if isinstance(exc, ValueError) else type(exc).__name__
        return [], f"C1/019E rejected {reason}"
    session.monster_card_compound_sequence = sequence
    return inventory_updates(server, changed), f"C1/019E compound committed item={item}"
