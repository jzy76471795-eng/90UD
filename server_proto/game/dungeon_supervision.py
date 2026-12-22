"""Server-owned dungeon records and player reports for the supervision window."""
from __future__ import annotations

from base64 import urlsafe_b64decode
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from functools import lru_cache
import logging
import os
import re
import sqlite3
import time

FEE = 1_000_000
MAX_REASON_LENGTH = 60
PAGE = 100
HISTORY_DAYS = 30
QUERY_DAYS = 7
DAY_SECONDS = 86400
CHINA_OFFSET = 8 * 3600
ACTIONS = frozenset(("supervision-status", "supervision-query", "supervision-mine",
                     "supervision-submit", "supervision-balance"))
CHINA = timezone(timedelta(hours=8))
DIFFICULTIES = ("普通", "冒险", "勇士", "王者", "地狱")
LOG = logging.getLogger(__name__)

SCHEMA = (
    """CREATE TABLE IF NOT EXISTS supervision_dungeon_runs(
        id INTEGER PRIMARY KEY, character_id INTEGER NOT NULL, account_id INTEGER NOT NULL,
        character_name TEXT NOT NULL, dungeon_id INTEGER NOT NULL, dungeon_name TEXT NOT NULL,
        difficulty INTEGER NOT NULL, cleared INTEGER NOT NULL CHECK(cleared IN (0,1)),
        rooms INTEGER NOT NULL, duration_ms INTEGER NOT NULL, ended_at INTEGER NOT NULL,
        run_key TEXT NOT NULL, exit_verified INTEGER NOT NULL DEFAULT 0 CHECK(exit_verified IN (0,1)),
        UNIQUE(character_id,run_key))""",
    """CREATE INDEX IF NOT EXISTS supervision_runs_ended
        ON supervision_dungeon_runs(ended_at DESC,id DESC)""",
    """CREATE INDEX IF NOT EXISTS supervision_runs_character
        ON supervision_dungeon_runs(character_id,id DESC)""",
    """CREATE INDEX IF NOT EXISTS supervision_runs_dungeon
        ON supervision_dungeon_runs(dungeon_id,id DESC)""",
    """CREATE TABLE IF NOT EXISTS supervision_player_reports(
        id INTEGER PRIMARY KEY, run_id INTEGER NOT NULL REFERENCES supervision_dungeon_runs(id),
        reporter_account INTEGER NOT NULL, reporter_character INTEGER NOT NULL,
        created_at INTEGER NOT NULL, fee INTEGER NOT NULL,
        status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','rejected','rewarded')),
        reviewed_at INTEGER, reviewer TEXT, reward_gold INTEGER,
        reason TEXT NOT NULL DEFAULT '',
        UNIQUE(reporter_account,run_id))""",
    """CREATE INDEX IF NOT EXISTS supervision_reports_account
        ON supervision_player_reports(reporter_account,id DESC)""",
)


class ReportError(ValueError):
    pass


@dataclass(frozen=True)
class Run:
    character_id: int
    start: float
    dungeon_id: int
    difficulty: int
    rooms: int
    connection: str
    cleared: bool


def enabled():
    return os.getenv("USDOF_GAME_SUPERVISION", "1").strip() == "1"


def migrate(repo):
    with repo.inventory_transaction_scope() as db:
        for statement in SCHEMA:
            db.execute(statement)
        columns = {row[1] for row in db.execute("PRAGMA table_info(supervision_dungeon_runs)")}
        if "exit_verified" not in columns:
            db.execute("ALTER TABLE supervision_dungeon_runs ADD COLUMN exit_verified "
                       "INTEGER NOT NULL DEFAULT 0 CHECK(exit_verified IN (0,1))")
        report_columns = {row[1] for row in db.execute("PRAGMA table_info(supervision_player_reports)")}
        if "reason" not in report_columns:
            db.execute("ALTER TABLE supervision_player_reports ADD COLUMN reason TEXT NOT NULL DEFAULT ''")


def china_day(now=None):
    return (int(time.time() if now is None else now) + CHINA_OFFSET) // DAY_SECONDS


def date_range(start, end, today=None):
    if today is None:
        today = china_day()
    if not today - HISTORY_DAYS + 1 <= start <= end <= today:
        raise ReportError("请选择近 30 天内的有效开始和结束日期")
    if end - start >= QUERY_DAYS:
        raise ReportError("查询时间区间最多 7 天")
    return start * DAY_SECONDS - CHINA_OFFSET, (end + 1) * DAY_SECONDS - CHINA_OFFSET


def _report_reason(value):
    value = value.strip()
    if not value or len(value) > MAX_REASON_LENGTH or not value.isprintable():
        raise ReportError("请填写有效举报原因，最多 60 字")
    return value


def parse_target(action, raw):
    if not isinstance(raw, str) or len(raw) > 400:
        raise ReportError("查询参数无效")
    if action == "supervision-status":
        if raw:
            raise ReportError("查询参数无效")
        return ()
    if action == "supervision-balance" and raw == "wallet":
        return ()
    if action == "supervision-mine":
        if re.fullmatch(r"[0-9]{1,4}", raw):
            return (int(raw),)
        match = re.fullmatch(r"([0-9]{1,4})/([0-9]{1,8})/([0-9]{1,8})", raw)
        if match:
            page, start, end = map(int, match.groups())
            date_range(start, end)
            return page, start, end
    if action == "supervision-submit":
        match = re.fullmatch(r"([1-9][0-9]{0,18})/([a-zA-Z0-9_-]{1,320})", raw)
        if not match:
            raise ReportError("请填写举报原因后再提交")
        run_id, encoded = match.groups()
        try:
            reason = urlsafe_b64decode(encoded + "=" * (-len(encoded) % 4)).decode("utf-8")
        except (ValueError, UnicodeError):
            raise ReportError("举报原因格式无效") from None
        if int(run_id) <= 0x7FFFFFFFFFFFFFFF:
            return int(run_id), _report_reason(reason)
    if action == "supervision-query":
        match = re.fullmatch(r"([01])/([0-9]{1,4})/([0-9]{1,8})/([0-9]{1,8})/([a-zA-Z0-9_-]{0,172})", raw)
        if match:
            kind, page, start, end, value = match.groups()
            start, end = int(start), int(end)
            date_range(start, end)
            try:
                term = urlsafe_b64decode(value + "=" * (-len(value) % 4)).decode("utf-8").strip()
            except (ValueError, UnicodeError):
                raise ReportError("请输入有效的查询文字") from None
            if len(term) <= 32 and all(ch.isprintable() for ch in term):
                return int(kind), int(page), term, start, end
    raise ReportError("查询参数无效")


def snapshot(session):
    if not enabled() or session is None or not getattr(session, "in_dungeon_run", False):
        return None
    # The ordinary dungeon transitions provide the room-set and timer used here.
    # Raid instances keep their existing separate authority and receipts.
    if getattr(session, "selected_channel_id", None) in (23, 32):
        return None
    dungeon_id = getattr(session, "selected_dungeon_id", None) or getattr(session, "cur_dungeon_id", None)
    cid = getattr(session, "selected_character_id", None)
    start = getattr(session, "dungeon_run_started_monotonic", None)
    if not cid or not dungeon_id or not isinstance(start, (int, float)) or start <= 0:
        return None
    difficulty = getattr(session, "selected_difficulty", None)
    if difficulty is None:
        difficulty = getattr(session, "cur_dungeon_difficulty", 0)
    rooms = len(getattr(session, "dungeon_cleared_cells", ()) or ())
    # Phase one is set by server room/boss logic. A phase-two settlement only
    # proves a clear when that same run had a valid, frozen clear timer.
    phase = int(getattr(session, "dungeon_clear_phase", 0) or 0)
    play_time = int(getattr(session, "dungeon_run_play_time_ms", 0) or 0)
    cleared = phase == 1 or (phase >= 2 and play_time > 0)
    return Run(int(cid), float(start), int(dungeon_id), int(difficulty or 0), rooms,
               str(getattr(session, "login_session_id", "") or ""), cleared)


def record_exit(game, run, session):
    if (getattr(session, "in_dungeon_run", False)
            and getattr(session, "dungeon_run_started_monotonic", None) == run.start):
        return
    save_run(game, run, run.cleared, time.monotonic(), int(time.time()))


@lru_cache(maxsize=2048)
def dungeon_display_name(dungeon):
    from game.quest.quest_index import get_quest_index

    index = get_quest_index()
    path = index.dungeon_paths.get(dungeon)
    if path:
        if not path.startswith("dungeon/"):
            path = "dungeon/" + path
        from pvf.pvf_runtime import read_text
        raw = read_text(path)
        if raw:
            match = re.search(r"(?im)^\s*\[name\]\s*\r?\n\s*\x60([^\x60\r\n]+)\x60", raw)
            if match:
                return " ".join(match.group(1).split())[:80]
    return f"副本 {dungeon}"


def save_run(game, run, cleared, left_monotonic, left_at):
    if run is None:
        return
    errors = (OSError, sqlite3.Error, ValueError)
    try:
        elapsed_ms = min(0xFFFFFFFF, max(1, int((left_monotonic - run.start) * 1000)))
        try:
            name = dungeon_display_name(run.dungeon_id)
        except (ImportError, LookupError, OSError, RuntimeError, ValueError):
            name = f"副本 {run.dungeon_id}"
        repo = game._repo()
        if getattr(repo, "mysql_backend", None) is not None:
            from mysql_backend import MySQLWriteGateUnavailable
            from pymysql import MySQLError

            errors += (MySQLError, MySQLWriteGateUnavailable)
        with repo.inventory_transaction_scope() as db:
            # The internal key only deduplicates the connection's authoritative run.
            key = f"{run.connection}:{run.start.hex()}"
            mysql = getattr(db, "dialect", None) == "mysql"
            insert = "INSERT" if mysql else "INSERT OR IGNORE"
            deduplicate = "ON DUPLICATE KEY UPDATE id=supervision_dungeon_runs.id" if mysql else ""
            db.execute(f"""
                {insert} INTO supervision_dungeon_runs(
                    character_id,account_id,character_name,dungeon_id,dungeon_name,
                    difficulty,cleared,rooms,duration_ms,ended_at,run_key,exit_verified)
                SELECT character_id,account_id,name,?,?,?,?,?,?,?,?,1
                FROM characters WHERE character_id=? AND delete_flag=0
                {deduplicate}
            """, (run.dungeon_id, name, run.difficulty, int(cleared), run.rooms, elapsed_ms,
                  left_at, key, run.character_id))
    except errors as err:
        # Losing an observation does not undo an already settled game transaction.
        LOG.warning("dungeon supervision write failed (%s)", type(err).__name__)


def _identity(db, cid):
    row = db.execute(
        "SELECT account_id,name FROM characters WHERE character_id=? AND delete_flag=0",
        (cid,),
    ).fetchone()
    if row is None:
        raise ReportError("请先进入当前角色")
    return int(row[0]), str(row[1])


def _format_row(row, mine):
    rid, cid, name, dungeon, diff, cleared, rooms, duration, ended, status, report_at, reward, verified = row
    difficulty = DIFFICULTIES[diff] if 0 <= diff < len(DIFFICULTIES) else str(diff)
    return {
        "id": rid, "character_id": cid, "name": str(name)[:32], "power": None,
        "dungeon": str(dungeon)[:80], "difficulty": difficulty, "cleared": bool(cleared),
        "rooms": rooms, "duration_ms": duration if verified else 0, "exit_verified": bool(verified),
        "run_time": datetime.fromtimestamp(ended, CHINA).strftime("%m-%d %H:%M"),
        "report_time": datetime.fromtimestamp(report_at, CHINA).strftime("%m-%d %H:%M") if mine else "",
        "status": status or "", "reward_gold": reward or 0,
    }


def _list(db, aid, mode, page, term, bounds):
    mine = mode == "mine"
    if mine:
        joined = """ FROM supervision_player_reports r JOIN supervision_dungeon_runs d ON d.id=r.run_id """
        where = ["r.reporter_account=?"]
        stamp = "r.created_at"
        order = "r.created_at DESC,r.id DESC"
    else:
        joined = """ FROM supervision_dungeon_runs d LEFT JOIN supervision_player_reports r
            ON r.run_id=d.id AND r.reporter_account=? """
        where = []
        stamp = "d.ended_at"
        order = "d.ended_at DESC,d.id DESC"
    params = [aid]
    if bounds is not None:
        where.extend((f"{stamp}>=?", f"{stamp}<?"))
        params.extend(bounds)
    if not mine and term:
        numeric = term.isascii() and term.isdecimal() and int(term) <= 0xFFFFFFFF
        if mode == "character":
            if numeric:
                where.append("(d.character_id=? OR d.character_name=?)")
                params.extend((int(term), term))
            else:
                where.append("d.character_name=? COLLATE NOCASE")
                params.append(term)
        elif numeric:
            where.append("(d.dungeon_id=? OR instr(d.dungeon_name,?)>0)")
            params.extend((int(term), term))
        else:
            where.append("instr(lower(d.dungeon_name),lower(?))>0")
            params.append(term)
    joined += " WHERE " + " AND ".join(where)
    total = db.execute("SELECT count(*)" + joined, params).fetchone()[0]
    pages = max(1, (total + PAGE - 1) // PAGE)
    page = min(page, pages - 1)
    rows = db.execute("""SELECT d.id,d.character_id,d.character_name,d.dungeon_name,
        d.difficulty,d.cleared,d.rooms,d.duration_ms,d.ended_at,
        CASE WHEN NOT ? AND d.account_id=? THEN 'self'
             WHEN NOT ? AND r.id IS NULL AND EXISTS(
                 SELECT 1 FROM supervision_player_reports other JOIN supervision_dungeon_runs target
                 ON target.id=other.run_id WHERE other.reporter_account=? AND target.character_id=d.character_id
             ) THEN 'duplicate' ELSE r.status END,r.created_at,r.reward_gold,d.exit_verified"""
        + joined + f" ORDER BY {order} LIMIT ? OFFSET ?", (mine, aid, mine, aid, *params, PAGE, PAGE * page)).fetchall()
    return {"rows": [_format_row(row, mine) for row in rows], "page": page, "pages": pages, "total": total}


def execute(repo, cid, action, arguments):
    if action == "supervision-submit":
        with repo.inventory_transaction_scope() as db:
            aid, name = _identity(db, cid)
            run_id, reason = arguments
            reason = _report_reason(reason)
            run = db.execute("SELECT account_id,ended_at,character_id FROM supervision_dungeon_runs WHERE id=?", (run_id,)).fetchone()
            if not run or run[1] < int(time.time()) - 86400 * HISTORY_DAYS:
                raise ReportError("这条记录已无法举报，请重新查询")
            if int(run[0]) == aid:
                raise ReportError("不能举报同账号角色")
            found = db.execute(
                """SELECT p.id FROM supervision_player_reports p JOIN supervision_dungeon_runs d
                ON d.id=p.run_id WHERE p.reporter_account=? AND d.character_id=? ORDER BY p.id DESC LIMIT 1""",
                (aid, int(run[2])),
            ).fetchone()
            if found:
                report_id, = found
                _, _, wallet = repo.get_account_wallet(cid)
                return {"character_id": cid, "character": name, "gold": int(wallet["gold"]),
                        "report_id": report_id, "already": True}
            ok, _, gold = repo.spend_wallet_gold(cid, FEE)
            if not ok:
                raise ReportError("当前角色金币不足，举报需要 100 万金币")
            cursor = db.execute(
                """INSERT INTO supervision_player_reports(run_id,reporter_account,reporter_character,
                created_at,fee,reason) VALUES(?,?,?,?,?,?)""", (run_id, aid, cid, int(time.time()), FEE, reason),
            )
            return {"character_id": cid, "character": name, "gold": gold,
                    "report_id": cursor.lastrowid, "already": False}
    ok, _, wallet = repo.get_account_wallet(cid)
    if not ok:
        raise ReportError("当前角色钱包暂不可用")
    with repo.open() as db:
        if not db.in_transaction:
            db.execute("BEGIN")
        aid, name = _identity(db, cid)
        if action == "supervision-balance":
            return {"character_id": cid, "character": name, "gold": int(wallet["gold"])}
        today = china_day()
        if action == "supervision-mine":
            page, *days = arguments
            mode, term = "mine", ""
            bounds = date_range(*days, today) if days else None
        elif action == "supervision-query":
            kind, page, term, start, end = arguments
            mode = "character" if kind else "dungeon"
            bounds = date_range(start, end, today)
        else:
            mode, page, term = "dungeon", 0, ""
            bounds = date_range(today - QUERY_DAYS + 1, today, today)
        data = _list(db, aid, mode, page, term, bounds)
    return dict(data, character_id=cid, character=name, gold=int(wallet["gold"]), today=today)


def review(repo, report_id, reviewer, approval, reward_gold=0):
    """Apply one staff decision and any gold reward in the report transaction."""
    if not reviewer or len(reviewer) > 60 or (approval and reward_gold <= 0) or (not approval and reward_gold):
        raise ReportError("请输入复核人和有效奖励金额")
    with repo.inventory_transaction_scope() as db:
        row = db.execute(
            "SELECT reporter_character,status FROM supervision_player_reports WHERE id=?", (report_id,),
        ).fetchone()
        if not row:
            raise ReportError("举报记录不存在")
        if row[1] != "pending":
            return str(row[1])
        status = "rewarded" if approval else "rejected"
        if approval:
            ok, _, _ = repo.grant_wallet_gold(int(row[0]), reward_gold)
            if not ok:
                raise ReportError("奖励发放未完成，举报仍待复核")
        db.execute("""UPDATE supervision_player_reports SET status=?,reviewed_at=?,reviewer=?,reward_gold=?
                      WHERE id=?""", (status, int(time.time()), reviewer, reward_gold, report_id))
        return status
