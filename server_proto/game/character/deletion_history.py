"""Keep financial history addressable after a character has been physically deleted."""
import re
import sqlite3
from contextlib import closing

HISTORY_TABLES = {
    "gmkit_mails": ("character_id",),
    "gmkit_redemptions": ("character_id",),
    "character_auction_listings": ("seller_id", "bidder_id"),
}


class UnsettledCharacterAssets(ValueError):
    pass


def migrate_history(db_path):
    # Only a dedicated connection may suspend FK enforcement during SQLite's
    # create/copy/swap migration. All writes are serialized and checked at commit.
    with closing(sqlite3.connect(db_path, timeout=15)) as conn:
        def legacy_tables():
            return [name for name in HISTORY_TABLES if any(
                row[2] == "characters" for row in conn.execute(f'PRAGMA foreign_key_list("{name}")')
            )]

        if not legacy_tables():
            return
        conn.execute("PRAGMA foreign_keys=OFF")
        with conn:
            conn.execute("BEGIN IMMEDIATE")
            for name in legacy_tables():
                schema, = conn.execute("SELECT sql FROM sqlite_master WHERE type='table' AND name=?", (name,)).fetchone()
                old_sequence = conn.execute("SELECT seq FROM sqlite_sequence WHERE name=?", (name,)).fetchone()
                objects = conn.execute("SELECT sql FROM sqlite_master WHERE tbl_name=? AND type IN ('index','trigger') AND sql IS NOT NULL", (name,)).fetchall()
                rewritten, count = re.subn(r'\bREFERENCES\s+characters\s*\(\s*character_id\s*\)', 'REFERENCES character_history_ids(character_id)', schema, flags=re.I)
                if count != len(HISTORY_TABLES[name]):
                    raise ValueError(f"Unexpected historical references on {name}")
                temp = "migration_" + name
                rewritten, count = re.subn(r'(?i)^(CREATE TABLE\s+)"?'+name+r'"?(?=\s*\()', lambda m:m[1]+temp, rewritten)
                if count != 1:
                    raise ValueError(f"Unexpected table definition for {name}")
                conn.execute(rewritten)
                conn.execute(f'INSERT INTO {temp} SELECT * FROM {name}')
                conn.execute(f'DROP TABLE {name}')
                conn.execute(f'ALTER TABLE {temp} RENAME TO {name}')
                if old_sequence:
                    conn.execute("UPDATE sqlite_sequence SET seq=max(seq,?) WHERE name=?", (old_sequence[0],name))
                for sql, in objects:
                    conn.execute(sql)
                # Keep original live-recipient validation on new mail, listings and CDKs.
                for col in HISTORY_TABLES[name]:
                    for event, suffix in [('INSERT','insert'),('UPDATE OF '+col,'update')]:
                        conn.execute(f'''CREATE TRIGGER live_{name}_{col}_{suffix} BEFORE {event} ON {name}
                            WHEN NEW.{col} IS NOT NULL AND NOT EXISTS
                            (SELECT 1 FROM characters WHERE character_id=NEW.{col} AND delete_flag=0)
                            BEGIN SELECT RAISE(ABORT, 'recipient character is unavailable'); END''')
            if conn.execute('PRAGMA foreign_key_check').fetchone() is not None:
                raise sqlite3.IntegrityError("Historical owner migration did not preserve foreign keys")


def check_assets(conn, cid):
    from game.mail_store import has_attachment
    from game.native_mailbox import pending_assets

    if getattr(conn, "dialect", None) == "mysql":
        table_query = (
            "SELECT TABLE_NAME FROM information_schema.TABLES "
            "WHERE TABLE_SCHEMA=DATABASE() AND TABLE_TYPE='BASE TABLE' AND TABLE_NAME IN "
        )
    else:
        table_query = "SELECT name FROM sqlite_master WHERE type='table' AND name IN "
    tables = {row[0] for row in conn.execute(
        table_query +
        "('gmkit_mails','gmkit_player_mails','gmkit_mail_items','character_auction_listings','character_rename_pending')"
    )}
    if "character_auction_listings" in tables and conn.execute(
        "SELECT 1 FROM character_auction_listings WHERE state='active' AND (seller_id=? OR bidder_id=?) LIMIT 1",
        (cid,cid),
    ).fetchone():
        raise UnsettledCharacterAssets("请先结算拍卖行的挂单或竞拍，再删除角色。")
    if "gmkit_mails" in tables:
        for mail in conn.execute("SELECT * FROM gmkit_mails WHERE character_id=? AND status='pending'", (cid,)):
            player = None
            if "gmkit_player_mails" in tables:
                player = conn.execute("SELECT gold_claimed FROM gmkit_player_mails WHERE mail_id=?", (mail["id"],)).fetchone()
            if "gmkit_mail_items" in tables:
                pending = pending_assets(conn, mail, player)
            else:
                pending = has_attachment(mail) or (mail["gold"] and not (player and player["gold_claimed"]))
            if pending:
                raise UnsettledCharacterAssets("请先领取邮件里的道具和金币，再删除角色。")
    if "character_rename_pending" in tables:
        conn.execute("DELETE FROM character_rename_pending WHERE character_id=?", (cid,))
