"""Daily attendance, guild mileage and active content for the native guild panel."""
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from functools import lru_cache
import sqlite3


GAME_ZONE = timezone(timedelta(hours=8))
GAME_DAY_OFFSET = timedelta(hours=6)
ATTENDANCE_MILEAGE = 10
GUILD_BASE_CAPACITY = 300
CONTENT_EXP = 1
CONTENT_MEMBER_CAPACITY = 6
GOLD_DONATION_DAILY_LIMIT = 1_000_000
CONTRIBUTION_RECOMMENDED_CLEAR = 4
CONTRIBUTION_GOLD_DONATION = 3

GUILD_PERMISSION_APPROVE_JOIN = 1 << 2
GUILD_PERMISSION_CHANGE_NOTICE = 1 << 4
GUILD_PERMISSION_CHANGE_INTRODUCTION = 1 << 5
GUILD_PERMISSION_WRITE_BOARD = 1 << 6
GUILD_PERMISSION_PURCHASE_CONTENT = 1 << 8
GUILD_PERMISSION_MEMBER = GUILD_PERMISSION_WRITE_BOARD | GUILD_PERMISSION_PURCHASE_CONTENT
GUILD_PERMISSION_ALL = 0x0001FFFE
GUILD_GRADE_NAME_CAPACITY = 24
MEMBER_ROLE_BY_GRADE = {2: 2, 3: 3, 4: 4, 5: 1}
GUILD_GRADE_BY_ROLE = {0: 1, **{role: grade for grade, role in MEMBER_ROLE_BY_GRADE.items()}}
DEFAULT_GRADE_ROWS = (
    (0, b""),
    (GUILD_PERMISSION_ALL, "会长".encode("cp936")),
    (GUILD_PERMISSION_ALL, "副会长".encode("cp936")),
    (GUILD_PERMISSION_MEMBER, "优秀会员".encode("cp936")),
    (GUILD_PERMISSION_MEMBER, "普通会员".encode("cp936")),
    (GUILD_PERMISSION_MEMBER, "新进会员".encode("cp936")),
)


@dataclass(frozen=True)
class GuildContent:
    catalog_id: int
    kind: int
    value: int
    days: int
    item_id: int
    price: int


@dataclass(frozen=True)
class GuildPanelActivity:
    mark: int = 0
    mileage: int = 0
    attendance: int = 0
    content: tuple[tuple[int, int, int, int], ...] = ()
    grade_rows: tuple[tuple[int, bytes], ...] = DEFAULT_GRADE_ROWS
    recommended_channel: int | None = None


def game_day(now: float) -> str:
    return (datetime.fromtimestamp(now, GAME_ZONE) - GAME_DAY_OFFSET).date().isoformat()


def contribution_month_start(now: float) -> int:
    period = datetime.fromtimestamp(now, GAME_ZONE) - GAME_DAY_OFFSET
    midnight = period.replace(day=1, hour=0, minute=0, second=0, microsecond=0)
    return int((midnight + GAME_DAY_OFFSET).timestamp())


@lru_cache(maxsize=None)
def contribution_rate(tag: str) -> int:
    from pvf.pvf_runtime import read_text

    try:
        text = read_text("etc/(r)guild.etc")
    except (FileNotFoundError, KeyError):
        return 0
    section = text.partition("[guild contribute]")[2].partition("[/guild contribute]")[0]
    values = section.partition(tag)[2].split()
    return int(values[0]) if values and values[0].isdecimal() else 0


@lru_cache(maxsize=1)
def content_catalog() -> dict[int, GuildContent]:
    from pvf.pvf_runtime import read_text

    data = read_text("etc/(r)guild.etc")
    section = data.partition("[guild contents list]")[2].partition("[/guild contents list]")[0]
    fields = section.split()
    catalog = {}
    for position in range(0, len(fields), 9):
        catalog_id, kind, value, days, _, item, _, price = map(int, fields[position:position + 8])
        catalog[catalog_id] = GuildContent(catalog_id, kind, value, days, item, price)
    return catalog


def migrate(conn):
    conn.execute("""CREATE TABLE IF NOT EXISTS guild_introductions (
                 guild_id INTEGER PRIMARY KEY, message BLOB NOT NULL)""")
    conn.execute("""CREATE TABLE IF NOT EXISTS guild_grade_settings (
                 guild_id INTEGER NOT NULL, grade INTEGER NOT NULL, name_bytes BLOB, mask INTEGER,
                 PRIMARY KEY(guild_id, grade))""")
    conn.execute("""CREATE TABLE IF NOT EXISTS guild_daily_attendance (
                 guild_id INTEGER NOT NULL, character_id INTEGER NOT NULL, game_day TEXT NOT NULL,
                 attended_at INTEGER NOT NULL, PRIMARY KEY(guild_id, character_id, game_day))""")
    conn.execute("""CREATE INDEX IF NOT EXISTS guild_daily_attendance_day
                 ON guild_daily_attendance(guild_id, game_day)""")
    conn.execute("""CREATE TABLE IF NOT EXISTS guild_mileage_entries (
                 entry_id INTEGER PRIMARY KEY, guild_id INTEGER NOT NULL, character_id INTEGER NOT NULL,
                 entry_key TEXT NOT NULL, points INTEGER NOT NULL, created_at INTEGER NOT NULL,
                 UNIQUE(guild_id, character_id, entry_key))""")
    conn.execute("""CREATE TABLE IF NOT EXISTS guild_content_entitlements (
                 guild_id INTEGER NOT NULL, kind INTEGER NOT NULL, catalog_id INTEGER NOT NULL,
                 expires_at INTEGER, PRIMARY KEY(guild_id, kind))""")
    conn.execute("""CREATE TABLE IF NOT EXISTS guild_recommended_channels (
                 guild_id INTEGER PRIMARY KEY, channel_id INTEGER NOT NULL CHECK(channel_id BETWEEN 1 AND 254))""")
    conn.execute("""CREATE TABLE IF NOT EXISTS guild_marks (
                 guild_id INTEGER PRIMARY KEY, mark_index INTEGER NOT NULL)""")
    conn.execute("""CREATE TABLE IF NOT EXISTS guild_last_gold_donation (
                 character_id INTEGER PRIMARY KEY REFERENCES characters(character_id) ON DELETE CASCADE,
                 game_day TEXT NOT NULL)""")


def add_mileage(conn, guild_id: int, character_id: int, entry_key: str, points: int, now: float):
    sql = """INSERT INTO guild_mileage_entries(guild_id, character_id, entry_key, points, created_at)
             VALUES(?,?,?,?,?)"""
    if isinstance(conn, sqlite3.Connection):
        sql += " ON CONFLICT(guild_id, character_id, entry_key) DO NOTHING"
    else:
        sql += " ON DUPLICATE KEY UPDATE entry_key=guild_mileage_entries.entry_key"
    conn.execute(sql, (guild_id, character_id, entry_key, points, int(now)))


def mileage(conn, guild_id: int) -> int:
    row = conn.execute("SELECT COALESCE(SUM(points),0) FROM guild_mileage_entries WHERE guild_id=?",
                       (guild_id,)).fetchone()
    return row[0]


def active_contents(conn, guild_id: int, now: float):
    return tuple(conn.execute("""SELECT kind, catalog_id, expires_at FROM guild_content_entitlements
                              WHERE guild_id=? AND (expires_at IS NULL OR expires_at>?) ORDER BY kind""",
                              (guild_id, int(now))))


def member_capacity(contents) -> int:
    catalog_id = next((row[1] for row in contents if row[0] == CONTENT_MEMBER_CAPACITY), None)
    return content_catalog()[catalog_id].value if catalog_id is not None else GUILD_BASE_CAPACITY


def stage3_guild_grade_for_member_role(member_role: int) -> int:
    return GUILD_GRADE_BY_ROLE.get(member_role, 5)


def guild_grade_rows(conn, guild_id: int) -> tuple[tuple[int, bytes], ...]:
    rows = list(DEFAULT_GRADE_ROWS)
    for grade, name, mask in conn.execute(
        "SELECT grade, name_bytes, mask FROM guild_grade_settings WHERE guild_id=?", (guild_id,),
    ):
        default_mask, default_name = rows[grade]
        rows[grade] = (default_mask if mask is None else mask, default_name if name is None else name)
    return tuple(rows)


def clear_guild(conn, guild_id: int):
    for table in ('guild_daily_attendance', 'guild_mileage_entries', 'guild_content_entitlements',
                  'guild_marks', 'guild_grade_settings', 'guild_introductions', 'guild_recommended_channels'):
        conn.execute(f"DELETE FROM {table} WHERE guild_id=?", (guild_id,))
