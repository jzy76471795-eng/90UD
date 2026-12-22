"""Historical achievement access and one-time rewarded replay."""
from __future__ import annotations

import sqlite3


ARCHIVE_TABLE = "character_achievement_refresh_archive"
REFRESH_KEY = "achievement-reopen-20261202"
REWARDED_REFRESH_KEY = "achievement-reopen-with-rewards-20261202"


def is_player_achievement(meta) -> bool:
    # This PVF also marks awakening stages with [achievement].
    return (meta is not None and str(getattr(meta, "grade", "")).strip().lower() == "[achievement]"
            and int(getattr(meta, "jcq", 0) or 0) == 0)


def archived_achievement_flags_in_db(conn, character_id: int) -> dict[int, int]:
    try:
        return dict(conn.execute(
            "SELECT quest_id, previous_flag FROM character_achievement_refresh_archive "
            "WHERE character_id = ?",
            (int(character_id),),
        ))
    except sqlite3.OperationalError as exc:
        if f"no such table: {ARCHIVE_TABLE}" not in str(exc):
            raise
        return {}


def archived_achievement_flags(repo, character_id: int) -> dict[int, int]:
    read = getattr(repo, "read_archived_achievement_flags", None)
    return read(character_id) if callable(read) else {}



def rewarded_achievement_replay_enabled(repo) -> bool:
    with repo.open() as conn:
        try:
            row = conn.execute(
                "SELECT 1 FROM character_achievement_refresh_batches WHERE refresh_key = ?",
                (REWARDED_REFRESH_KEY,),
            ).fetchone()
        except sqlite3.OperationalError as exc:
            if "no such table: character_achievement_refresh_batches" not in str(exc):
                raise
            return False
        return row is not None


def finished_quest_access_rows(repo, character_id: int) -> list[tuple[int, int]]:
    current = repo.list_finished_quests(character_id)
    historical = archived_achievement_flags(repo, character_id)
    if not historical:
        return current
    historical.update(current)
    return sorted(historical.items())


def map_access_achievement_ids(repo, character_id: int) -> set[int]:
    historical = archived_achievement_flags(repo, character_id)
    if not historical:
        return set()
    from game.quest.quest_index import get_quest_index

    index = get_quest_index()
    index.ensure_all_metas_loaded()
    return set(historical).intersection(index.map_unlock_quest_ids)
