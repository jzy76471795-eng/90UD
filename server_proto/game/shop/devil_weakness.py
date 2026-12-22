"""Ordinary dungeon withdrawal and contract recovery in 90US."""

from functools import lru_cache
import sqlite3
import struct
import time
from dataclasses import dataclass
from threading import RLock

from game.character.character_db import CLIENT_GOLD_DISPLAY_CAP
from game.raid.ownership import owns_raid_membership
from game.shop import devil_contract
from game.shop.cube_contract_dungeon import run_key
from mysql_backend import MySQLWriteGateUnavailable


_SETTLEMENT_ERRORS = (OSError, sqlite3.Error, ValueError, MySQLWriteGateUnavailable)
try:
    from pymysql import MySQLError
except ImportError:
    pass
else:
    _SETTLEMENT_ERRORS += (MySQLError,)


FAIL_CLEAR_NOTICE = 0x0021
STAMINA_NOTICE = 0x0004
RECOVER_STAMINA = 0x0009
INITIAL_VITALITY = 10
RECOVERY_INTERVAL = 60
RECOVERY_INCREMENT = 9
RECOVERY_SECONDS = 10 * RECOVERY_INTERVAL
MINIMUM_LEVEL = 20
_recovery_gate = RLock()


@dataclass(frozen=True)
class Withdrawal:
    account_id: int
    character_id: int
    deadline: float


def prepare_withdrawal(server, session, character_id, opcode):
    """The normal leave flow already owns and validates the selected run."""
    if (opcode != 0x002A or session is None
            or not getattr(session, 'dungeon_finish_loading', False)):
        return None
    if run_key(session) is None or not character_id or character_id != session.selected_character_id:
        return None
    if (session._ordinary_fatigue_run[3] <= 0 or getattr(session, 'dungeon_tournament_active', False)
            or owns_raid_membership(server, session)):
        return None
    account_id = getattr(session, 'account_id', None)
    if not account_id:
        return None
    repo = server._repo()
    level_job = repo.get_character_level_job(character_id)
    if (not level_job or level_job[0] < MINIMUM_LEVEL
            or repo.get_account_id_for_character(character_id) != account_id):
        return None
    return Withdrawal(account_id, character_id, time.monotonic() + RECOVERY_SECONDS)


def withdrawal_vitality(withdrawal, character_id):
    if withdrawal is None or withdrawal.character_id != character_id:
        return 100
    remaining = withdrawal.deadline - time.monotonic()
    if remaining <= 0:
        return 100
    steps = max(0, int((RECOVERY_SECONDS - remaining) // RECOVERY_INTERVAL))
    return INITIAL_VITALITY + RECOVERY_INCREMENT * steps


def session_vitality(session, character_id):
    entry = getattr(session, '_devil_weakness_withdrawal', None)
    if entry is None or entry.account_id != getattr(session, 'account_id', None):
        return 100
    return withdrawal_vitality(entry, character_id)


def project_withdrawal(server, session, withdrawal):
    packet = server._codec_response(0, FAIL_CLEAR_NOTICE, bytes((INITIAL_VITALITY,)))
    session._devil_weakness_withdrawal = withdrawal
    session._withdrawal_vitality_sent = INITIAL_VITALITY
    return packet


def natural_recovery_packet(server, session):
    entry = getattr(session, '_devil_weakness_withdrawal', None)
    if (entry is None or entry.account_id != session.account_id
            or entry.character_id != session.selected_character_id
            or session.in_dungeon_run or session.in_dungeon_select or session.channel_move_settled
            or not session.enter_seria_settled):
        return None
    vitality = withdrawal_vitality(entry, entry.character_id)
    if vitality == getattr(session, '_withdrawal_vitality_sent', INITIAL_VITALITY):
        return None
    packet = server._codec_response(0, STAMINA_NOTICE, bytes((vitality,)))
    session._withdrawal_vitality_sent = vitality
    if vitality == 100:
        session._devil_weakness_withdrawal = None
    return packet


@lru_cache(maxsize=1)
def _recovery_prices():
    from pvf.pvf_runtime import read_text

    tag = '[stamina recovery cost]'
    table = read_text('etc/(r)serverparameter.etc').split(tag, 1)
    if len(table) != 2:
        raise ValueError('missing native stamina recovery cost')
    prices = tuple(map(int, table[1].split('[', 1)[0].split()))
    if len(prices) < MINIMUM_LEVEL or any(price < 0 for price in prices):
        raise ValueError('invalid native stamina recovery cost')
    return prices


def _native_recovery_reply(server, gold):
    # Stage3 reads the wallet amount and sets client stamina to 100.
    return server._codec_response(
        1, RECOVER_STAMINA, struct.pack('<BI', 1, min(gold, CLIENT_GOLD_DISPLAY_CAP)),
    )


def _in_town(session):
    return (session is not None and getattr(session, 'enter_seria_settled', False)
            and not session.in_dungeon_run and not session.in_dungeon_select
            and not session.channel_move_settled)


def handle_npc_recovery(server, session, body):
    def failure(code, note):
        return [server._codec_response(1, RECOVER_STAMINA, bytes((0, code)))], note

    if body or not _in_town(session):
        return failure(4, 'stamina recovery requires an empty native town request')
    cid, account = session.selected_character_id, session.account_id
    with _recovery_gate:
        entry = getattr(session, '_devil_weakness_withdrawal', None)
        vitality = withdrawal_vitality(entry, cid)
        if vitality == 100 or entry.account_id != account:
            return failure(18, 'stamina recovery has no current withdrawal')
        try:
            repo = server._repo()
            with repo.inventory_transaction_scope() as conn:
                wallet = repo._character_wallet_tx(conn, cid)
                if wallet['account_id'] != account:
                    return failure(4, 'stamina recovery character owner mismatch')
                if devil_contract.active(conn, account, devil_contract.WEAKNESS, int(time.time())):
                    cost, gold = 0, wallet['gold']
                else:
                    level_job = repo.get_character_level_job(cid)
                    if not level_job or not MINIMUM_LEVEL <= level_job[0] <= 90:
                        return failure(4, 'stamina recovery level is outside the native NPC range')
                    level = level_job[0]
                    prices = _recovery_prices()
                    cost = prices[min(level, len(prices)) - 1] * (100 - vitality) // 90
                    paid, _, gold = repo.spend_wallet_gold(cid, cost)
                    if not paid:
                        return failure(22, 'stamina recovery insufficient gold')
                packet = _native_recovery_reply(server, gold)
        except _SETTLEMENT_ERRORS:
            return failure(4, 'stamina recovery could not settle')
        session._devil_weakness_withdrawal = None
        return [packet], f'native stamina recovery cost={cost} vitality={vitality}->100'


def recover_on_return(server, session, withdrawal):
    session._devil_weakness_withdrawal = withdrawal
    try:
        packet, _ = _settle_without_gold(
            server, session, withdrawal.account_id, withdrawal.character_id, int(time.time()),
        )
    except _SETTLEMENT_ERRORS:
        return None
    return packet


def _settle_without_gold(server, session, account_id, character_id, now):
    with _recovery_gate:
        entry = getattr(session, '_devil_weakness_withdrawal', None)
        if (entry is None or entry.account_id != account_id
                or withdrawal_vitality(entry, character_id) == 100):
            return None, '现在没有需要解除的虚弱状态。'
        repo = server._repo()
        with repo.inventory_transaction_scope() as conn:
            if not devil_contract.active(conn, account_id, devil_contract.WEAKNESS, now):
                return None, '没有生效的免费解除虚弱契约。'
            wallet = repo._character_wallet_tx(conn, character_id)
            if wallet['account_id'] != account_id:
                return None, '当前角色不属于此账号。'
            packet = _native_recovery_reply(server, wallet['gold'])
        session._devil_weakness_withdrawal = None
        return packet, '已免费解除虚弱。'


def handle_chat_recovery(server, session, account_id, character_id, argument):
    from game.native_chat import system_notice

    packets = [server._codec_response(1, 0x0011, b'\x01')]
    if argument.strip().lower() != b'recover':
        notice = '请输入 !contract recover。'
    elif (getattr(session, 'in_dungeon_run', False)
            or getattr(session, 'in_dungeon_select', False)
            or getattr(session, 'channel_move_settled', False)
            or getattr(session, 'account_id', None) != account_id
            or getattr(session, 'selected_character_id', None) != character_id):
        notice = '请在城镇使用免费解除虚弱。'
    else:
        try:
            packet, notice = _settle_without_gold(
                server, session, account_id, character_id, int(time.time()),
            )
            if packet is not None:
                packets.append(packet)
        except _SETTLEMENT_ERRORS:
            notice = '暂时无法解除虚弱。'
    packets.append(system_notice(server, notice))
    return packets, 'devil contract weakness recovery'
