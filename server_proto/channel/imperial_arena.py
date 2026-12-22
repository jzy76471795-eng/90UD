"""Isolated 90US Imperial Arena channel metadata."""
import os

ARENA_CHANNEL_ID = 187
ARENA_CHANNEL_TYPE = 39
ARENA_CHANNEL_GROUP = "[tagtournament]"
US_CHANNEL_TYPE = 3


def arena_entry_enabled():
    return os.environ.get("USDOF_IMPERIAL_ARENA_CHANNEL") == "1"


def is_arena_channel_row(row):
    return (
        row.channel_id == ARENA_CHANNEL_ID
        and row.kind == ARENA_CHANNEL_TYPE
        and row.group_key.strip().lower() == ARENA_CHANNEL_GROUP
    )
