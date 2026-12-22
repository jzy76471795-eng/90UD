"""Read a confirmed Game room and produce an arena settlement intent."""

from dataclasses import dataclass, replace
from datetime import datetime, timezone
from functools import lru_cache
import sqlite3
from time import monotonic_ns
from typing import Mapping

from game.dungeon.imperial_arena_day import ArenaRoomBinding
from game.imperial_arena_rewards import (
    ArenaRewardDenied, ConfirmedArenaSettlement, load_reward_rules, settle_arena_rewards,
)


class ArenaRoomNotSettled(ValueError):
    """The Game state does not prove that the current arena round has ended."""


@dataclass(frozen=True)
class ArenaSettlementCursor:
    room_binding: ArenaRoomBinding
    account_id: int
    recipient_id: int
    roster: tuple[int, int]
    run_id: str
    run_generation: int
    # Only the Game owner records this prefix after verifying each room.
    confirmed_rooms: tuple[tuple[int, int], ...] = ()
    started_ns: int | None = None
    finished_ns: int | None = None
    finished_at: datetime | None = None


@dataclass(frozen=True)
class ArenaRoomSettlement:
    event: ConfirmedArenaSettlement
    cursor: ArenaSettlementCursor


def _check_run(session, cursor):
    binding = getattr(session, "imperial_arena_room_binding", None)
    if not isinstance(binding, ArenaRoomBinding) or binding is not cursor.room_binding:
        raise ArenaRoomNotSettled("arena_settle_room_not_bound")
    schedule = binding.schedule
    if (schedule.dungeon_id not in (320, 336) or not getattr(session, "in_dungeon_run", False)
            or getattr(session, "selected_dungeon_id", None) != schedule.dungeon_id):
        raise ArenaRoomNotSettled("arena_settle_not_arena_dungeon")
    if (getattr(session, "selected_channel_id", None) != binding.channel_id
            or getattr(session, "selected_character_id", None) != binding.character_id
            or getattr(session, "account_id", None) != cursor.account_id
            or cursor.recipient_id != binding.character_id
            or type(cursor.roster) is not tuple or len(cursor.roster) != 2
            or any(type(cid) is not int or cid <= 0 for cid in cursor.roster)
            or cursor.roster[0] == cursor.roster[1] or cursor.recipient_id not in cursor.roster):
        raise ArenaRoomNotSettled("arena_settle_wrong_session_owner")
    if (type(cursor.run_id) is not str or len(cursor.run_id) != 32
            or getattr(session, "imperial_arena_run_id", None) != cursor.run_id
            or type(cursor.run_generation) is not int or cursor.run_generation <= 0
            or getattr(session, "dungeon_run_generation", None) != cursor.run_generation
            or binding.run_started is None
            or getattr(session, "dungeon_run_started_monotonic", None) != binding.run_started):
        raise ArenaRoomNotSettled("arena_settle_run_replaced")
    return schedule


def settlement_from_cleared_room(session, cursor: ArenaSettlementCursor) -> ArenaRoomSettlement:
    """Derive settlement from session-owned state after a confirmed actor death.

    The Game owner supplies its existing cursor under serialized session
    processing and installs the returned cursor after successful settlement.
    This function has no wire payload, does not modify the session, and does
    not write rewards. The reward transaction will recheck the active run.
    """
    if not isinstance(cursor, ArenaSettlementCursor):
        raise ArenaRoomNotSettled("arena_settle_missing_cursor")
    schedule = _check_run(session, cursor)
    position = getattr(session, "dungeon_cell_x", None)
    if (type(position) is not int or not 1 <= position <= len(schedule.rounds)
            or getattr(session, "dungeon_cell_y", None) != 0):
        raise ArenaRoomNotSettled("arena_settle_not_combat_room")
    expected = tuple((room.map_id, room.monster_id) for room in schedule.rounds[:position])
    known = cursor.confirmed_rooms
    if known not in (expected[:-1], expected):
        raise ArenaRoomNotSettled("arena_settle_missing_contiguous_prefix")
    map_id, boss_id = expected[-1]
    if getattr(session, "dungeon_map_index", None) != map_id:
        raise ArenaRoomNotSettled("arena_settle_wrong_room_map")
    if getattr(session, "dungeon_finish_loading", None) is not True:
        raise ArenaRoomNotSettled("arena_settle_waiting_for_0025")

    actors = getattr(session, "dungeon_room_mons", None)
    if (not isinstance(actors, (tuple, list)) or not actors
            or any(not isinstance(actor, Mapping) for actor in actors)):
        raise ArenaRoomNotSettled("arena_settle_missing_actor_state")
    bosses = [actor for actor in actors if (actor.get("code") or actor.get("script_id")) == boss_id]
    if len(bosses) != 1 or bosses[0].get("killed") is not True:
        raise ArenaRoomNotSettled("arena_settle_exact_boss_not_defeated")
    if any(actor.get("is_blocking", True) and actor.get("killed") is not True for actor in actors):
        raise ArenaRoomNotSettled("arena_settle_blocking_actors_alive")

    event = ConfirmedArenaSettlement(
        account_id=cursor.account_id, recipient_id=cursor.recipient_id, roster=cursor.roster,
        run_id=cursor.run_id, schedule=schedule, cleared_rounds=len(expected),
    )
    return ArenaRoomSettlement(event, replace(cursor, confirmed_rooms=expected))


def expected_round_actors(session, cursor):
    """Validate the room and loading acknowledgement before accepting a native death."""
    schedule = _check_run(session, cursor)
    x = getattr(session, "dungeon_cell_x", None)
    if (
        type(x) is not int or not 1 <= x <= len(schedule.rounds)
        or getattr(session, "dungeon_cell_y", None) != 0
        or getattr(session, "dungeon_map_index", None) != schedule.rounds[x - 1].map_id
        or getattr(session, "dungeon_finish_loading", None) is not True
    ):
        raise ArenaRoomNotSettled("arena_death_outside_loaded_round")
    previous = tuple((room.map_id, room.monster_id) for room in schedule.rounds[:x - 1])
    current = (schedule.rounds[x - 1].map_id, schedule.rounds[x - 1].monster_id)
    if cursor.confirmed_rooms not in (previous, (*previous, current)):
        raise ArenaRoomNotSettled("arena_death_without_previous_round")
    return session.dungeon_room_mons


def start_weekly_clock(session):
    cursor = getattr(session, "imperial_arena_settlement_cursor", None)
    if cursor is None or cursor.started_ns is not None or getattr(session, "dungeon_cell_x", None) != 1:
        return
    try:
        expected_round_actors(session, cursor)
    except ArenaRoomNotSettled:
        return
    session.imperial_arena_settlement_cursor = replace(cursor, started_ns=monotonic_ns())


@lru_cache(maxsize=2)
def _rules(reader):
    from game.character.item_metadata import resolve_item_metadata

    return load_reward_rules(reader, lambda iid: resolve_item_metadata(iid).source_path)


def commit_current_room(server, session):
    """Persist a confirmed round before marking it traversable."""
    from game.chain_loader import load_chain
    from game.native_chat import system_notice
    from game.native_mailbox import store_for
    from pvf.pvf_runtime import get_or_open_shared_reader

    cursor = session.imperial_arena_settlement_cursor
    try:
        round_result = settlement_from_cleared_room(session, cursor)
    except ArenaRoomNotSettled as exc:
        return [], str(exc)
    if round_result.cursor == cursor:
        return [], "arena_round_already_committed"
    event = round_result.event
    final = event.cleared_rounds == len(event.schedule.rounds)
    settled_at = datetime.now(timezone.utc)
    if final and event.schedule.dungeon_id == 336 and cursor.started_ns is not None:
        if cursor.finished_ns is None:
            cursor = replace(cursor, finished_ns=monotonic_ns(), finished_at=settled_at)
            session.imperial_arena_settlement_cursor = cursor
        elapsed = max(1, (cursor.finished_ns - cursor.started_ns) // 1_000_000)
        event = replace(event, elapsed_ms=elapsed)
        settled_at = cursor.finished_at
    try:
        deliveries = settle_arena_rewards(
            store_for(server), _rules(get_or_open_shared_reader()), event, now=settled_at,
        )
    except (ArenaRewardDenied, sqlite3.Error, KeyError, OSError, ValueError) as exc:
        server.log(f"[ArenaSettlement] round settlement deferred: {type(exc).__name__}")
        return [], "arena_round_commit_deferred"
    session.imperial_arena_settlement_cursor = replace(
        cursor, confirmed_rooms=round_result.cursor.confirmed_rooms,
    )
    load_chain("helper-dungeon_room_state.py").mark_room_cleared(session, event.cleared_rounds, 0)
    text = "帝国竞技场挑战完成。" if final else f"第 {event.cleared_rounds} 回合已完成。"
    if event.elapsed_ms is not None:
        seconds, fraction = divmod(event.elapsed_ms, 1000)
        text += f"困难模式用时 {seconds}.{fraction:03d} 秒。"
    if deliveries:
        text += "奖励已通过邮件发放。"
    if final:
        text += "可返回候场大厅。"
    return [system_notice(server, text)], f"arena_round_committed={event.cleared_rounds}; mail={len(deliveries)}"
