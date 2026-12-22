"""Project the Devil Contract entry buff through the US native item effect."""

import sqlite3
import struct
import time

from game.character.pvp_skill_profile import is_duel_channel
from game.shop import devil_contract
from pvf import pvf_runtime

EFFECT_ITEM_ID = 490796016
EFFECT_RESOURCE = 'stackable/90us_devil_dungeon_buff.stk'
AUTO_USE_EFFECT_OPCODE = 0x0346


def on_first_ready_room(server, session):
    """Apply one entry buff per authenticated role/run and debit its daily use."""
    if not getattr(session, 'in_dungeon_run', False):
        return None
    generation = getattr(session, 'dungeon_run_generation', 0)
    character_id = getattr(session, 'selected_character_id', 0)
    account_id = getattr(session, 'account_id', 0)
    if (not generation or not character_id or not account_id
            or account_id != server.account_id
            or is_duel_channel(getattr(session, 'selected_channel_id', None))):
        return None
    key = account_id, character_id, generation
    if getattr(session, '_devil_buff_entry', None) == key:
        return None
    errors = (KeyError, OSError, RuntimeError, ValueError, sqlite3.Error)
    try:
        repo = server._repo()
        if getattr(repo, 'mysql_backend', None) is not None:
            from pymysql import MySQLError

            errors += (MySQLError,)
        if getattr(repo, 'is_pvp_skill_profile', False) is True:
            return None
        now = int(time.time())
        if not devil_contract.account_service_active(
            repo, account_id, devil_contract.SEVEN_BUFF, now,
        ):
            session._devil_buff_entry = key
            return None
        # A previous paired resource without this carrier cannot display the effect.
        pvf_runtime.ensure_shared_reader().get_entry(EFFECT_RESOURCE)
        packet = server._codec_response(
            0, AUTO_USE_EFFECT_OPCODE, struct.pack('<I', EFFECT_ITEM_ID),
        )
        with repo.inventory_transaction_scope() as conn:
            applied = devil_contract.consume_daily(
                conn, account_id, character_id, devil_contract.SEVEN_BUFF, now,
            )
    except errors as exc:
        server.log(f'[DevilContract] seven buff not applied: {type(exc).__name__}')
        return None
    session._devil_buff_entry = key
    return packet if applied else None
