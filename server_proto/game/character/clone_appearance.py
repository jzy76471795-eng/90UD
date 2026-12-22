"""Keep a clone appearance only while its character still owns the source."""
from __future__ import annotations

import json

_KEY = "clone_appearance_template_id"


def _attributes(extra):
    if isinstance(extra, dict):
        return dict(extra)
    try:
        data = json.loads(extra or "{}")
    except (ValueError, TypeError):
        return {}
    return data if isinstance(data, dict) else {}


def saved_appearance(extra):
    try:
        value = int(_attributes(extra).get(_KEY, 0))
    except (ValueError, TypeError):
        return 0
    return value if 0 < value <= 0xFFFFFFFF else 0


def preserve_appearance(extra, appearance):
    data = _attributes(extra)
    if appearance:
        data[_KEY] = int(appearance) & 0xFFFFFFFF
    elif _KEY in data:
        del data[_KEY]
    else:
        return extra
    return json.dumps(data, ensure_ascii=False, separators=(",", ":"), sort_keys=True)


def owned_appearance_sql(character: str, appearance: str) -> str:
    """The caller supplies fixed SQL column expressions, never player input."""
    return f"""(
        EXISTS (
            SELECT 1 FROM character_items AS avatar_item
            WHERE avatar_item.character_id = {character} AND avatar_item.item_template_id = {appearance}
              AND avatar_item.list_type IN (1, 2, 33)
              AND (avatar_item.expire_time = 0 OR avatar_item.expire_time > ?)
        ) OR EXISTS (
            SELECT 1 FROM character_equipped_entries AS worn_avatar
            WHERE worn_avatar.character_id = {character} AND worn_avatar.item_id = {appearance}
              AND (worn_avatar.expire_time = 0 OR worn_avatar.expire_time > ?)
        )
    )"""


def appearance_is_owned(conn, character_id, appearance, now):
    if not appearance:
        return False
    predicate = owned_appearance_sql("candidate.character_id", "candidate.item_id")
    row = conn.execute(
        f"SELECT {predicate} FROM (SELECT ? AS character_id, ? AS item_id) candidate",
        (now, now, character_id, appearance),
    ).fetchone()
    return bool(row[0])


def clear_disassembled_appearance(conn, character_id: int, appearance: int, now: int) -> bool:
    """Remove clone links in the same transaction that consumed the last source."""
    if appearance_is_owned(conn, character_id, appearance, now):
        return False

    worn = conn.execute(
        "SELECT slot, extra_json FROM character_equipped_entries "
        "WHERE character_id = ? AND clear_avatar_id = ?",
        (character_id, appearance),
    ).fetchall()
    for slot, extra in worn:
        conn.execute(
            "UPDATE character_equipped_entries SET clear_avatar_id = 0, extra_json = ? "
            "WHERE character_id = ? AND slot = ?",
            (preserve_appearance(extra, 0), character_id, slot),
        )

    stored = conn.execute(
        "SELECT item_uid, extra_json FROM character_items WHERE character_id = ? "
        "AND list_type IN (1, 2, 33) AND extra_json LIKE ?",
        (character_id, f"%{_KEY}%"),
    ).fetchall()
    for item_uid, extra in stored:
        if saved_appearance(extra) == appearance:
            conn.execute(
                "UPDATE character_items SET extra_json = ? WHERE item_uid = ?",
                (preserve_appearance(extra, 0), item_uid),
            )
    return bool(worn)
