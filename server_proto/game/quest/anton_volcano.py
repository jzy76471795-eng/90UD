"""Raid-wide completion credit for the active Anton nerve-cell daily quest."""
QUEST_ID = 10019
RAID_DUNGEON_ID = 219
HIDE_ID = 10157840
CELL_ID = 10157918


class MissingQuestReward(RuntimeError):
    """Roll back a completion when the normal reward could not be delivered."""


def record_raid_clear(repo, members):
    """Credit active quest instances for the admitted roster at final settlement."""
    changed_inventory = []
    with repo.inventory_transaction_scope() as conn:
        mysql = getattr(conn, "dialect", None) == "mysql"
        if not mysql:
            conn.execute("""CREATE TABLE IF NOT EXISTS anton_volcano_quest_credit (
                character_id INTEGER PRIMARY KEY, accepted_at INTEGER NOT NULL
            )""")
            conn.execute("""CREATE TRIGGER IF NOT EXISTS clear_anton_credit_on_quest_removal
                AFTER DELETE ON character_active_quests WHEN OLD.quest_id = 10019
                BEGIN DELETE FROM anton_volcano_quest_credit WHERE character_id = OLD.character_id; END""")
        conflict = (
            "ON DUPLICATE KEY UPDATE accepted_at=a.accepted_at" if mysql else
            "ON CONFLICT(character_id) DO UPDATE SET accepted_at=excluded.accepted_at"
        )
        for character_id, account_id in members:
            added = conn.execute("""INSERT INTO anton_volcano_quest_credit (character_id, accepted_at)
                SELECT a.character_id, a.accepted_at FROM character_active_quests a
                JOIN characters c ON c.character_id = a.character_id
                LEFT JOIN anton_volcano_quest_credit existing ON existing.character_id = a.character_id
                WHERE a.character_id = ? AND a.quest_id = ? AND c.account_id = ? AND c.delete_flag=0
                  AND (existing.character_id IS NULL OR existing.accepted_at <> a.accepted_at)
                """ + conflict,
                (character_id, QUEST_ID, account_id))
            if not added.rowcount:
                continue
            owned = repo.count_inventory_items_by_template(
                character_id, list_type=0, item_ids=(HIDE_ID,)).get(HIDE_ID, 0)
            if owned < 3:
                granted, mailed, _note = repo.grant_quest_items(
                    character_id, ((HIDE_ID, 3 - owned),), quest_id=QUEST_ID,
                    reason='anton_raid_quest_completion')
                if granted or mailed:
                    changed_inventory.append((character_id, account_id))
    return changed_inventory


def has_quest_clear(repo, character_id):
    with repo.open() as conn:
        if getattr(conn, "dialect", None) != "mysql" and not conn.execute(
            "SELECT 1 FROM sqlite_master WHERE type='table' AND name='anton_volcano_quest_credit'"
        ).fetchone():
            return False
        return conn.execute("""SELECT 1 FROM anton_volcano_quest_credit c
            JOIN character_active_quests a ON a.character_id=c.character_id AND a.accepted_at=c.accepted_at
            WHERE c.character_id=? AND a.quest_id=?""", (character_id, QUEST_ID)).fetchone() is not None
