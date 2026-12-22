"""Original SAO Crystal Light reinforcement consumable (10007343)."""

from functools import lru_cache
import re
import sqlite3
from time import time_ns

from game.character.item_metadata import resolve_item_metadata
from game.character.upgrade_config import UPGRADE_WEIGHT_SCALE
from pvf import pvf_runtime


CRYSTAL_LIGHT_ITEM_ID = 10007343
GM_PRIVILEGE_ITEM_ID = 10007340
CRYSTAL_LIGHT_PATH = "stackable/cash/chn_20141111_sao_package/crystallight_10007343.stk"
CRYSTAL_LIGHT_BOOST = 10000
_TABLE = "character_sao_crystal_light"
_SCHEMA = """
CREATE TABLE IF NOT EXISTS character_sao_crystal_light (
    character_id INTEGER PRIMARY KEY REFERENCES characters(character_id) ON DELETE CASCADE,
    expires_at_ms INTEGER NOT NULL,
    cooldown_at_ms INTEGER NOT NULL CHECK(cooldown_at_ms >= expires_at_ms)
)
"""


def current_millis():
    return time_ns() // 1_000_000


@lru_cache(maxsize=4)
def _original_definition(path):
    if path.replace("\\", "/").casefold() != CRYSTAL_LIGHT_PATH:
        return False
    text = pvf_runtime.read_text(path)
    required = {
        "stackable type": r"\x60\[expert town potion\]\x60\s+0",
        "usable job": r"\x60\[all\]\x60",
        "minimum level": r"1",
        "cool time": r"60000",
        "stat change duration": r"30000\s+\x60myself\x60",
        "item group name": r"\x60potion\x60",
    }
    for name, expected in required.items():
        sections = re.findall(
            r"(?im)^\s*\[" + name + r"\]\s*((?:[^\r\n]|\r?\n(?!\s*\[))*)",
            text,
        )
        if len(sections) != 1 or not re.fullmatch(expected, sections[0].strip()):
            return False
    return not re.search(r"(?im)^\s*\[(?:action type|action usable place|need material)\]", text)


def activate_crystal_light(repo, account_id, character_id, *, list_type, slot, instance, reserved, now_ms=None):
    if list_type != 0 or slot < 2 or instance <= 0 or reserved != 0:
        return False, "crystal_light_use_body_invalid", {}

    metadata = resolve_item_metadata(CRYSTAL_LIGHT_ITEM_ID)
    try:
        if not metadata.is_stackable or not _original_definition(metadata.source_path or ""):
            return False, "crystal_light_original_definition_missing", {}
    except (KeyError, OSError, RuntimeError, ValueError):
        return False, "crystal_light_original_definition_unavailable", {}

    now = current_millis() if now_ms is None else now_ms
    database_errors = (sqlite3.Error,)
    if getattr(repo, "mysql_backend", None) is not None:
        from pymysql import MySQLError
        database_errors += (MySQLError,)
    try:
        with repo.inventory_transaction_scope() as conn:
            character = conn.execute(
                "SELECT level FROM characters WHERE character_id=? AND account_id=? AND delete_flag=0",
                (character_id, account_id),
            ).fetchone()
            if character is None or character[0] < 1:
                return False, "crystal_light_character_unavailable", {}

            stack = conn.execute(
                "SELECT item_kind, stack_count, instance_value, expire_time, sort_lock_flag, equipment_lock_id "
                "FROM character_items WHERE character_id=? AND list_type=0 AND slot_index=? AND item_template_id=?",
                (character_id, slot, CRYSTAL_LIGHT_ITEM_ID),
            ).fetchone()
            if stack is None or stack[0] != "stackable" or stack[1] <= 0 or stack[2] != instance:
                return False, "crystal_light_stack_mismatch", {}
            if stack[4] or stack[5]:
                return False, "crystal_light_stack_locked", {}
            if any(expiry > 0 and now >= expiry * 1000 for expiry in (stack[3] or 0, metadata.expiration_timestamp)):
                return False, "crystal_light_expired", {}

            if getattr(conn, "dialect", None) != "mysql":
                conn.execute(_SCHEMA)
            cooldown = conn.execute(
                f"SELECT cooldown_at_ms FROM {_TABLE} WHERE character_id=?", (character_id,),
            ).fetchone()
            if cooldown and now < cooldown[0]:
                return False, "crystal_light_cooldown", {}

            ok, note, detail = repo.consume_stackable_at(
                character_id, list_type=0, slot_index=slot, expected_item_id=CRYSTAL_LIGHT_ITEM_ID,
            )
            if not ok:
                return False, note, {}
            expires, reusable = now + 30000, now + 60000
            if cooldown is None:
                conn.execute(
                    f"INSERT INTO {_TABLE} (character_id, expires_at_ms, cooldown_at_ms) VALUES (?,?,?)",
                    (character_id, expires, reusable),
                )
            else:
                conn.execute(
                    f"UPDATE {_TABLE} SET expires_at_ms=?, cooldown_at_ms=? WHERE character_id=?",
                    (expires, reusable, character_id),
                )
            detail.update(crystal_light_expires_at_ms=expires, crystal_light_cooldown_at_ms=reusable)
            return True, "crystal_light_activated", detail
    except database_errors:
        return False, "crystal_light_transaction_failed", {}


def crystal_light_active_bonus(repo, character_id, *, now_ms=None):
    now = current_millis() if now_ms is None else now_ms
    with repo.open() as conn:
        if getattr(conn, "dialect", None) != "mysql" and conn.execute(
            "SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", (_TABLE,),
        ).fetchone() is None:
            return 0
        active = conn.execute(
            f"SELECT 1 FROM {_TABLE} WHERE character_id=? AND expires_at_ms>?", (character_id, now),
        ).fetchone()
    return CRYSTAL_LIGHT_BOOST if active else 0


def apply_crystal_light_multiplier(success_weight, bonus):
    return min(UPGRADE_WEIGHT_SCALE, success_weight * (UPGRADE_WEIGHT_SCALE + bonus) // UPGRADE_WEIGHT_SCALE)
