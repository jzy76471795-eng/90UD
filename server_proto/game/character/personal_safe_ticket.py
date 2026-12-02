"""Use the season reward ticket under 90US's fixed personal-safe capacity."""
import struct

from game.character.item_metadata import resolve_item_metadata


OPCODE = 0x0198
SEASON_SAFE_TICKET = 490001934
UPGRADE_CARGO = "[upgrade cargo]"


def handle_personal_safe_ticket(server, plain, session):
    from game.player_assist import _town_target

    def reject(reason):
        return [server._codec_response(1, OPCODE, b"\x00\x13")], f"personal_safe_ticket reject={reason}"

    # The native action carries a u16 Main slot. The codec can pad it to four bytes.
    if len(plain) not in (2, 4) or any(plain[2:]):
        return reject("layout")
    slot, = struct.unpack_from("<H", plain)
    if slot < 2 or session is None or not _town_target(session):
        return reject("slot_or_town")

    repo = server._repo()
    cid = session.selected_character_id
    aid = getattr(session, "account_id", None)
    if not aid or repo.get_account_id_for_character(cid) != aid:
        return reject("character_owner")
    row = repo.get_inventory_item_at(cid, list_type=repo.INVENTORY_LIST_MAIN, slot_index=slot)
    if (not row or row["item_template_id"] != SEASON_SAFE_TICKET
            or row["item_kind"] != "stackable" or row["stack_count"] <= 0):
        return reject("ticket_missing")
    meta = resolve_item_metadata(SEASON_SAFE_TICKET)
    if not meta.is_stackable or meta.action_type != UPGRADE_CARGO or meta.action_values:
        return reject("ticket_definition")

    # Main game setup gives every character the full 200-slot personal safe.
    # A maximum-tier failure keeps the ticket and leaves the container untouched.
    return reject("personal_safe_maximum")
