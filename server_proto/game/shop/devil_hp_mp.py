"""Authorize a single native HP/MP restore for the selected ordinary dungeon run."""

from dataclasses import dataclass
import re
import secrets
import struct
import time

from game.character.pvp_skill_profile import is_duel_channel
from game.quest.quest_common import env_bool
from game.shop import devil_contract
from game.shop.cube_contract_dungeon import run_key
from game.shop.devil_weakness import withdrawal_vitality
from pvf import pvf_runtime


PREPARE = 'devil-hp-mp-prepare'
RECOVER = 'devil-hp-mp-recover'
ACTIONS = frozenset((PREPARE, RECOVER))
TARGET = re.compile(r'([1-9][0-9]{0,18})/([1-9][0-9]{0,18})/([1-9][0-9]{0,18})')
RECOVERY_ITEM_ID = 490796017
RECOVERY_RESOURCE = 'stackable/90us_devil_hp_mp_recovery.stk'
TOKEN_SECONDS = 4


@dataclass(frozen=True)
class ArmedRecovery:
    run: str
    token: int
    expires: float


def enabled():
    return (env_bool('USDOF_DEVIL_HPMP_PRODUCTION', False)
            or env_bool('USDOF_DEVIL_HPMP_ISOLATED', False))


def parse_target(raw):
    match = TARGET.fullmatch(raw) if isinstance(raw, str) else None
    if not match:
        raise ValueError('invalid recovery request')
    token, hp, maximum = map(int, match.groups())
    if token > 0x7fffffffffffffff or maximum > 0x7fffffffffffffff or not 0 < hp * 2 < maximum:
        raise ValueError('invalid recovery threshold')
    return token, hp, maximum


def _eligible_run(server, session):
    key = run_key(session)
    cid = getattr(session, 'selected_character_id', 0)
    account = getattr(session, 'account_id', 0)
    if (not enabled() or key is None or not cid or not account or account != server.account_id
            or not getattr(session, 'dungeon_finish_loading', False)
            or getattr(session, 'dungeon_death_pending', False)
            or getattr(session, 'dungeon_tower_kind', None)
            or is_duel_channel(getattr(session, 'selected_channel_id', None))
            or getattr(session, '_devil_recovered_run', None) == key):
        return None
    if withdrawal_vitality(getattr(session, '_devil_weakness_withdrawal', None), cid) != 100:
        return None
    repo = server._repo()
    if (getattr(repo, 'is_pvp_skill_profile', False) is True
            or repo.get_account_id_for_character(cid) != account
            or not devil_contract.account_service_active(repo, account, devil_contract.HP_MP, int(time.time()))):
        return None
    try:
        pvf_runtime.ensure_shared_reader().get_entry(RECOVERY_RESOURCE)
    except KeyError:
        return None
    return key


def handle(server, session, action, recovery_target=None):
    """Run on the authenticated Game connection thread, never on the bridge thread."""
    key = _eligible_run(server, session)
    now = time.monotonic()
    armed = getattr(session, '_devil_armed_recovery', None)
    if key is None:
        return [], {'lease': 0, 'recovered': False}, 'devil HP/MP not eligible'
    if action == PREPARE:
        if armed is None or armed.run != key or now >= armed.expires:
            armed = ArmedRecovery(key, secrets.randbelow(0x7ffffffffffffffe) + 1, now + TOKEN_SECONDS)
            session._devil_armed_recovery = armed
        return [], {'lease': armed.token, 'recovered': False}, 'devil HP/MP ready'
    token, hp, maximum = recovery_target
    if (armed is None or armed.run != key or now >= armed.expires
            or armed.token != token or not 0 < hp * 2 < maximum):
        return [], {'lease': 0, 'recovered': False}, 'devil HP/MP expired or outside threshold'
    packet = server._codec_response(0, 0x0346, struct.pack('<I', RECOVERY_ITEM_ID))
    session._devil_recovered_run = key
    session._devil_armed_recovery = None
    return [packet], {'lease': 0, 'recovered': True}, 'devil HP/MP native full recovery'
