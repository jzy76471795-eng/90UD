"""Project registered equipment's own system statuses on the selected game session."""
from dataclasses import dataclass
import sqlite3
import time

from game.character.pvp_skill_profile import is_duel_channel
from game.guild.guild_benefits import (
    GUILD_MEMBERSHIP_STATUS, GUILD_STATUS_ACTIVE_SET_OPCODE, GUILD_STATUS_REMOVE_OPCODE,
    GUILD_STATUS_UPSERT_OPCODE, GuildStatusRecord, build_guild_status_active_set_body,
    build_guild_status_remove_body, build_guild_status_upsert_body,
)
from game.shop.name_decoration_stats import NAME_DECORATION_STATUS_ID


@dataclass
class CastStatusProjection:
    owner: tuple
    applied: frozenset = frozenset()
    other_active: tuple = ()
    base_received: bool = False
    name_decoration_expires_at: int = 0
    name_decoration_synced: bool = False

    def active_ids(self, *, now_unix=None):
        now = int(time.time()) if now_unix is None else int(now_unix)
        names = (NAME_DECORATION_STATUS_ID,) if self.name_decoration_expires_at > now else ()
        return tuple(dict.fromkeys(self.other_active + tuple(sorted(self.applied)) + names))


def _projection(session):
    if session is None:
        return None
    cid = getattr(session, 'selected_character_id', None)
    aid = getattr(session, 'account_id', None)
    if not cid or not aid:
        return None
    owner = (int(cid), int(aid))
    state = getattr(session, 'buff_cast_projection', None)
    if state is None or state.owner != owner:
        state = CastStatusProjection(owner)
        session.buff_cast_projection = state
    return state


def guild_active_ids(session, membership_active, *, base_ids=()):
    """The guild producer owns only its membership ID; preserve other producers."""
    state = _projection(session)
    guild_id = GUILD_MEMBERSHIP_STATUS.status_id
    foreign = (state.other_active if state else ()) + tuple(base_ids)
    base = tuple(dict.fromkeys(sid for sid in foreign if sid not in (guild_id, NAME_DECORATION_STATUS_ID)))
    if membership_active:
        base += (guild_id,)
    if state is None:
        return base
    state.base_received = True
    state.other_active = base
    return state.active_ids()


def withdraw_duel_before_guild_snapshot(server, session):
    state = _projection(session)
    if state is None or not state.applied:
        return ()
    is_duel = is_duel_channel(getattr(session, 'selected_channel_id', None))
    if not is_duel:
        repository = getattr(server, '_repo', None)
        is_duel = callable(repository) and getattr(repository(), 'is_pvp_skill_profile', False) is True
    if not is_duel:
        return ()
    # The guild producer immediately appends its updated full snapshot.
    return tuple((packet, 'withdraw PvE registered status on duel connection')
                 for packet in sync(server, session, in_dungeon=False, send_active_set=False))


def sync(server, session, *, in_dungeon, new_room=False, send_active_set=True):
    state = _projection(session)
    if state is None:
        return []
    previous = state.applied
    desired = frozenset()
    if in_dungeon:
        try:
            from game.character.buff_cast_status import desired_ids, managed_ids
            from game.character.collectbox_buff_panel import enabled
            # The same finish-loading handler can also run on a duel connection.
            if (not getattr(session, 'dungeon_tournament_active', False)
                    and not is_duel_channel(getattr(session, 'selected_channel_id', None)) and enabled()):
                repository = getattr(server, '_repo', None)
                if not callable(repository):
                    return []
                repo = repository()
                if getattr(repo, 'is_pvp_skill_profile', False) is not True:
                    if not getattr(session, 'in_dungeon_run', False) or not getattr(session, 'dungeon_finish_loading', False):
                        return []
                    managed = managed_ids()
                    if managed:
                        desired = frozenset(desired_ids(repo, state.owner)) & managed
        except (OSError, RuntimeError, ValueError, KeyError, ImportError, sqlite3.Error) as exc:
            log = getattr(server, 'log', None)
            if callable(log):
                log('[BuffRegistration] status projection deferred: ' + type(exc).__name__)
            return []
    remove = sorted(previous - desired)
    add = sorted(desired if new_room else desired - previous)
    if not remove and not add:
        return []
    if not state.base_received:
        from game.guild.guild_repository import GuildRepository
        # A late first snapshot must include the same authoritative membership
        # that the guild producer would normally publish on character login.
        repo = server._repo()
        if getattr(repo, 'db_path', None) is None:
            return []
        try:
            membership = GuildRepository.for_character_repository(repo).is_character_in_guild(state.owner[0])
        except (OSError, ValueError, sqlite3.Error):
            return []
        guild_active_ids(session, membership)
    packets = []
    for offset in range(0, len(remove), 255):
        body = build_guild_status_remove_body(remove[offset:offset + 255])
        packets.append(server._codec_response(0, GUILD_STATUS_REMOVE_OPCODE, body))
    for offset in range(0, len(add), 255):
        rows = (GuildStatusRecord(sid, 0, 0, 1) for sid in add[offset:offset + 255])
        packets.append(server._codec_response(0, GUILD_STATUS_UPSERT_OPCODE, build_guild_status_upsert_body(rows)))
    state.applied = desired
    if send_active_set:
        packets.append(server._codec_response(0, GUILD_STATUS_ACTIVE_SET_OPCODE,
                       build_guild_status_active_set_body(state.active_ids())))
    return packets
