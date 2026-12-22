"""Project the active name decoration through the existing native timed status."""
from __future__ import annotations

from functools import lru_cache
import re
import sqlite3
import time
from types import SimpleNamespace

from game.guild.guild_benefits import (
    GUILD_STATUS_ACTIVE_SET_OPCODE,
    GUILD_STATUS_REMOVE_OPCODE,
    GUILD_STATUS_UPSERT_OPCODE,
    GuildStatusRecord,
    build_guild_status_active_set_body,
    build_guild_status_remove_body,
    build_guild_status_upsert_body,
)
from game.shop.name_decoration import get_active_name_decoration
from pvf import pvf_runtime


NAME_DECORATION_STATUS_ID = 972
NATIVE_STATUS_PATH = "etc/variousbufflist.etc"
STATUS_GROUP = "90USNameDecoration"
# Stage3 uses these historical status labels for STR/VIT/INT/SPI.
# Native speed status values are percentage points, unlike the EQU source units.
STATUS_EFFECTS = (
    ("physical_attack", 3),
    ("physical_defence", 3),
    ("magical_attack", 3),
    ("magical_defence", 3),
    ("attack_speed", 1),
    ("cast_speed", 1),
    ("move_speed", 1),
)
_MAX_WIRE_DURATION = 0xFFFFFFFF


def has_matching_status_definition(text: str) -> bool:
    blocks = re.findall(
        rf"^\[index\]\s*{NAME_DECORATION_STATUS_ID}\s+(.*?)^\[/index\]", text, re.M | re.S,
    )
    if len(blocks) != 1:
        return False
    block = blocks[0]
    effects = re.findall(
        r"\[effect\]\s*\[name\]\s*`([^`]+)`\s*\[param\]\s*(-?\d+)\s*\[/param\]\s*\[/effect\]",
        block,
    )
    return (
        re.search(rf"\[system group\]\s*`{STATUS_GROUP}`", block) is not None
        and tuple((name, int(value)) for name, value in effects) == STATUS_EFFECTS
        and len(re.findall(r"\[effect\]", block)) == len(STATUS_EFFECTS)
        and re.search(r"\[overlap\]\s*0\s*\[overlap max\]\s*1", block) is not None
        and re.search(r"\[apply type\]\s*\[type\]\s*`expire_time`\s*\[param\]\s*0\s+0\s*\[/param\]\s*\[/apply type\]", block) is not None
        and re.search(r"\[apply dungeon type\]\s*`all`\s*\[/apply dungeon type\]", block) is not None
    )


@lru_cache(maxsize=1)
def _has_status_definition(reader) -> bool:
    return has_matching_status_definition(reader.read_text(NATIVE_STATUS_PATH))


def _matching_pvf_is_ready() -> bool:
    reader = pvf_runtime.get_shared_reader()
    return reader is not None and _has_status_definition(reader)


def pack_name_decoration_status_rows(
    server, session, *, send_active_set=True, now_unix=None,
) -> tuple[tuple[bytes, str], ...]:
    """Refresh the single timed status from durable state for the bound character."""
    from game.character.buff_cast_sync import _projection, guild_active_ids

    projection = _projection(session)
    if projection is None:
        return ()
    now = int(time.time()) if now_unix is None else int(now_unix)
    status_errors = (OSError, RuntimeError, sqlite3.Error, KeyError, ValueError, TypeError)
    try:
        if not _matching_pvf_is_ready():
            return ()
        repo = server._repo()
        if getattr(repo, "mysql_backend", None) is not None:
            from pymysql import MySQLError

            status_errors += (MySQLError,)
        cid, aid = projection.owner
        if int(getattr(server, "account_id", aid)) != aid:
            return ()
        active = get_active_name_decoration(repo, cid, now_unix=now)
        expiry = active.expires_at if active is not None else 0
        if projection.name_decoration_synced and expiry == projection.name_decoration_expires_at:
            return ()
        if send_active_set and not projection.base_received:
            from game.guild.guild_benefits import has_active_guild_membership

            guild_active = has_active_guild_membership(repo, SimpleNamespace(character_id=cid))
            guild_active_ids(session, guild_active)
    except status_errors as exc:
        log = getattr(server, "log", None)
        if callable(log):
            log("[NameDecoration] status projection deferred: " + type(exc).__name__)
        return ()

    if expiry:
        remaining = min(expiry - now, _MAX_WIRE_DURATION)
        status = GuildStatusRecord(NAME_DECORATION_STATUS_ID, 0, remaining, 1)
        opcode = GUILD_STATUS_UPSERT_OPCODE
        body = build_guild_status_upsert_body((status,))
        note = f"name decoration status upsert id={NAME_DECORATION_STATUS_ID} remaining={remaining}"
    else:
        opcode = GUILD_STATUS_REMOVE_OPCODE
        body = build_guild_status_remove_body((NAME_DECORATION_STATUS_ID,))
        note = f"name decoration status remove id={NAME_DECORATION_STATUS_ID}"
    previous_expiry = projection.name_decoration_expires_at
    previously_synced = projection.name_decoration_synced
    try:
        rows = [(server._codec_response(0, opcode, body), note)]
        projection.name_decoration_expires_at = expiry
        projection.name_decoration_synced = True
        if send_active_set:
            body = build_guild_status_active_set_body(projection.active_ids(now_unix=now))
            rows.append((server._codec_response(0, GUILD_STATUS_ACTIVE_SET_OPCODE, body),
                         "name decoration status active-set"))
    except (OSError, RuntimeError, TypeError, ValueError) as exc:
        projection.name_decoration_expires_at = previous_expiry
        projection.name_decoration_synced = previously_synced
        log = getattr(server, "log", None)
        if callable(log):
            log("[NameDecoration] status response deferred: " + type(exc).__name__)
        return ()
    return tuple(rows)
