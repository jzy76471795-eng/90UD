"""Charge the selected crystal from the shared inventory during a dungeon run."""

import time

from game.chain_loader import load_chain
from game.shop.cube_contract import (
    CUBE_CONTRACT_ITEM_IDS, CUBE_CONTRACT_NO_SELECTION, CUBE_CONTRACT_STATE_OPCODE,
    build_cube_contract_state_body, resolve_cube_contract_state,
)


INTERVAL = 30


def run_key(session):
    run = getattr(session, '_ordinary_fatigue_run', None)
    if (not run or not getattr(session, 'in_dungeon_run', False)
            or getattr(session, 'dungeon_clear_phase', 0) > 0
            or getattr(session, 'channel_move_settled', False)
            or run[1] != getattr(session, 'selected_character_id', None)
            or run[2] != getattr(session, 'selected_dungeon_id', None)):
        return None
    return run[0]


def _arm_timer(session, key, *, monotonic=None):
    current = getattr(session, '_cube_contract_due', None)
    if current is not None and current[0] == key:
        return
    now = time.monotonic() if monotonic is None else monotonic
    session._cube_contract_due = (key, now + INTERVAL)


def on_first_ready_room(server, session, *, monotonic=None):
    """Restore the native effect selection after the dungeon actor is loaded."""
    key = run_key(session)
    if key is None or getattr(session, '_cube_contract_ready_run', None) == key:
        return None
    state = resolve_cube_contract_state(
        server._repo(), account_id=session.account_id, character_id=session.selected_character_id,
    )
    if state.stored_selection == CUBE_CONTRACT_NO_SELECTION:
        session._cube_contract_ready_run = key
        return None
    packet = server._codec_response(0, CUBE_CONTRACT_STATE_OPCODE, state.to_body())
    if state.wire_selection != CUBE_CONTRACT_NO_SELECTION:
        _arm_timer(session, key, monotonic=monotonic)
    session._cube_contract_ready_run = key
    return packet


def selection_committed(session, selection):
    if selection == CUBE_CONTRACT_NO_SELECTION:
        session._cube_contract_due = None
        return
    key = run_key(session)
    if key is not None and getattr(session, 'dungeon_finish_loading', False):
        _arm_timer(session, key)


def settle_tick(repo, account_id, character_id, now):
    """Return the changed cube slot and whether to clear the current selection."""
    with repo.inventory_transaction_scope() as conn:
        if repo.get_account_id_for_character(character_id) != account_id:
            return None, False, False
        info = resolve_cube_contract_state(
            repo, account_id=account_id, character_id=character_id, now_unix=now,
        )
        if info.wire_selection == CUBE_CONTRACT_NO_SELECTION:
            return None, False, info.stored_selection != CUBE_CONTRACT_NO_SELECTION
        item_id = CUBE_CONTRACT_ITEM_IDS[info.wire_selection]
        ok, note, detail = repo.consume_cube_fragment(account_id, item_id, 1)
        if not ok and not note.startswith('cube_insufficient'):
            raise RuntimeError(f'crystal debit failed: {note}')
        if not ok or not detail['remaining']:
            conn.execute(
                'UPDATE character_cube_contract_settings SET selection=?,updated_at=CURRENT_TIMESTAMP '
                'WHERE character_id=? AND selection=?',
                (CUBE_CONTRACT_NO_SELECTION, character_id, info.stored_selection),
            )
            return int(detail['slot_index']) if ok else None, False, True
        return int(detail['slot_index']), True, False


def due_packets(server, session, *, monotonic=None, now_unix=None):
    due = getattr(session, '_cube_contract_due', None)
    if due is None:
        return []
    key, deadline = due
    if key != run_key(session):
        session._cube_contract_due = None
        return []
    tick = time.monotonic() if monotonic is None else monotonic
    if tick < deadline:
        return []
    now = int(time.time()) if now_unix is None else now_unix
    repo = server._repo()
    cid = int(session.selected_character_id)
    slot, ongoing, cleared = settle_tick(repo, int(session.account_id), cid, now)
    session._cube_contract_due = (key, tick + INTERVAL) if ongoing else None
    packets = []
    if slot is not None:
        inventory = load_chain('helper-random_container.py')
        updates, _ = inventory.build_changed_inventory_refreshes(
            server, repo, character_id=cid, now_unix=now,
            detail={'changed_list_types': (0,), 'changed_slots': {0: (slot,)}},
        )
        packets.extend(updates)
    if cleared:
        packets.append(server._codec_response(
            0, CUBE_CONTRACT_STATE_OPCODE, build_cube_contract_state_body(CUBE_CONTRACT_NO_SELECTION),
        ))
    return packets
