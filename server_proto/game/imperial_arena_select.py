"""Limit the 90US arena selector to its own town gate and channel."""
from game.imperial_arena_channel import TOWN_ID, is_arena_channel

ARENA_DUNGEONS = frozenset((320, 336))
GATE_AREA_ID = 1


def at_arena_selector_gate(session):
    if not is_arena_channel(session) or getattr(session, "cur_town_id", None) != TOWN_ID:
        return False
    if getattr(session, "in_dungeon_run", False):
        return False
    if getattr(session, "in_dungeon_select", False):
        return (
            getattr(session, "pre_select_town_id", None) == TOWN_ID
            and getattr(session, "pre_select_area_id", None) == GATE_AREA_ID
        )
    return getattr(session, "cur_area_id", None) == GATE_AREA_ID


def can_enter_arena_dungeon(session, dungeon_id, level):
    return (
        dungeon_id in ARENA_DUNGEONS
        and level >= 90
        and getattr(session, "in_dungeon_select", False)
        and getattr(session, "dungeon_select_active", False)
        and at_arena_selector_gate(session)
    )
