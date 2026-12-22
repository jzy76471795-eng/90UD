"""Adventure Group purchase quotas. Beijing game days start at 06:00."""
from contextlib import closing
from datetime import datetime, timedelta, timezone
import sqlite3
import time

GAME_ZONE = timezone(timedelta(hours=8))


def monday(now):
    game_day = (datetime.fromtimestamp(now, GAME_ZONE) - timedelta(hours=6)).date()
    return game_day - timedelta(days=game_day.weekday())


def migrate(db_path, now=None):
    # A single transaction makes the table itself the migration marker.
    exists = "SELECT 1 FROM sqlite_master WHERE type='table' AND name='account_adventure_weekly_purchases'"
    with closing(sqlite3.connect(db_path, timeout=30)) as conn, conn:
        if conn.execute(exists).fetchone():
            return
        conn.execute("PRAGMA foreign_keys=ON")
        conn.execute("BEGIN IMMEDIATE")
        if conn.execute(exists).fetchone():
            return
        now = time.time() if now is None else now
        week = monday(now)
        start = datetime(week.year, week.month, week.day, 6, tzinfo=GAME_ZONE)
        server_now = datetime.fromtimestamp(now, GAME_ZONE)
        game_day = (server_now - timedelta(hours=6)).date()
        conn.execute("""CREATE TABLE account_adventure_weekly_purchases (
            account_id INTEGER NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
            catalog TEXT NOT NULL CHECK (catalog IN ('native','cn2018')),
            week_start TEXT NOT NULL,
            product_id INTEGER NOT NULL,
            purchase_count INTEGER NOT NULL CHECK (purchase_count >= 0),
            PRIMARY KEY(account_id, catalog, week_start, product_id))""")
        # Old native totals have only a last-purchase time. CN totals have no
        # time at all. Preserve outstanding old limits for the opening week.
        conn.execute("""INSERT INTO account_adventure_weekly_purchases
            SELECT account_id, 'native', ?, content_id, SUM(purchase_count)
              FROM account_adventure_shop_purchases
             WHERE purchase_count>0 AND updated_at>=datetime(?,'unixepoch')
               AND updated_at<=datetime(?,'unixepoch')
             GROUP BY account_id, content_id""",
            (week.isoformat(), int(start.timestamp()), int(now)))
        conn.execute("""INSERT INTO account_adventure_weekly_purchases
            SELECT account_id, 'cn2018', ?, item_id, quantity
              FROM account_cn2018_shop_purchases WHERE period_yyyymm=? AND quantity>0""",
            (week.isoformat(),game_day.year * 100 + game_day.month))


def counts(conn, account, catalog, now):
    return dict(conn.execute("""SELECT product_id, purchase_count
        FROM account_adventure_weekly_purchases WHERE account_id=? AND catalog=? AND week_start=?
        ORDER BY product_id""", (account, catalog, monday(now).isoformat())))


def record(conn, account, catalog, product, quantity, now):
    insert = """INSERT INTO account_adventure_weekly_purchases
        (account_id,catalog,week_start,product_id,purchase_count) VALUES (?,?,?,?,?)"""
    parameters = (account, catalog, monday(now).isoformat(), product, quantity)
    if getattr(conn, "dialect", None) == "mysql":
        conn.execute(insert + " ON DUPLICATE KEY UPDATE purchase_count=?", (*parameters, quantity))
    else:
        conn.execute(insert + """ ON CONFLICT(account_id,catalog,week_start,product_id)
            DO UPDATE SET purchase_count=excluded.purchase_count""", parameters)
