"""Persistent guild-name ownership for the local simulation server."""
from __future__ import annotations

from calendar import timegm
import sqlite3
import threading
import unicodedata
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from time import time
from typing import Iterator, Optional, Union
from uuid import uuid4

from database_backend import open_player_database

from game.guild import activity


class _ApplicationStateChanged(RuntimeError):
    """Abort the membership insert when the pending application was not updated."""


@dataclass(frozen=True)
class GuildRecord:
    guild_id: int
    display_name: str
    normalized_name: str
    leader_character_id: Optional[int]


@dataclass(frozen=True)
class GuildMemberRecord:
    """One durable guild membership projected with its live character fields."""

    guild_id: int
    character_id: int
    name_bytes: bytes
    job: int
    grow_type: int
    level: int
    member_role: int
    last_active_at: int | None = None


@dataclass(frozen=True)
class GuildMemberList:
    """Guild identity and the member rows needed by the Stage3 guild UI."""

    guild: GuildRecord
    members: tuple[GuildMemberRecord, ...]


@dataclass(frozen=True)
class GuildContribution:
    member_current: int = 0
    guild_current: int = 0
    member_total: int = 0
    guild_total: int = 0


@dataclass(frozen=True)
class GuildJoinApplication:
    """One pending join request projected into the Stage3 0160 list."""

    application_id: int
    guild_id: int
    character_id: int
    name_bytes: bytes
    job: int
    grow_type: int
    level: int
    application_message_bytes: bytes


@dataclass(frozen=True)
class GuildJoinApplicationList:
    """The selected guild member's pending join requests."""

    guild: GuildRecord
    applications: tuple[GuildJoinApplication, ...]


@dataclass(frozen=True)
class GuildAccountMembership:
    """One account character projected into the Stage3 02E7 guild list."""

    guild: GuildRecord
    character_id: int
    name_bytes: bytes
    member_role: int

    @property
    def is_leader(self) -> bool:
        return int(self.guild.leader_character_id or 0) == int(self.character_id)


@dataclass(frozen=True)
class GuildSearchDetail:
    """The durable guild summary consumed by the Stage3 02E8 search reader."""

    guild: GuildRecord
    leader_name_bytes: bytes
    member_count: int


@dataclass(frozen=True)
class GuildCreatePermit:
    """One local guild-create authentication request."""

    permit_id: int
    creator_character_id: int
    target_character_id: int
    state: str
    guild_id: Optional[int]


@dataclass(frozen=True)
class GuildCreateNotice:
    """A durable S0/0047 delivery still owed to one guild member."""

    permit_id: int
    character_id: int
    guild_id: int


def normalize_guild_name(name: str) -> str:
    """Return the stable comparison key used for guild-name uniqueness."""

    return unicodedata.normalize("NFKC", str(name)).casefold()


def _sqlite_blob_bytes(value: object) -> bytes:
    """Keep persisted wire-name bytes intact across sqlite driver return types."""

    if value is None:
        return b""
    if isinstance(value, bytes):
        return value
    if isinstance(value, bytearray):
        return bytes(value)
    if isinstance(value, memoryview):
        return value.tobytes()
    return str(value).encode("utf-8")


def _record_contribution(conn, guild_id, character_id, key, mileage_key, points, now):
    sql = """INSERT INTO guild_contribution_credits
             (run_id, character_id, guild_id, points, credited_at) VALUES (?,?,?,?,?)"""
    if isinstance(conn, sqlite3.Connection):
        conn.execute(
            """CREATE TABLE IF NOT EXISTS guild_contribution_credits (
               run_id TEXT NOT NULL,
               character_id INTEGER NOT NULL REFERENCES characters(character_id) ON DELETE CASCADE,
               guild_id INTEGER NOT NULL REFERENCES guilds(guild_id) ON DELETE CASCADE,
               points INTEGER NOT NULL, credited_at INTEGER NOT NULL, PRIMARY KEY(run_id, character_id))"""
        )
        sql += " ON CONFLICT(run_id, character_id) DO NOTHING"
    else:
        # The caller already holds the shared player write gate for this clear
        # or donation. Avoid depending on the driver's matched-row count.
        if not conn.in_transaction:
            raise RuntimeError("guild contribution requires the caller's transaction")
        existing = conn.execute(
            "SELECT 1 FROM guild_contribution_credits WHERE run_id=? AND character_id=?",
            (key, character_id),
        ).fetchone()
        if existing is not None:
            return False
    added = conn.execute(sql, (key, character_id, guild_id, points, int(now))).rowcount
    if added:
        activity.add_mileage(conn, guild_id, character_id, mileage_key, points, now)
    return bool(added)


def credit_recommended_clear(conn, character_id: int, run_id: str, now: float) -> int:
    """Credit the current guild member once within the caller's clear transaction."""
    if isinstance(conn, sqlite3.Connection) and conn.execute(
        "SELECT 1 FROM sqlite_master WHERE type='table' AND name='guild_members'",
    ).fetchone() is None:
        return 0
    member = conn.execute(
        """SELECT m.guild_id FROM guild_members m JOIN guilds g USING (guild_id)
           WHERE m.character_id=?""",
        (character_id,),
    ).fetchone()
    if member is None:
        return 0
    points = activity.contribution_rate("[proper dungeon clear]")
    if points <= 0:
        return 0
    added = _record_contribution(conn, member[0], character_id, run_id, "clear:" + run_id, points, now)
    return points if added else 0


class GuildRepository:
    """Own the small guild table without coupling it to character internals."""

    def __init__(self, db_path: Union[str, Path], *, mysql_backend=None) -> None:
        self.db_path = Path(db_path).expanduser().resolve()
        self._mysql_backend = mysql_backend
        if mysql_backend is None:
            self.db_path.parent.mkdir(parents=True, exist_ok=True)
        self._schema_lock = threading.Lock()
        self._schema_ready = False
        self._ensure_schema()

    @property
    def mysql_backend(self):
        return self._mysql_backend

    @classmethod
    def for_character_repository(cls, repository, cached=None):
        backend = getattr(repository, "mysql_backend", None)
        path = Path(repository.db_path).expanduser().resolve()
        if cached is None:
            return cls(path, mysql_backend=backend)
        if cached.mysql_backend is not backend or (backend is None and cached.db_path != path):
            raise ValueError("guild and character database bindings differ")
        return cached

    @contextmanager
    def _open(self) -> Iterator[sqlite3.Connection]:
        if self._mysql_backend is not None:
            raise NotImplementedError("This guild operation has no MySQL implementation")
        conn = open_player_database(self.db_path, timeout=5.0)
        conn.row_factory = sqlite3.Row
        conn.execute("PRAGMA busy_timeout = 5000")
        try:
            yield conn
        finally:
            conn.close()

    @contextmanager
    def _read_db(self, *, snapshot=False):
        if self._mysql_backend is None:
            with self._open() as conn, conn:
                if snapshot:
                    conn.execute("BEGIN")
                yield conn
            return
        from mysql_backend import TransactionMode
        from mysql_dbapi import statement_scope

        scope = (self._mysql_backend.transaction(TransactionMode.DEFERRED)
                 if snapshot else self._mysql_backend.session())
        with statement_scope(scope) as conn:
            yield conn

    @contextmanager
    def _write_db(self):
        if self._mysql_backend is None:
            with self._open() as conn, conn:
                conn.execute("BEGIN IMMEDIATE")
                yield conn
            return
        from mysql_backend import TransactionMode
        from mysql_dbapi import statement_scope

        with statement_scope(self._mysql_backend.transaction(TransactionMode.IMMEDIATE)) as conn:
            yield conn

    def _verify_mysql_schema(self):
        required = {
            "characters", "guilds", "guild_members", "guild_create_drafts",
            "guild_create_permits", "guild_join_applications", "guild_rejoin_cooldowns",
            "guild_content_entitlements", "guild_grade_settings", "guild_panel_notices",
            "guild_introductions", "guild_marks", "guild_recommended_channels",
            "guild_mileage_entries", "guild_daily_attendance", "guild_contribution_credits",
            "guild_board_posts", "guild_last_gold_donation",
            "us90_write_gate",
        }
        marks = ", ".join("?" for _ in required)
        with self._read_db() as conn:
            actual = {
                row[0] for row in conn.execute(
                    "SELECT TABLE_NAME FROM information_schema.TABLES "
                    "WHERE TABLE_SCHEMA=DATABASE() AND ENGINE='InnoDB' "
                    f"AND TABLE_NAME IN ({marks})", tuple(sorted(required)),
                )
            }
            if actual != required:
                raise RuntimeError("MySQL guild creation and membership schema has not been imported")
            if conn.execute("SELECT lock_id FROM us90_write_gate WHERE lock_id=1").fetchone() is None:
                raise RuntimeError("MySQL guild write gate is missing")

    def _is_integrity_error(self, error):
        if self._mysql_backend is None:
            return isinstance(error, sqlite3.IntegrityError)
        from pymysql import IntegrityError

        return isinstance(error, IntegrityError) and error.args[0] == 1062

    def _ensure_schema(self) -> None:
        with self._schema_lock:
            if self._schema_ready:
                return
            if self._mysql_backend is not None:
                self._verify_mysql_schema()
                self._schema_ready = True
                return
            with self._open() as conn:
                activity.migrate(conn)
                conn.execute(
                    """
                    CREATE TABLE IF NOT EXISTS guilds (
                        guild_id INTEGER PRIMARY KEY AUTOINCREMENT,
                        display_name TEXT NOT NULL,
                        normalized_name TEXT NOT NULL UNIQUE,
                        leader_character_id INTEGER,
                        created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                    )
                    """
                )
                conn.execute(
                    """
                    CREATE TABLE IF NOT EXISTS guild_members (
                        guild_id INTEGER NOT NULL,
                        character_id INTEGER NOT NULL UNIQUE,
                        member_role INTEGER NOT NULL,
                        joined_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                        PRIMARY KEY (guild_id, character_id)
                    )
                    """
                )
                conn.execute(
                    """
                    CREATE INDEX IF NOT EXISTS idx_guild_members_guild_id
                    ON guild_members (guild_id, character_id)
                    """
                )
                conn.execute(
                    """CREATE TABLE IF NOT EXISTS guild_panel_notices (
                       guild_id INTEGER PRIMARY KEY, message BLOB NOT NULL)"""
                )
                conn.execute(
                    """CREATE TABLE IF NOT EXISTS guild_board_posts (
                       post_id INTEGER PRIMARY KEY AUTOINCREMENT, guild_id INTEGER NOT NULL,
                       author_id INTEGER NOT NULL, author_name BLOB NOT NULL,
                       message BLOB NOT NULL, posted_at INTEGER NOT NULL)"""
                )
                conn.execute(
                    """CREATE INDEX IF NOT EXISTS idx_guild_board_posts_guild
                       ON guild_board_posts(guild_id, post_id)"""
                )
                conn.execute(
                    """CREATE TABLE IF NOT EXISTS guild_rejoin_cooldowns (
                       character_id INTEGER PRIMARY KEY, eligible_at INTEGER NOT NULL)"""
                )
                conn.execute(
                    """
                    CREATE TABLE IF NOT EXISTS guild_join_applications (
                        application_id INTEGER PRIMARY KEY AUTOINCREMENT,
                        guild_id INTEGER NOT NULL,
                        character_id INTEGER NOT NULL,
                        state TEXT NOT NULL DEFAULT 'pending',
                        message_bytes BLOB NOT NULL DEFAULT X'',
                        created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                        updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                    )
                    """
                )
                application_columns = {
                    str(row[1])
                    for row in conn.execute(
                        "PRAGMA table_info(guild_join_applications)"
                    ).fetchall()
                }
                if "message_bytes" not in application_columns:
                    conn.execute(
                        "ALTER TABLE guild_join_applications "
                        "ADD COLUMN message_bytes BLOB NOT NULL DEFAULT X''"
                    )
                conn.execute(
                    """
                    CREATE UNIQUE INDEX IF NOT EXISTS
                        idx_guild_join_applications_guild_character_state
                    ON guild_join_applications (guild_id, character_id, state)
                    """
                )
                conn.execute(
                    """
                    CREATE INDEX IF NOT EXISTS idx_guild_join_applications_guild_state
                    ON guild_join_applications (guild_id, state, application_id)
                    """
                )
                conn.execute(
                    """
                    CREATE TABLE IF NOT EXISTS guild_create_drafts (
                        creator_character_id INTEGER PRIMARY KEY,
                        display_name TEXT NOT NULL DEFAULT '',
                        normalized_name TEXT NOT NULL DEFAULT '',
                        target_character_id INTEGER,
                        updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                    )
                    """
                )
                conn.execute(
                    """
                    CREATE TABLE IF NOT EXISTS guild_create_permits (
                        permit_id INTEGER PRIMARY KEY AUTOINCREMENT,
                        creator_character_id INTEGER NOT NULL,
                        target_character_id INTEGER NOT NULL,
                        state TEXT NOT NULL,
                        guild_id INTEGER,
                        target_created_notified INTEGER NOT NULL DEFAULT 0,
                        creator_created_notified INTEGER NOT NULL DEFAULT 0,
                        created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                        updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                    )
                    """
                )
                conn.execute(
                    """
                    CREATE INDEX IF NOT EXISTS idx_guild_create_permits_target_state
                    ON guild_create_permits (target_character_id, state, permit_id)
                    """
                )
                conn.execute(
                    """
                    CREATE INDEX IF NOT EXISTS idx_guild_create_permits_creator_state
                    ON guild_create_permits (creator_character_id, state, permit_id)
                    """
                )
                conn.commit()
            self._schema_ready = True

    @staticmethod
    def _character_is_alive_tx(conn: sqlite3.Connection, character_id: int) -> bool:
        row = conn.execute(
            "SELECT 1 FROM characters WHERE character_id = ? AND delete_flag = 0 LIMIT 1",
            (int(character_id),),
        ).fetchone()
        return row is not None

    @staticmethod
    def _character_has_guild_tx(conn: sqlite3.Connection, character_id: int) -> bool:
        row = conn.execute(
            """
            SELECT 1
            FROM guild_members
            WHERE character_id = ?
            UNION ALL
            SELECT 1
            FROM guilds
            WHERE leader_character_id = ?
            LIMIT 1
            """,
            (int(character_id), int(character_id)),
        ).fetchone()
        return row is not None

    @staticmethod
    def _guild_rejoin_allowed_tx(conn, character_id: int) -> bool:
        return conn.execute(
            "SELECT 1 FROM guild_rejoin_cooldowns WHERE character_id=? AND eligible_at>?",
            (character_id, int(time())),
        ).fetchone() is None

    @staticmethod
    def _permit_from_row(row: sqlite3.Row) -> GuildCreatePermit:
        guild_id = row["guild_id"]
        return GuildCreatePermit(
            permit_id=int(row["permit_id"]),
            creator_character_id=int(row["creator_character_id"]),
            target_character_id=int(row["target_character_id"]),
            state=str(row["state"]),
            guild_id=None if guild_id is None else int(guild_id),
        )

    def is_name_taken(self, display_name: str) -> bool:
        """Return whether a created guild already owns ``display_name``."""

        normalized_name = normalize_guild_name(display_name)
        if not normalized_name:
            return False
        self._ensure_schema()
        with self._read_db() as conn:
            row = conn.execute(
                "SELECT 1 FROM guilds WHERE normalized_name = ? LIMIT 1",
                (normalized_name,),
            ).fetchone()
        return row is not None

    def create_guild(
        self,
        *,
        display_name: str,
        leader_character_id: Optional[int] = None,
    ) -> Optional[GuildRecord]:
        """Create one guild atomically, returning ``None`` on a duplicate name."""

        visible_name = str(display_name)
        normalized_name = normalize_guild_name(visible_name)
        if not normalized_name:
            raise ValueError("guild name is empty after normalization")

        leader_id = None if leader_character_id is None else int(leader_character_id)
        self._ensure_schema()
        try:
            with self._write_db() as conn:
                cursor = conn.execute(
                    """
                    INSERT INTO guilds (display_name, normalized_name, leader_character_id)
                    VALUES (?, ?, ?)
                    """,
                    (visible_name, normalized_name, leader_id),
                )
                guild_id = int(cursor.lastrowid)

        except Exception as error:
            if not self._is_integrity_error(error):
                raise
            return None

        return GuildRecord(
            guild_id=guild_id,
            display_name=visible_name,
            normalized_name=normalized_name,
            leader_character_id=leader_id,
        )

    def is_character_in_guild(self, character_id: int) -> bool:
        """Return whether one live character already belongs to any guild."""

        cid = int(character_id)
        if cid <= 0:
            return False
        self._ensure_schema()
        with self._read_db() as conn:
            return self._character_has_guild_tx(conn, cid)

    def get_guild_for_character(self, character_id: int) -> Optional[GuildRecord]:
        """Return the durable guild identity projected for one character."""

        cid = int(character_id)
        if cid <= 0:
            return None
        self._ensure_schema()
        with self._read_db() as conn:
            row = conn.execute(
                """
                SELECT guild_id, display_name, normalized_name, leader_character_id
                FROM (
                    SELECT g.guild_id AS guild_id,
                           g.display_name AS display_name,
                           g.normalized_name AS normalized_name,
                           g.leader_character_id AS leader_character_id,
                           0 AS source_rank
                    FROM guild_members AS m
                    INNER JOIN guilds AS g ON g.guild_id = m.guild_id
                    WHERE m.character_id = ?
                    UNION ALL
                    SELECT g.guild_id AS guild_id,
                           g.display_name AS display_name,
                           g.normalized_name AS normalized_name,
                           g.leader_character_id AS leader_character_id,
                           1 AS source_rank
                    FROM guilds AS g
                    WHERE g.leader_character_id = ?
                ) AS membership_source
                ORDER BY source_rank, guild_id
                LIMIT 1
                """,
                (cid, cid),
            ).fetchone()
        if row is None:
            return None
        leader_character_id = row["leader_character_id"]
        return GuildRecord(
            guild_id=int(row["guild_id"]),
            display_name=str(row["display_name"] or ""),
            normalized_name=str(row["normalized_name"] or ""),
            leader_character_id=(
                None if leader_character_id is None else int(leader_character_id)
            ),
        )

    def get_display_name_for_character(self, character_id: int) -> Optional[str]:
        """Return the current guild display name projected for one character."""

        guild = self.get_guild_for_character(character_id)
        if guild is None:
            return None
        return guild.display_name or None

    def request_join_guild(
        self,
        requester_character_id: int,
        guild_id: int,
        guild_display_name: str,
        application_message_bytes: bytes = b"",
    ) -> tuple[Optional[GuildRecord], str]:
        """Persist one pending guild application, deduplicating retries."""

        requester_id = int(requester_character_id)
        target_guild_id = int(guild_id)
        requested_name = str(guild_display_name)
        requested_normalized_name = normalize_guild_name(requested_name)
        message_bytes = bytes(application_message_bytes)
        if requester_id <= 0:
            return None, "invalid_requester"
        if target_guild_id <= 0 or not requested_normalized_name:
            return None, "invalid_guild"
        if len(message_bytes) >= 512:
            return None, "invalid_application_message"

        self._ensure_schema()
        with self._write_db() as conn:
            guild_row = conn.execute(
                """
                SELECT guild_id, display_name, normalized_name, leader_character_id
                FROM guilds
                WHERE guild_id = ?
                LIMIT 1
                """,
                (target_guild_id,),
            ).fetchone()
            if guild_row is None:
                return None, "guild_missing"
            if str(guild_row["normalized_name"] or "") != requested_normalized_name:
                return None, "guild_mismatch"
            if not self._character_is_alive_tx(conn, requester_id):
                return None, "requester_missing"
            if self._character_has_guild_tx(conn, requester_id):
                return None, "requester_has_guild"
            if not self._guild_rejoin_allowed_tx(conn, requester_id):
                return None, "guild_rejoin_cooldown"

            existing = conn.execute(
                """
                SELECT application_id
                FROM guild_join_applications
                WHERE guild_id = ?
                  AND character_id = ?
                  AND state = 'pending'
                LIMIT 1
                """,
                (target_guild_id, requester_id),
            ).fetchone()
            if existing is None:
                conn.execute(
                    """
                    INSERT INTO guild_join_applications (
                        guild_id, character_id, state, message_bytes
                    )
                    VALUES (?, ?, 'pending', ?)
                    """,
                    (target_guild_id, requester_id, message_bytes),
                )
            else:
                conn.execute(
                    """
                    UPDATE guild_join_applications
                    SET message_bytes = ?, updated_at = CURRENT_TIMESTAMP
                    WHERE application_id = ? AND state = 'pending'
                    """,
                    (message_bytes, int(existing["application_id"])),
                )


        leader_character_id = guild_row["leader_character_id"]
        return GuildRecord(
            guild_id=int(guild_row["guild_id"]),
            display_name=str(guild_row["display_name"] or ""),
            normalized_name=str(guild_row["normalized_name"] or ""),
            leader_character_id=(
                None if leader_character_id is None else int(leader_character_id)
            ),
        ), "ok"

    def approve_join_application(
        self,
        approver_character_id: int,
        applicant_character_id: int,
    ) -> tuple[Optional[GuildRecord], str]:
        """Approve one pending application for the approver's current guild.

        The client offers the control only to eligible guild UI roles.  The
        server still verifies that the selected approver belongs to the target
        guild and that the applicant has not joined another guild meanwhile.
        """

        approver_id = int(approver_character_id)
        applicant_id = int(applicant_character_id)
        if approver_id <= 0:
            return None, "invalid_approver"
        if applicant_id <= 0:
            return None, "invalid_applicant"

        self._ensure_schema()
        try:
            with self._write_db() as conn:
                if not self._character_is_alive_tx(conn, approver_id):
                    return None, "approver_missing"
                guild_row = conn.execute(
                    """
                    SELECT guild_id, display_name, normalized_name, leader_character_id
                    FROM (
                        SELECT g.guild_id, g.display_name, g.normalized_name,
                               g.leader_character_id, 0 AS source_rank
                        FROM guild_members AS m
                        INNER JOIN guilds AS g ON g.guild_id = m.guild_id
                        WHERE m.character_id = ?
                        UNION ALL
                        SELECT g.guild_id, g.display_name, g.normalized_name,
                               g.leader_character_id, 1 AS source_rank
                        FROM guilds AS g
                        WHERE g.leader_character_id = ?
                    ) AS membership_source
                    ORDER BY source_rank, guild_id
                    LIMIT 1
                    """,
                    (approver_id, approver_id),
                ).fetchone()
                if guild_row is None:
                    return None, "approver_has_no_guild"

                guild_id = int(guild_row["guild_id"])
                if guild_row["leader_character_id"] != approver_id:
                    try:
                        self._require_guild_permission(conn, guild_id, approver_id, activity.GUILD_PERMISSION_APPROVE_JOIN)
                    except ValueError:
                        return None, "approver_permission_missing"
                application_row = conn.execute(
                    """
                    SELECT application_id, state
                    FROM guild_join_applications
                    WHERE guild_id = ? AND character_id = ?
                    ORDER BY application_id DESC
                    LIMIT 1
                    """,
                    (guild_id, applicant_id),
                ).fetchone()
                if application_row is None:
                    return None, "application_missing"
                if not self._character_is_alive_tx(conn, applicant_id):
                    return None, "applicant_missing"

                member_guild_row = conn.execute(
                    """
                    SELECT guild_id
                    FROM guild_members
                    WHERE character_id = ?
                    UNION ALL
                    SELECT guild_id
                    FROM guilds
                    WHERE leader_character_id = ?
                    LIMIT 1
                    """,
                    (applicant_id, applicant_id),
                ).fetchone()
                application_state = str(application_row["state"] or "")
                if application_state == "approved":
                    if (
                        member_guild_row is None
                        or int(member_guild_row["guild_id"]) != guild_id
                    ):
                        return None, "approved_application_membership_mismatch"

                elif application_state != "pending":
                    return None, "application_not_pending"
                elif member_guild_row is not None:
                    return None, "applicant_has_guild"
                elif not self._guild_rejoin_allowed_tx(conn, applicant_id):
                    return None, "guild_rejoin_cooldown"
                else:
                    capacity = activity.member_capacity(activity.active_contents(conn, guild_id, time()))
                    member_count = conn.execute(
                        """SELECT COUNT(*) FROM guild_members m JOIN characters c USING(character_id)
                           WHERE m.guild_id=? AND c.delete_flag=0""", (guild_id,),
                    ).fetchone()[0]
                    if member_count >= capacity:
                        return None, "guild_at_capacity"
                    conn.execute(
                        """
                        INSERT INTO guild_members (guild_id, character_id, member_role)
                        VALUES (?, ?, ?)
                        """,
                        (guild_id, applicant_id, 1),
                    )
                    cursor = conn.execute(
                        """
                        UPDATE guild_join_applications
                        SET state = 'approved', updated_at = CURRENT_TIMESTAMP
                        WHERE application_id = ? AND state = 'pending'
                        """,
                        (int(application_row["application_id"]),),
                    )
                    if cursor.rowcount != 1:
                        raise _ApplicationStateChanged
        except _ApplicationStateChanged:
            return None, "application_state_changed"

        leader_character_id = guild_row["leader_character_id"]
        return GuildRecord(
            guild_id=guild_id,
            display_name=str(guild_row["display_name"] or ""),
            normalized_name=str(guild_row["normalized_name"] or ""),
            leader_character_id=(
                None if leader_character_id is None else int(leader_character_id)
            ),
        ), "ok"

    def get_join_application_list_for_character(
        self,
        character_id: int,
    ) -> Optional[GuildJoinApplicationList]:
        """Return pending requests only when ``character_id`` belongs to that guild."""

        cid = int(character_id)
        if cid <= 0:
            return None
        self._ensure_schema()
        with self._read_db() as conn:
            guild_row = conn.execute(
                """
                SELECT guild_id, display_name, normalized_name, leader_character_id
                FROM (
                    SELECT g.guild_id, g.display_name, g.normalized_name,
                           g.leader_character_id, 0 AS source_rank
                    FROM guild_members AS m
                    INNER JOIN guilds AS g ON g.guild_id = m.guild_id
                    WHERE m.character_id = ?
                    UNION ALL
                    SELECT g.guild_id, g.display_name, g.normalized_name,
                           g.leader_character_id, 1 AS source_rank
                    FROM guilds AS g
                    WHERE g.leader_character_id = ?
                ) AS membership_source
                ORDER BY source_rank, guild_id
                LIMIT 1
                """,
                (cid, cid),
            ).fetchone()
            if guild_row is None:
                return None

            guild_id = int(guild_row["guild_id"])
            rows = conn.execute(
                """
                SELECT a.application_id, a.guild_id, a.character_id, a.message_bytes,
                       c.name_bytes, c.name AS name_fallback,
                       c.job, c.grow_type, c.level
                FROM guild_join_applications AS a
                INNER JOIN characters AS c ON c.character_id = a.character_id
                WHERE a.guild_id = ?
                  AND a.state = 'pending'
                  AND c.delete_flag = 0
                  AND NOT EXISTS (
                      SELECT 1
                      FROM guild_members AS pending_member
                      WHERE pending_member.character_id = a.character_id
                      UNION ALL
                      SELECT 1
                      FROM guilds AS pending_leader
                      WHERE pending_leader.leader_character_id = a.character_id
                      LIMIT 1
                  )
                ORDER BY a.application_id
                """,
                (guild_id,),
            ).fetchall()

        leader_character_id = guild_row["leader_character_id"]
        guild = GuildRecord(
            guild_id=guild_id,
            display_name=str(guild_row["display_name"] or ""),
            normalized_name=str(guild_row["normalized_name"] or ""),
            leader_character_id=(
                None if leader_character_id is None else int(leader_character_id)
            ),
        )
        applications = tuple(
            GuildJoinApplication(
                application_id=int(row["application_id"]),
                guild_id=int(row["guild_id"]),
                character_id=int(row["character_id"]),
                name_bytes=(
                    _sqlite_blob_bytes(row["name_bytes"])
                    or _sqlite_blob_bytes(row["name_fallback"])
                ),
                job=int(row["job"]) & 0xFF,
                grow_type=int(row["grow_type"]) & 0x7F,
                level=max(0, int(row["level"])) & 0xFF,
                application_message_bytes=_sqlite_blob_bytes(row["message_bytes"]),
            )
            for row in rows
        )
        return GuildJoinApplicationList(guild=guild, applications=applications)

    def get_first_member_character_id_for_account(
        self,
        account_id: int,
    ) -> Optional[int]:
        """Return one live guild member for an account's pre-select snapshot."""

        aid = int(account_id)
        if aid <= 0:
            return None
        self._ensure_schema()
        with self._read_db() as conn:
            row = conn.execute(
                """
                SELECT m.character_id
                FROM guild_members AS m
                INNER JOIN characters AS c ON c.character_id = m.character_id
                WHERE c.account_id = ? AND c.delete_flag = 0
                ORDER BY m.member_role, m.character_id
                LIMIT 1
                """,
                (aid,),
            ).fetchone()
        if row is None:
            return None
        return int(row["character_id"])

    def list_account_guild_memberships(
        self,
        account_id: int,
    ) -> tuple[GuildAccountMembership, ...]:
        """Return all live account characters associated with a local guild.

        Guild creation writes leader and helper rows into ``guild_members``.
        The leader fallback keeps hand-created legacy rows visible as well.
        """

        aid = int(account_id)
        if aid <= 0:
            return ()
        self._ensure_schema()
        with self._read_db() as conn:
            rows = conn.execute(
                """
                SELECT guild_id, display_name, normalized_name, leader_character_id,
                       character_id, name_bytes, name_blob, member_role
                FROM (
                    SELECT g.guild_id AS guild_id,
                           g.display_name AS display_name,
                           g.normalized_name AS normalized_name,
                           g.leader_character_id AS leader_character_id,
                           c.character_id AS character_id,
                           c.name_bytes AS name_bytes,
                           c.name AS name_blob,
                           m.member_role AS member_role,
                           0 AS source_rank
                    FROM guild_members AS m
                    INNER JOIN characters AS c ON c.character_id = m.character_id
                    INNER JOIN guilds AS g ON g.guild_id = m.guild_id
                    WHERE c.account_id = ? AND c.delete_flag = 0

                    UNION ALL

                    SELECT g.guild_id AS guild_id,
                           g.display_name AS display_name,
                           g.normalized_name AS normalized_name,
                           g.leader_character_id AS leader_character_id,
                           c.character_id AS character_id,
                           c.name_bytes AS name_bytes,
                           c.name AS name_blob,
                           0 AS member_role,
                           1 AS source_rank
                    FROM guilds AS g
                    INNER JOIN characters AS c
                      ON c.character_id = g.leader_character_id
                    WHERE c.account_id = ?
                      AND c.delete_flag = 0
                      AND NOT EXISTS (
                          SELECT 1
                          FROM guild_members AS m
                          WHERE m.guild_id = g.guild_id
                            AND m.character_id = c.character_id
                      )
                ) AS account_memberships
                ORDER BY character_id, guild_id, source_rank
                """,
                (aid, aid),
            ).fetchall()

        memberships: list[GuildAccountMembership] = []
        for row in rows:
            leader_character_id = row["leader_character_id"]
            guild = GuildRecord(
                guild_id=int(row["guild_id"]),
                display_name=str(row["display_name"] or ""),
                normalized_name=str(row["normalized_name"] or ""),
                leader_character_id=(
                    None
                    if leader_character_id is None
                    else int(leader_character_id)
                ),
            )
            memberships.append(
                GuildAccountMembership(
                    guild=guild,
                    character_id=int(row["character_id"]),
                    name_bytes=(
                        _sqlite_blob_bytes(row["name_bytes"])
                        or _sqlite_blob_bytes(row["name_blob"])
                    ),
                    member_role=int(row["member_role"]) & 0xFF,
                )
            )
        return tuple(memberships)

    def get_guild_search_detail(
        self,
        display_name: str,
    ) -> Optional[GuildSearchDetail]:
        """Find one current guild by the normalized name used by C1/02E8."""

        normalized_name = normalize_guild_name(display_name)
        if not normalized_name:
            return None
        self._ensure_schema()
        with self._read_db() as conn:
            guild_row = conn.execute(
                """
                SELECT guild_id, display_name, normalized_name, leader_character_id
                FROM guilds
                WHERE normalized_name = ?
                LIMIT 1
                """,
                (normalized_name,),
            ).fetchone()
            if guild_row is None:
                return None

            guild_id = int(guild_row["guild_id"])
            member_rows = conn.execute(
                """
                SELECT m.character_id, m.member_role,
                       c.name_bytes, c.name AS name_blob
                FROM guild_members AS m
                INNER JOIN characters AS c ON c.character_id = m.character_id
                WHERE m.guild_id = ? AND c.delete_flag = 0
                ORDER BY m.member_role, m.character_id
                """,
                (guild_id,),
            ).fetchall()

            leader_row = None
            leader_character_id = guild_row["leader_character_id"]
            if leader_character_id is not None:
                leader_row = conn.execute(
                    """
                    SELECT name_bytes, name AS name_blob
                    FROM characters
                    WHERE character_id = ? AND delete_flag = 0
                    LIMIT 1
                    """,
                    (int(leader_character_id),),
                ).fetchone()

        guild = GuildRecord(
            guild_id=guild_id,
            display_name=str(guild_row["display_name"] or ""),
            normalized_name=str(guild_row["normalized_name"] or ""),
            leader_character_id=(
                None
                if leader_character_id is None
                else int(leader_character_id)
            ),
        )
        if leader_row is None and member_rows:
            leader_row = member_rows[0]
        leader_name_bytes = b""
        if leader_row is not None:
            leader_name_bytes = (
                _sqlite_blob_bytes(leader_row["name_bytes"])
                or _sqlite_blob_bytes(leader_row["name_blob"])
            )
        member_count = len(member_rows)
        if member_count == 0 and leader_name_bytes:
            member_count = 1
        return GuildSearchDetail(
            guild=guild,
            leader_name_bytes=leader_name_bytes,
            member_count=member_count,
        )

    def _member_time_column(self):
        if self._mysql_backend is not None:
            return "c.updated_at"
        return "CAST(strftime('%s', c.updated_at) AS INTEGER)"

    def _member_time(self, value):
        if self._mysql_backend is None or value is None:
            return value
        try:
            stamp = value if isinstance(value, datetime) else datetime.fromisoformat(str(value))
            if stamp.tzinfo is None:
                stamp = stamp.replace(tzinfo=timezone.utc)
            return timegm(stamp.utctimetuple())
        except (ValueError, OverflowError, OSError):
            return None

    def get_member_list_for_character(
        self,
        character_id: int,
    ) -> Optional[GuildMemberList]:
        """Return the selected character's guild and ordered live member rows."""

        cid = int(character_id)
        if cid <= 0:
            return None
        self._ensure_schema()
        with self._read_db() as conn:
            guild_row = conn.execute(
                """
                SELECT guild_id, display_name, normalized_name, leader_character_id
                FROM (
                    SELECT g.guild_id, g.display_name, g.normalized_name,
                           g.leader_character_id, 0 AS source_rank
                    FROM guild_members AS m
                    INNER JOIN guilds AS g ON g.guild_id = m.guild_id
                    WHERE m.character_id = ?
                    UNION ALL
                    SELECT g.guild_id, g.display_name, g.normalized_name,
                           g.leader_character_id, 1 AS source_rank
                    FROM guilds AS g
                    WHERE g.leader_character_id = ?
                ) AS membership_source
                ORDER BY source_rank, guild_id
                LIMIT 1
                """,
                (cid, cid),
            ).fetchone()
            if guild_row is None:
                return None

            guild_id = int(guild_row["guild_id"])
            member_rows = conn.execute(
                f"""
                SELECT m.guild_id, m.character_id, m.member_role,
                       c.name_bytes, c.name AS name_fallback,
                       c.job, c.grow_type, c.level,
                       {self._member_time_column()} AS last_active_at
                FROM guild_members AS m
                INNER JOIN characters AS c ON c.character_id = m.character_id
                WHERE m.guild_id = ? AND c.delete_flag = 0
                ORDER BY m.member_role, m.character_id
                """,
                (guild_id,),
            ).fetchall()

        leader_character_id = guild_row["leader_character_id"]
        guild = GuildRecord(
            guild_id=guild_id,
            display_name=str(guild_row["display_name"] or ""),
            normalized_name=str(guild_row["normalized_name"] or ""),
            leader_character_id=(
                None if leader_character_id is None else int(leader_character_id)
            ),
        )
        members = tuple(
            GuildMemberRecord(
                guild_id=int(row["guild_id"]),
                character_id=int(row["character_id"]),
                name_bytes=(
                    _sqlite_blob_bytes(row["name_bytes"])
                    or _sqlite_blob_bytes(row["name_fallback"])
                ),
                job=int(row["job"]) & 0xFF,
                grow_type=int(row["grow_type"]) & 0xFF,
                level=max(0, int(row["level"])) & 0xFFFF,
                member_role=int(row["member_role"]) & 0xFF,
                last_active_at=self._member_time(row["last_active_at"]),
            )
            for row in member_rows
        )
        return GuildMemberList(guild=guild, members=members)

    def _active_membership(self, conn, account_id: int, character_id: int):
        name_type = "BINARY" if self._mysql_backend is not None else "BLOB"
        row = conn.execute(
            f"""SELECT g.guild_id, g.leader_character_id, c.name_bytes, CAST(c.name AS {name_type})
               FROM guild_members m JOIN guilds g USING (guild_id)
               JOIN characters c ON c.character_id = m.character_id
               WHERE m.character_id = ? AND c.account_id = ? AND c.delete_flag = 0""",
            (character_id, account_id),
        ).fetchone()
        if row is None:
            raise ValueError("active guild membership required")
        return row

    def get_guild_notice(self, guild_id: int) -> bytes:
        with self._read_db() as conn:
            row = conn.execute(
                "SELECT message FROM guild_panel_notices WHERE guild_id = ?", (guild_id,)
            ).fetchone()
        return bytes(row[0]) if row is not None else b""

    def get_guild_introduction(self, guild_id: int) -> bytes:
        with self._read_db() as conn:
            row = conn.execute("SELECT message FROM guild_introductions WHERE guild_id=?", (guild_id,)).fetchone()
        return bytes(row[0]) if row is not None else b""

    def get_active_guild_id(self, account_id: int, character_id: int) -> int:
        with self._read_db() as conn:
            return int(self._active_membership(conn, account_id, character_id)[0])

    def record_daily_attendance(self, account_id: int, character_id: int, now: float) -> bool:
        day = activity.game_day(now)
        with self._write_db() as conn:
            try:
                guild_id, *_ = self._active_membership(conn, account_id, character_id)
            except ValueError:
                return False
            existing = conn.execute(
                "SELECT 1 FROM guild_daily_attendance WHERE guild_id=? AND character_id=? AND game_day=?",
                (guild_id, character_id, day),
            ).fetchone()
            if existing is not None:
                return False
            conn.execute(
                """INSERT INTO guild_daily_attendance (guild_id, character_id, game_day, attended_at)
                   VALUES (?, ?, ?, ?)""",
                (guild_id, character_id, day, int(now)),
            )
            activity.add_mileage(conn, guild_id, character_id, "attendance:" + day,
                                 activity.ATTENDANCE_MILEAGE, now)
        return True

    @staticmethod
    def _attendance_rows(conn, guild_id: int, now: float):
        return conn.execute(
            """SELECT c.name FROM guild_daily_attendance a
               JOIN guild_members m USING(guild_id, character_id)
               JOIN characters c USING(character_id)
               WHERE a.guild_id=? AND a.game_day=? AND c.delete_flag=0
               ORDER BY a.attended_at, a.character_id""", (guild_id, activity.game_day(now)),
        )

    def attendance_names(self, account_id: int, character_id: int, now: float) -> tuple[str, ...]:
        with self._read_db() as conn:
            guild_id = self._active_membership(conn, account_id, character_id)[0]
            return tuple(row[0] for row in self._attendance_rows(conn, guild_id, now))

    def panel_activity(self, guild_id: int, now: float) -> activity.GuildPanelActivity:
        with self._read_db(snapshot=True) as conn:
            mark = conn.execute("SELECT mark_index FROM guild_marks WHERE guild_id=?", (guild_id,)).fetchone()
            recommendation = conn.execute(
                "SELECT channel_id FROM guild_recommended_channels WHERE guild_id=?", (guild_id,),
            ).fetchone()
            owned = activity.active_contents(conn, guild_id, now)
            content = tuple(
                (kind, int(expires or 0x7FFFFFFF), 0, activity.content_catalog()[catalog_id].value)
                for kind, catalog_id, expires in owned
            )
            return activity.GuildPanelActivity(
                mark[0] if mark else 0, int(activity.mileage(conn, guild_id)),
                sum(1 for _ in self._attendance_rows(conn, guild_id, now)),
                content, activity.guild_grade_rows(conn, guild_id), recommendation[0] if recommendation else None,
            )

    def set_recommended_channel(self, account_id: int, character_id: int, channel_id: int) -> None:
        if type(channel_id) is not int or not 1 <= channel_id <= 254:
            raise ValueError("invalid guild recommended channel")
        with self._write_db() as conn:
            guild_id, leader_id, *_ = self._active_membership(conn, account_id, character_id)
            if leader_id != character_id:
                raise ValueError("guild recommendation requires the guild leader")
            sql = "INSERT INTO guild_recommended_channels (guild_id, channel_id) VALUES (?,?)"
            if self._mysql_backend is None:
                sql += " ON CONFLICT(guild_id) DO UPDATE SET channel_id=excluded.channel_id"
            else:
                sql += " AS incoming ON DUPLICATE KEY UPDATE channel_id=incoming.channel_id"
            conn.execute(sql, (guild_id, channel_id))

    def set_guild_mark(self, account_id: int, character_id: int, mark: int) -> int:
        if not 1 <= mark <= 100:
            raise ValueError("invalid built-in guild mark")
        with self._write_db() as conn:
            guild_id, leader_id, *_ = self._active_membership(conn, account_id, character_id)
            if leader_id != character_id:
                raise ValueError("guild mark requires the guild leader")
            sql = "INSERT INTO guild_marks (guild_id,mark_index) VALUES (?,?)"
            if self._mysql_backend is None:
                sql += " ON CONFLICT(guild_id) DO UPDATE SET mark_index=excluded.mark_index"
            else:
                sql += " AS incoming ON DUPLICATE KEY UPDATE mark_index=incoming.mark_index"
            conn.execute(sql, (guild_id, mark))
        return guild_id

    @staticmethod
    def _require_guild_permission(conn, guild_id: int, character_id: int, permission: int) -> None:
        record = conn.execute(
            "SELECT member_role FROM guild_members WHERE guild_id=? AND character_id=?", (guild_id, character_id),
        ).fetchone()
        if record is None:
            raise ValueError("active guild membership required")
        grade = activity.stage3_guild_grade_for_member_role(record[0])
        if not activity.guild_grade_rows(conn, guild_id)[grade][0] & permission:
            raise ValueError("guild rank does not grant this permission")

    def _save_grade_setting(self, conn, guild_id, grade, *, mask=None, name_bytes=None):
        column, value = ("name_bytes", name_bytes) if mask is None else ("mask", mask)
        sql = f"INSERT INTO guild_grade_settings (guild_id,grade,{column}) VALUES (?,?,?)"
        if self._mysql_backend is None:
            sql += f" ON CONFLICT(guild_id,grade) DO UPDATE SET {column}=excluded.{column}"
        else:
            sql += f" AS incoming ON DUPLICATE KEY UPDATE {column}=incoming.{column}"
        conn.execute(sql, (guild_id, grade, value))

    def set_guild_grade_permissions(self, account_id: int, character_id: int, grade: int, mask: int) -> None:
        if grade not in (2, 3, 4) or mask & ~activity.GUILD_PERMISSION_ALL:
            raise ValueError("invalid guild grade or permission mask")
        with self._write_db() as conn:
            guild_id, leader_id, *_ = self._active_membership(conn, account_id, character_id)
            if leader_id != character_id:
                raise ValueError("guild rank settings require the guild leader")
            self._save_grade_setting(conn, guild_id, grade, mask=mask)

    def set_guild_grade_name(self, account_id: int, character_id: int, grade: int, name: str) -> None:
        name_bytes = name.encode("cp936")
        if not 1 <= grade <= 4 or not 1 <= len(name_bytes) < activity.GUILD_GRADE_NAME_CAPACITY:
            raise ValueError("invalid guild grade name")
        with self._write_db() as conn:
            guild_id, leader_id, *_ = self._active_membership(conn, account_id, character_id)
            if leader_id != character_id:
                raise ValueError("guild rank settings require the guild leader")
            self._save_grade_setting(conn, guild_id, grade, name_bytes=name_bytes)

    @staticmethod
    def _named_member(conn, guild_id, leader_id, target_name):
        # SQLite NOCASE folds ASCII only. Use the same match on both engines
        # and require a unique active target within this guild.
        fold_ascii = str.maketrans("ABCDEFGHIJKLMNOPQRSTUVWXYZ", "abcdefghijklmnopqrstuvwxyz")
        name_key = target_name.translate(fold_ascii)
        matches = [int(row[0]) for row in conn.execute(
            """SELECT c.character_id,c.name FROM guild_members m
               JOIN characters c USING (character_id)
               WHERE m.guild_id=? AND m.character_id<>? AND c.delete_flag=0""",
            (guild_id, leader_id),
        ) if str(row[1]).translate(fold_ascii) == name_key]
        return matches[0] if len(matches) == 1 else None

    def assign_guild_grade(self, account_id: int, character_id: int, target_name: str, grade: int) -> None:
        new_role = activity.MEMBER_ROLE_BY_GRADE.get(grade)
        if new_role is None:
            raise ValueError("invalid target guild grade")
        with self._write_db() as conn:
            guild_id, leader_id, *_ = self._active_membership(conn, account_id, character_id)
            if leader_id != character_id:
                raise ValueError("guild rank settings require the guild leader")
            target = self._named_member(conn, guild_id, leader_id, target_name)
            if target is None:
                raise ValueError("guild rank target is not an eligible member")
            conn.execute("UPDATE guild_members SET member_role=? WHERE guild_id=? AND character_id=?",
                         (new_role, guild_id, target))

    def buy_guild_content(self, account_id: int, character_id: int, catalog_id: int, now: float) -> None:
        offer = activity.content_catalog().get(catalog_id)
        if offer is None or offer.kind not in (activity.CONTENT_EXP, activity.CONTENT_MEMBER_CAPACITY):
            raise ValueError("guild content is currently unavailable")
        with self._write_db() as conn:
            guild_id = self._active_membership(conn, account_id, character_id)[0]
            self._require_guild_permission(conn, guild_id, character_id, activity.GUILD_PERMISSION_PURCHASE_CONTENT)
            active = activity.active_contents(conn, guild_id, now)
            if offer.kind == activity.CONTENT_MEMBER_CAPACITY:
                current = activity.member_capacity(active)
                if (current, offer.value) not in ((300, 500), (500, 700), (700, 1000)):
                    raise ValueError("guild member limits must be expanded in order")
            elif any(row[0] == offer.kind for row in active):
                raise ValueError("guild content is already active")
            if activity.mileage(conn, guild_id) < offer.price:
                raise ValueError("insufficient guild mileage")
            expires = int(now) + offer.days * 86400 if offer.days > 0 else None
            sql = """INSERT INTO guild_content_entitlements
                     (guild_id,kind,catalog_id,expires_at) VALUES (?,?,?,?)"""
            if self._mysql_backend is None:
                sql += """ ON CONFLICT(guild_id, kind) DO UPDATE
                           SET catalog_id=excluded.catalog_id, expires_at=excluded.expires_at"""
            else:
                sql += """ AS incoming ON DUPLICATE KEY UPDATE
                           catalog_id=incoming.catalog_id, expires_at=incoming.expires_at"""
            conn.execute(sql, (guild_id, offer.kind, catalog_id, expires))
            activity.add_mileage(conn, guild_id, character_id, f"purchase:{catalog_id}:{uuid4().hex}", -offer.price, now)

    def dungeon_hunting_exp_bonus(self, character_id: int, base: int, now: float) -> int:
        with self._read_db() as conn:
            entitlement = conn.execute(
                """SELECT e.catalog_id FROM guild_content_entitlements e
                   JOIN guild_members m USING(guild_id)
                   JOIN guilds g ON g.guild_id=m.guild_id
                   JOIN characters c ON c.character_id=m.character_id
                   WHERE m.character_id=? AND c.delete_flag=0 AND e.kind=? AND e.expires_at>?""",
                (character_id, activity.CONTENT_EXP, int(now)),
            ).fetchone()
        return base * activity.content_catalog()[entitlement[0]].value // 100 if entitlement else 0

    def guild_contribution_history(self, account_id: int, character_id: int):
        with self._read_db(snapshot=True) as conn:
            guild_id, *_ = self._active_membership(conn, account_id, character_id)
            if self._mysql_backend is None and conn.execute(
                "SELECT 1 FROM sqlite_master WHERE type='table' AND name='guild_contribution_credits'"
            ).fetchone() is None:
                return ()
            time_column = "joined_at" if self._mysql_backend is not None else "CAST(strftime('%s',joined_at) AS INTEGER)"
            joined = self._member_time(conn.execute(
                f"SELECT {time_column} FROM guild_members WHERE guild_id=? AND character_id=?",
                (guild_id, character_id),
            ).fetchone()[0])
            if joined is None:
                return ()
            return tuple(conn.execute(
                """SELECT x.points, x.credited_at, c.name,
                          CASE WHEN x.run_id LIKE 'donation:%' THEN ? ELSE ? END
                   FROM guild_contribution_credits x JOIN characters c USING (character_id)
                   WHERE x.guild_id=? AND x.character_id=? AND x.credited_at>=?
                   ORDER BY x.credited_at DESC, x.run_id DESC LIMIT 50""",
                (activity.CONTRIBUTION_GOLD_DONATION, activity.CONTRIBUTION_RECOMMENDED_CLEAR,
                 guild_id, character_id, joined),
            ))

    def donate_gold(self, wallets, account_id: int, character_id: int, amount: int, now: float) -> int:
        unit = activity.contribution_rate("[guild donate]")
        if not unit or not unit <= amount <= activity.GOLD_DONATION_DAILY_LIMIT or amount % unit:
            raise ValueError("invalid guild gold donation")
        day = activity.game_day(now)
        self.for_character_repository(wallets, self)
        with wallets.inventory_transaction_scope() as conn:
            guild_id, *_ = self._active_membership(conn, account_id, character_id)
            previous = conn.execute(
                "SELECT game_day FROM guild_last_gold_donation WHERE character_id=?", (character_id,),
            ).fetchone()
            if previous is None:
                conn.execute("INSERT INTO guild_last_gold_donation (character_id,game_day) VALUES (?,?)",
                             (character_id, day))
            elif previous[0] < day:
                conn.execute("UPDATE guild_last_gold_donation SET game_day=? WHERE character_id=?", (day, character_id))
            else:
                raise ValueError("guild gold donation already made today")
            ok, _, total = wallets.spend_wallet_gold(character_id, amount)
            if not ok:
                raise ValueError("insufficient gold for guild donation")
            key = "donation:" + day
            if not _record_contribution(conn, guild_id, character_id, key, key, amount // unit, now):
                raise ValueError("guild gold donation already recorded")
        return total

    def contribution_totals(self, guild_id: int, character_id: int) -> GuildContribution:
        month_start = activity.contribution_month_start(time())
        if self._mysql_backend is not None:
            with self._read_db(snapshot=True) as conn:
                member = conn.execute(
                    "SELECT joined_at FROM guild_members WHERE guild_id=? AND character_id=?",
                    (guild_id, character_id),
                ).fetchone()
                if member is None:
                    return GuildContribution()
                joined = self._member_time(member[0]) or 0
                totals = conn.execute(
                    """SELECT SUM(CASE WHEN character_id=? AND credited_at>=? THEN points ELSE 0 END),
                              SUM(CASE WHEN credited_at>=? THEN points ELSE 0 END),
                              SUM(CASE WHEN character_id=? AND credited_at>=? THEN points ELSE 0 END),
                              SUM(points)
                       FROM guild_contribution_credits WHERE guild_id=?""",
                    (character_id, max(month_start, joined), month_start, character_id, joined, guild_id),
                ).fetchone()
            return GuildContribution(*(max(0, min(int(value or 0), 0xFFFFFFFF)) for value in totals))
        with self._open() as conn:
            if conn.execute(
                "SELECT 1 FROM sqlite_master WHERE type='table' AND name='guild_contribution_credits'"
            ).fetchone() is None:
                return GuildContribution()
            totals = conn.execute(
                """SELECT SUM(CASE WHEN character_id=? AND credited_at>=MAX(?, COALESCE(joined,0))
                                   THEN points ELSE 0 END),
                          SUM(CASE WHEN credited_at>=? THEN points ELSE 0 END),
                          SUM(CASE WHEN character_id=? AND credited_at>=COALESCE(joined,0)
                                   THEN points ELSE 0 END),
                          SUM(points)
                   FROM guild_contribution_credits
                   CROSS JOIN (SELECT CAST(strftime('%s',joined_at) AS INTEGER) AS joined
                               FROM guild_members WHERE guild_id=? AND character_id=?)
                   WHERE guild_id=?""",
                (character_id, month_start, month_start, character_id, guild_id, character_id, guild_id),
            ).fetchone()
        return GuildContribution(*(max(0, min(value or 0, 0xFFFFFFFF)) for value in totals))

    def set_guild_notice(self, account_id: int, character_id: int, message: bytes) -> int:
        with self._write_db() as conn:
            guild_id, leader_id, *_ = self._active_membership(conn, account_id, character_id)
            if leader_id != character_id:
                self._require_guild_permission(conn, guild_id, character_id, activity.GUILD_PERMISSION_CHANGE_NOTICE)
            if self._mysql_backend is None:
                statement = """INSERT INTO guild_panel_notices (guild_id,message) VALUES (?,?)
                               ON CONFLICT(guild_id) DO UPDATE SET message=excluded.message"""
            else:
                statement = """INSERT INTO guild_panel_notices (guild_id,message) VALUES (?,?) AS incoming
                               ON DUPLICATE KEY UPDATE message=incoming.message"""
            conn.execute(statement, (guild_id, message))
        return guild_id

    def set_guild_introduction(self, account_id: int, character_id: int, message: bytes) -> None:
        if len(message.decode("utf-8").encode("cp936")) > 80:
            raise ValueError("guild introduction exceeds native text capacity")
        with self._write_db() as conn:
            guild_id, leader_id, *_ = self._active_membership(conn, account_id, character_id)
            if leader_id != character_id:
                self._require_guild_permission(conn, guild_id, character_id, activity.GUILD_PERMISSION_CHANGE_INTRODUCTION)
            sql = "INSERT INTO guild_introductions (guild_id,message) VALUES (?,?)"
            if self._mysql_backend is None:
                sql += " ON CONFLICT(guild_id) DO UPDATE SET message=excluded.message"
            else:
                sql += " AS incoming ON DUPLICATE KEY UPDATE message=incoming.message"
            conn.execute(sql, (guild_id, message))

    def guild_board(self, account_id: int, character_id: int):
        with self._read_db(snapshot=True) as conn:
            guild_id, *_ = self._active_membership(conn, account_id, character_id)
            return tuple(conn.execute(
                """SELECT post_id, author_id, author_name, message, posted_at
                   FROM guild_board_posts WHERE guild_id = ?
                   ORDER BY post_id DESC LIMIT 50""", (guild_id,)
            ))

    def post_guild_board(self, account_id: int, character_id: int, message: bytes) -> None:
        with self._write_db() as conn:
            guild_id, _, name_bytes, name = self._active_membership(conn, account_id, character_id)
            self._require_guild_permission(conn, guild_id, character_id, activity.GUILD_PERMISSION_WRITE_BOARD)
            conn.execute(
                """INSERT INTO guild_board_posts(guild_id, author_id, author_name, message, posted_at)
                   VALUES (?, ?, ?, ?, ?)""",
                (guild_id, character_id, name_bytes or name, message, int(time())),
            )

    def delete_guild_board_post(self, account_id: int, character_id: int, post_id: int) -> None:
        with self._write_db() as conn:
            guild_id, leader_id, *_ = self._active_membership(conn, account_id, character_id)
            conn.execute(
                """DELETE FROM guild_board_posts WHERE guild_id = ? AND post_id = ?
                   AND (author_id = ? OR ? = ?)""",
                (guild_id, post_id, character_id, leader_id, character_id),
            )

    def delegate_guild_leadership(self, account_id: int, character_id: int, target_name: str) -> int | None:
        with self._write_db() as conn:
            guild_id, leader_id, *_ = self._active_membership(conn, account_id, character_id)
            if leader_id != character_id:
                raise ValueError("guild delegation requires the guild leader")
            target_id = self._named_member(conn, guild_id, leader_id, target_name)
            if target_id is None:
                return None
            conn.execute("UPDATE guilds SET leader_character_id=? WHERE guild_id=?", (target_id, guild_id))
            conn.execute(
                """UPDATE guild_members SET member_role=CASE WHEN character_id=? THEN 0 ELSE 1 END
                   WHERE guild_id=? AND character_id IN (?, ?)""",
                (target_id, guild_id, character_id, target_id),
            )
        return target_id

    def leave_guild(self, account_id: int, character_id: int) -> tuple[bytes, str] | None:
        with self._write_db() as conn:
            guild_id, leader_id, name_bytes, name = self._active_membership(conn, account_id, character_id)
            if leader_id == character_id:
                # The client has a separate delegation action. Do not assign
                # leadership implicitly while any other live members remain.
                has_members = conn.execute(
                    """SELECT 1 FROM guild_members m JOIN characters c USING(character_id)
                       WHERE m.guild_id=? AND m.character_id<>? AND c.delete_flag=0 LIMIT 1""",
                    (guild_id, character_id),
                ).fetchone()
                if has_members:
                    return None
            guild_name = conn.execute("SELECT display_name FROM guilds WHERE guild_id=?", (guild_id,)).fetchone()[0]
            conn.execute("DELETE FROM guild_members WHERE guild_id=? AND character_id=?", (guild_id, character_id))
            conn.execute(
                """DELETE FROM guild_join_applications
                   WHERE guild_id=? AND character_id=? AND state='approved'""",
                (guild_id, character_id),
            )
            if leader_id == character_id:
                conn.execute("DELETE FROM guild_members WHERE guild_id=?", (guild_id,))
                activity.clear_guild(conn, guild_id)
                conn.execute("DELETE FROM guild_join_applications WHERE guild_id=?", (guild_id,))
                conn.execute("DELETE FROM guild_panel_notices WHERE guild_id=?", (guild_id,))
                conn.execute("DELETE FROM guild_board_posts WHERE guild_id=?", (guild_id,))
                if self._mysql_backend is not None or conn.execute(
                    "SELECT 1 FROM sqlite_master WHERE type='table' AND name='guild_contribution_credits'"
                ).fetchone():
                    conn.execute("DELETE FROM guild_contribution_credits WHERE guild_id=?", (guild_id,))
                conn.execute("DELETE FROM guilds WHERE guild_id=?", (guild_id,))
            if self._mysql_backend is None:
                cooldown = """INSERT INTO guild_rejoin_cooldowns (character_id,eligible_at) VALUES (?,?)
                              ON CONFLICT(character_id) DO UPDATE SET eligible_at=excluded.eligible_at"""
            else:
                cooldown = """INSERT INTO guild_rejoin_cooldowns (character_id,eligible_at) VALUES (?,?) AS incoming
                              ON DUPLICATE KEY UPDATE eligible_at=incoming.eligible_at"""
            conn.execute(cooldown, (character_id, int(time()) + 5 * 24 * 60 * 60))
        return name_bytes or name, guild_name

    @staticmethod
    def _save_draft_fields(conn, creator_id, *, visible_name=None, normalized_name=None, target_id=None):
        existing = conn.execute(
            "SELECT 1 FROM guild_create_drafts WHERE creator_character_id=?", (creator_id,)
        ).fetchone()
        if existing is None:
            conn.execute(
                """INSERT INTO guild_create_drafts
                   (creator_character_id,display_name,normalized_name,target_character_id)
                   VALUES (?,?,?,?)""",
                (creator_id, visible_name or "", normalized_name or "", target_id),
            )
        elif target_id is None:
            conn.execute(
                """UPDATE guild_create_drafts SET display_name=?,normalized_name=?,updated_at=CURRENT_TIMESTAMP
                   WHERE creator_character_id=?""", (visible_name, normalized_name, creator_id),
            )
        else:
            conn.execute(
                """UPDATE guild_create_drafts SET target_character_id=?,updated_at=CURRENT_TIMESTAMP
                   WHERE creator_character_id=?""", (target_id, creator_id),
            )

    def save_create_draft_name(self, creator_character_id: int, display_name: str) -> bool:
        """Persist the successful guild-name check for a later local permit flow."""

        creator_id = int(creator_character_id)
        visible_name = str(display_name)
        normalized_name = normalize_guild_name(visible_name)
        if creator_id <= 0 or not normalized_name:
            return False
        self._ensure_schema()
        with self._write_db() as conn:
            if not self._character_is_alive_tx(conn, creator_id):
                return False
            self._save_draft_fields(conn, creator_id, visible_name=visible_name,
                                    normalized_name=normalized_name)

        return True

    def find_create_target(self, name: str) -> int | None:
        target = str(name).strip()
        if not target:
            return None
        with self._read_db() as conn:
            rows = conn.execute(
                """SELECT character_id FROM characters WHERE delete_flag=0 AND (name=? OR name_bytes=?)
                   ORDER BY character_id LIMIT 2""", (target, target.encode("utf-8")),
            ).fetchall()
        return int(rows[0][0]) if len(rows) == 1 else None

    def set_create_target(
        self,
        creator_character_id: int,
        target_character_id: int,
    ) -> str:
        """Bind one local authentication character to the creator's draft."""

        creator_id = int(creator_character_id)
        target_id = int(target_character_id)
        if creator_id <= 0 or target_id <= 0:
            return "invalid_character"
        if creator_id == target_id:
            return "same_character"

        self._ensure_schema()
        with self._write_db() as conn:
            if not self._character_is_alive_tx(conn, creator_id):
                return "creator_missing"
            if not self._character_is_alive_tx(conn, target_id):
                return "target_missing"
            if self._character_has_guild_tx(conn, creator_id):
                return "creator_has_guild"
            if self._character_has_guild_tx(conn, target_id):
                return "target_has_guild"
            if not (self._guild_rejoin_allowed_tx(conn, creator_id)
                    and self._guild_rejoin_allowed_tx(conn, target_id)):

                return "guild_rejoin_cooldown"
            self._save_draft_fields(conn, creator_id, target_id=target_id)

        return "ok"

    def request_create_permit(
        self,
        creator_character_id: int,
    ) -> tuple[Optional[GuildCreatePermit], str]:
        """Create one pending local authorization request from the saved draft."""

        creator_id = int(creator_character_id)
        if creator_id <= 0:
            return None, "invalid_creator"

        self._ensure_schema()
        with self._write_db() as conn:
            draft = conn.execute(
                """
                SELECT display_name, normalized_name, target_character_id
                FROM guild_create_drafts
                WHERE creator_character_id = ?
                """,
                (creator_id,),
            ).fetchone()
            if draft is None or draft["target_character_id"] is None:
                return None, "missing_target"
            visible_name = str(draft["display_name"] or "")
            normalized_name = str(draft["normalized_name"] or "")
            if not visible_name or not normalized_name:
                return None, "missing_guild_name"
            target_id = int(draft["target_character_id"])
            if target_id <= 0 or target_id == creator_id:
                return None, "invalid_target"
            if not self._character_is_alive_tx(conn, creator_id):
                return None, "creator_missing"
            if not self._character_is_alive_tx(conn, target_id):
                return None, "target_missing"
            if self._character_has_guild_tx(conn, creator_id):
                return None, "creator_has_guild"
            if self._character_has_guild_tx(conn, target_id):
                return None, "target_has_guild"
            if not (self._guild_rejoin_allowed_tx(conn, creator_id)
                    and self._guild_rejoin_allowed_tx(conn, target_id)):

                return None, "guild_rejoin_cooldown"

            existing = conn.execute(
                """
                SELECT permit_id, creator_character_id, target_character_id, state, guild_id
                FROM guild_create_permits
                WHERE creator_character_id = ?
                  AND target_character_id = ?
                  AND state = 'pending'
                ORDER BY permit_id DESC
                LIMIT 1
                """,
                (creator_id, target_id),
            ).fetchone()
            if existing is not None:
                return self._permit_from_row(existing), "ok"

            # The local UI has one visible invite slot. Replacing pending work
            # prevents a switched character from accepting an ambiguous invite.
            conn.execute(
                """
                UPDATE guild_create_permits
                SET state = 'cancelled', updated_at = CURRENT_TIMESTAMP
                WHERE state = 'pending'
                  AND (creator_character_id = ? OR target_character_id = ?)
                """,
                (creator_id, target_id),
            )
            cursor = conn.execute(
                """
                INSERT INTO guild_create_permits
                    (creator_character_id, target_character_id, state)
                VALUES (?, ?, 'pending')
                """,
                (creator_id, target_id),
            )
            permit_id = int(cursor.lastrowid)


        return GuildCreatePermit(
            permit_id=permit_id,
            creator_character_id=creator_id,
            target_character_id=target_id,
            state="pending",
            guild_id=None,
        ), "ok"

    def accept_create_permit_and_create_guild(
        self,
        target_character_id: int,
    ) -> tuple[Optional[GuildRecord], Optional[GuildCreatePermit], str]:
        """Accept the target's pending invite and atomically create the guild.

        The local single-player path completes creation at acceptance, because
        switching to the helper character tears down the creator's waiting UI.
        """

        target_id = int(target_character_id)
        if target_id <= 0:
            return None, None, "invalid_target"

        self._ensure_schema()
        try:
            with self._write_db() as conn:
                row = conn.execute(
                    """
                    SELECT p.permit_id, p.creator_character_id, p.target_character_id,
                           p.state, p.guild_id, d.display_name, d.normalized_name
                    FROM guild_create_permits AS p
                    LEFT JOIN guild_create_drafts AS d
                      ON d.creator_character_id = p.creator_character_id
                    WHERE p.target_character_id = ? AND p.state = 'pending'
                    ORDER BY p.permit_id DESC
                    LIMIT 1
                    """,
                    (target_id,),
                ).fetchone()
                if row is None:
                    return None, None, "permit_missing"

                creator_id = int(row["creator_character_id"])
                visible_name = str(row["display_name"] or "")
                normalized_name = str(row["normalized_name"] or "")
                if not visible_name or not normalized_name:
                    return None, None, "missing_guild_name"
                if not self._character_is_alive_tx(conn, creator_id):
                    return None, None, "creator_missing"
                if not self._character_is_alive_tx(conn, target_id):
                    return None, None, "target_missing"
                if self._character_has_guild_tx(conn, creator_id):
                    return None, None, "creator_has_guild"
                if self._character_has_guild_tx(conn, target_id):
                    return None, None, "target_has_guild"
                if not (self._guild_rejoin_allowed_tx(conn, creator_id)
                        and self._guild_rejoin_allowed_tx(conn, target_id)):

                    return None, None, "guild_rejoin_cooldown"
                if conn.execute(
                    "SELECT 1 FROM guilds WHERE normalized_name = ? LIMIT 1",
                    (normalized_name,),
                ).fetchone() is not None:

                    return None, None, "guild_name_taken"

                cursor = conn.execute(
                    """
                    INSERT INTO guilds (display_name, normalized_name, leader_character_id)
                    VALUES (?, ?, ?)
                    """,
                    (visible_name, normalized_name, creator_id),
                )
                guild_id = int(cursor.lastrowid)
                conn.execute(
                    """
                    INSERT INTO guild_members (guild_id, character_id, member_role)
                    VALUES (?, ?, 0), (?, ?, 1)
                    """,
                    (guild_id, creator_id, guild_id, target_id),
                )
                conn.execute(
                    """
                    UPDATE guild_create_permits
                    SET state = 'created', guild_id = ?,
                        target_created_notified = 0,
                        creator_created_notified = 0,
                        updated_at = CURRENT_TIMESTAMP
                    WHERE permit_id = ? AND state = 'pending'
                    """,
                    (guild_id, int(row["permit_id"])),
                )

        except Exception as error:
            if not self._is_integrity_error(error):
                raise
            return None, None, "guild_name_taken_or_member_exists"

        guild = GuildRecord(
            guild_id=guild_id,
            display_name=visible_name,
            normalized_name=normalized_name,
            leader_character_id=creator_id,
        )
        permit = GuildCreatePermit(
            permit_id=int(row["permit_id"]),
            creator_character_id=creator_id,
            target_character_id=target_id,
            state="created",
            guild_id=guild_id,
        )
        return guild, permit, "ok"

    def cancel_create_permit(self, permit_id: int) -> bool:
        """Cancel a pending permit that could not complete its local flow."""

        pid = int(permit_id)
        if pid <= 0:
            return False
        self._ensure_schema()
        with self._write_db() as conn:
            cursor = conn.execute(
                """
                UPDATE guild_create_permits
                SET state = 'cancelled', updated_at = CURRENT_TIMESTAMP
                WHERE permit_id = ? AND state = 'pending'
                """,
                (pid,),
            )

        return cursor.rowcount == 1

    def has_pending_create_permit_for_target(self, character_id: int) -> bool:
        """Return whether this selected helper character has one invite to show."""

        cid = int(character_id)
        if cid <= 0:
            return False
        self._ensure_schema()
        with self._read_db() as conn:
            row = conn.execute(
                """
                SELECT 1
                FROM guild_create_permits
                WHERE target_character_id = ? AND state = 'pending'
                LIMIT 1
                """,
                (cid,),
            ).fetchone()
        return row is not None

    def pending_create_notices(self, character_id: int) -> list[GuildCreateNotice]:
        """Return unconsumed local guild-create completion notices."""

        cid = int(character_id)
        if cid <= 0:
            return []
        self._ensure_schema()
        with self._read_db() as conn:
            rows = conn.execute(
                """
                SELECT permit_id, creator_character_id, target_character_id, guild_id
                FROM guild_create_permits
                WHERE state = 'created'
                  AND guild_id IN (SELECT guild_id FROM guilds)
                  AND (
                    (creator_character_id = ? AND creator_created_notified = 0)
                    OR (target_character_id = ? AND target_created_notified = 0)
                  )
                ORDER BY permit_id
                """,
                (cid, cid),
            ).fetchall()
        return [
            GuildCreateNotice(
                permit_id=int(row["permit_id"]),
                character_id=cid,
                guild_id=int(row["guild_id"]),
            )
            for row in rows
        ]

    def mark_create_notice_delivered(self, permit_id: int, character_id: int) -> bool:
        """Mark a successfully queued S0/0047 delivery for its recipient."""

        pid = int(permit_id)
        cid = int(character_id)
        if pid <= 0 or cid <= 0:
            return False
        self._ensure_schema()
        with self._write_db() as conn:
            cursor = conn.execute(
                """
                UPDATE guild_create_permits
                SET target_created_notified = CASE
                        WHEN target_character_id = ? THEN 1 ELSE target_created_notified END,
                    creator_created_notified = CASE
                        WHEN creator_character_id = ? THEN 1 ELSE creator_created_notified END,
                    updated_at = CURRENT_TIMESTAMP
                WHERE permit_id = ? AND state = 'created'
                  AND (target_character_id = ? OR creator_character_id = ?)
                """,
                (cid, cid, pid, cid, cid),
            )
            if self._mysql_backend is not None and cursor.rowcount == 0:
                # A repeated delivery can match an already-notified row
                # without changing a value within the same clock tick.
                return conn.execute(
                    """SELECT 1 FROM guild_create_permits
                       WHERE permit_id=? AND state='created'
                         AND (target_character_id=? OR creator_character_id=?)""",
                    (pid, cid, cid),
                ).fetchone() is not None

        return cursor.rowcount == 1

    def list_guild_member_ids(self, guild_id: int) -> list[int]:
        """Return guild member character ids in the stored role order."""

        gid = int(guild_id)
        if gid <= 0:
            return []
        self._ensure_schema()
        with self._read_db() as conn:
            rows = conn.execute(
                """
                SELECT character_id
                FROM guild_members
                WHERE guild_id = ?
                ORDER BY member_role, character_id
                """,
                (gid,),
            ).fetchall()
        return [int(row["character_id"]) for row in rows]
