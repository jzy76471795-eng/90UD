"""Resolve the isolated Imperial Arena waiting room from the active server PVF."""
from functools import lru_cache

from channel.channel_info import extract_server_channels_from_script_text
from channel.imperial_arena import (
    ARENA_CHANNEL_ID,
    ARENA_CHANNEL_GROUP,
    arena_entry_enabled,
    is_arena_channel_row,
)
from game.raid.landing import _actual_gate
from game.town_cera_rooms import TownCeraRoom
from pvf import pvf_runtime

TOWN_ID = 48
TOWN_FILE = "collosseumofempire.twn"
TOWN_MAP = "town/collosseumofempire/collosseumofempire.map"


def is_arena_channel(session):
    channel_id = getattr(session, "selected_channel_id", None)
    return arena_entry_enabled() and type(channel_id) is int and channel_id == ARENA_CHANNEL_ID


@lru_cache(maxsize=1)
def arena_channel_spawn():
    script = pvf_runtime.read_text("etc/channel_info.etc")
    rows = extract_server_channels_from_script_text(script, include_none_group=True)
    arena_rows = [row for row in rows if row.group_key.strip().lower() == ARENA_CHANNEL_GROUP]
    if len(arena_rows) != 1 or not is_arena_channel_row(arena_rows[0]):
        raise ValueError("Imperial Arena requires type 39 on channel 187")
    area_id, path, x, y = _actual_gate(pvf_runtime.read_text(f"town/{TOWN_FILE}"))
    if path.replace("\\", "/").lower() != TOWN_MAP:
        raise ValueError("Imperial Arena channel requires the registered waiting-room map")
    return TownCeraRoom(
        town_id=TOWN_ID, area_id=area_id, pos_x=x, pos_y=y, direction=5,
        area_state=3, map_path=path, file_name=TOWN_FILE, source="imperial-arena-pvf-gate",
    )
