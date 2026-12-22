"""C1/025C native monster-card upgrade."""
from struct import unpack
from uuid import uuid4

from game.chain_loader import load_chain
from game.character.monster_card import settle_upgrade, settlement_rejection_errors
from game.player_assist import _town_target


def handle_monster_card_upgrade(server, session, body: bytes, sequence: int | None):
    if not _town_target(session) or sequence is None or len(body) != 7:
        return [], "C1/025C rejected invalid context or length"
    target_list, target, quantity, material_list, material = unpack("<BHBBH", body)
    if (target_list, quantity, material_list) != (0, 1, 0):
        return [], "C1/025C rejected unexpected inventory list or quantity"
    last = getattr(session, "monster_card_upgrade_sequence", None)
    if last is not None and not 0 < ((sequence - last) & 0xFFFF) < 0x8000:
        return [], "C1/025C replay ignored"
    try:
        succeeded, changed = settle_upgrade(server, session, target, material, uuid4().hex)
    except settlement_rejection_errors(server._repo()) as exc:
        session.monster_card_upgrade_sequence = sequence
        reason = str(exc) if isinstance(exc, ValueError) else type(exc).__name__
        return [], f"C1/025C rejected {reason}"
    session.monster_card_upgrade_sequence = sequence
    compound = load_chain("opcode019e-monster_card_compound.py")
    return compound.inventory_updates(server, changed), f"C1/025C upgrade settled upgraded={int(succeeded)}"
