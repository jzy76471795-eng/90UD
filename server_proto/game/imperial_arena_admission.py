"""Account roster and daily admission for the 90US arena integration."""

from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from uuid import uuid4

from game.imperial_arena_select import ARENA_DUNGEONS

ENTRY_FEE_GOLD = 150_000
SERVICE_DAY_SHIFT = timedelta(hours=2)
EPOCH = datetime(1970, 1, 1, tzinfo=timezone.utc)


class AdmissionDenied(ValueError):
    """The roster, day or wallet changed before admission."""


@dataclass(frozen=True)
class Admission:
    service_day: int
    dungeon_id: int
    roster: tuple[int, int]
    run_id: str
    charged: int
    gold_remaining: int | None


def service_day_id(now: datetime) -> int:
    if now.utcoffset() is None:
        raise ValueError("arena_time_requires_offset")
    return (now.astimezone(timezone.utc) + SERVICE_DAY_SHIFT - EPOCH).days


def _ensure_schema(conn):
    if getattr(conn, "dialect", None) == "mysql":
        return
    conn.execute(
        """CREATE TABLE IF NOT EXISTS imperial_arena_rosters (
            account_id INTEGER PRIMARY KEY REFERENCES accounts(account_id) ON DELETE CASCADE,
            first_character_id INTEGER NOT NULL REFERENCES characters(character_id) ON DELETE CASCADE,
            second_character_id INTEGER NOT NULL REFERENCES characters(character_id) ON DELETE CASCADE,
            CHECK (first_character_id <> second_character_id)
        )"""
    )
    conn.execute(
        """CREATE TABLE IF NOT EXISTS imperial_arena_paid_days (
            account_id INTEGER NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
            service_day INTEGER NOT NULL,
            dungeon_id INTEGER NOT NULL CHECK (dungeon_id IN (320, 336)),
            configuration_sha256 TEXT NOT NULL,
            payer_character_id INTEGER NOT NULL,
            gold_charged INTEGER NOT NULL CHECK (gold_charged > 0),
            PRIMARY KEY (account_id, service_day)
        ) WITHOUT ROWID"""
    )
    conn.execute(
        """CREATE TABLE IF NOT EXISTS imperial_arena_active_runs (
            account_id INTEGER PRIMARY KEY,
            service_day INTEGER NOT NULL,
            dungeon_id INTEGER NOT NULL CHECK (dungeon_id IN (320, 336)),
            run_id TEXT NOT NULL CHECK (length(run_id)=32),
            recipient_character_id INTEGER NOT NULL,
            first_character_id INTEGER NOT NULL,
            second_character_id INTEGER NOT NULL,
            FOREIGN KEY (account_id,service_day)
                REFERENCES imperial_arena_paid_days(account_id,service_day)
                ON DELETE CASCADE,
            CHECK (first_character_id <> second_character_id),
            CHECK (recipient_character_id IN (first_character_id,second_character_id))
        )"""
    )


def _validate_roster(
    conn, account_id: int, current_character_id: int, roster: tuple[int, int],
    minimum_level: int,
):
    if len(roster) != 2 or roster[0] == roster[1] or current_character_id not in roster:
        raise AdmissionDenied("arena_requires_two_distinct_characters")
    eligible = conn.execute(
        "SELECT COUNT(*) FROM characters "
        "WHERE account_id=? AND delete_flag=0 AND level>=? "
        "AND character_id IN (?,?)",
        (account_id, minimum_level, *roster),
    ).fetchone()[0]
    if eligible != 2:
        raise AdmissionDenied("arena_roster_contains_ineligible_character")


def save_roster(
    repo, account_id: int, current_character_id: int, roster: tuple[int, int],
    *, minimum_level: int,
):
    """Register the chosen pair after validating both against the owned roster."""
    with repo.inventory_transaction_scope() as conn:
        _ensure_schema(conn)
        _validate_roster(conn, account_id, current_character_id, roster, minimum_level)
        mysql = getattr(conn, "dialect", None) == "mysql"
        conflict = "AS incoming ON DUPLICATE KEY UPDATE" if mysql else "ON CONFLICT(account_id) DO UPDATE SET"
        values = "incoming" if mysql else "excluded"
        conn.execute(
            "INSERT INTO imperial_arena_rosters (account_id,first_character_id,second_character_id) VALUES (?,?,?) "
            f"{conflict} first_character_id={values}.first_character_id, second_character_id={values}.second_character_id",
            (account_id, *roster),
        )


def _ticket_key(dungeon_id: int, configuration_sha256: str, now: datetime):
    if dungeon_id not in ARENA_DUNGEONS:
        raise AdmissionDenied("arena_mode_unavailable")
    signature = configuration_sha256.lower()
    if len(signature) != 64 or any(char not in "0123456789abcdef" for char in signature):
        raise ValueError("arena_configuration_requires_sha256")
    return service_day_id(now), signature


def _registered_roster(conn, account_id):
    selected = conn.execute(
        "SELECT first_character_id,second_character_id "
        "FROM imperial_arena_rosters WHERE account_id=?",
        (account_id,),
    ).fetchone()
    if selected is None:
        raise AdmissionDenied("arena_roster_not_registered")
    return tuple(selected)


def _reserve_day(conn, repo, account_id, character_id, day, dungeon_id, signature, *, paid_only):
    last = conn.execute(
        "SELECT service_day,dungeon_id,configuration_sha256 "
        "FROM imperial_arena_paid_days WHERE account_id=? "
        "ORDER BY service_day DESC LIMIT 1",
        (account_id,),
    ).fetchone()
    if last is not None and last[0] > day:
        raise AdmissionDenied("arena_service_day_went_back")
    if last is not None and last[0] == day:
        if last[1] != dungeon_id:
            raise AdmissionDenied("arena_daily_mode_locked")
        if last[2] != signature:
            raise AdmissionDenied("arena_daily_configuration_changed")
        return 0, None
    if paid_only:
        raise AdmissionDenied("arena_current_day_unpaid")
    spent, reason, balance = repo.spend_wallet_gold(character_id, ENTRY_FEE_GOLD)
    if not spent:
        if reason.startswith("insufficient "):
            raise AdmissionDenied("arena_wallet_gold_insufficient")
        raise AdmissionDenied("arena_wallet_unavailable")
    conn.execute(
        "INSERT INTO imperial_arena_paid_days VALUES (?,?,?,?,?,?)",
        (account_id, day, dungeon_id, signature, character_id, ENTRY_FEE_GOLD),
    )
    return ENTRY_FEE_GOLD, balance


def reserve_ticket(
    repo, account_id: int, current_character_id: int, dungeon_id: int, *,
    minimum_level: int, configuration_sha256: str, now: datetime,
) -> tuple[int, int | None]:
    """Buy or reuse today's ticket without creating a dungeon run."""
    day, signature = _ticket_key(dungeon_id, configuration_sha256, now)
    with repo.inventory_transaction_scope() as conn:
        _ensure_schema(conn)
        roster = _registered_roster(conn, account_id)
        _validate_roster(conn, account_id, current_character_id, roster, minimum_level)
        return _reserve_day(
            conn, repo, account_id, current_character_id, day, dungeon_id, signature, paid_only=False,
        )


def admit_prepared(
    repo, account_id: int, current_character_id: int, prepared_roster: tuple[int, int],
    dungeon_id: int, *, minimum_level: int, configuration_sha256: str,
    now: datetime, paid_only: bool = False,
) -> Admission:
    """Admit an already prepared room plan using one wallet and eligibility commit."""
    day, signature = _ticket_key(dungeon_id, configuration_sha256, now)
    run_id = uuid4().hex
    with repo.inventory_transaction_scope() as conn:
        _ensure_schema(conn)
        if _registered_roster(conn, account_id) != prepared_roster:
            raise AdmissionDenied("arena_roster_changed")
        _validate_roster(conn, account_id, current_character_id, prepared_roster, minimum_level)
        charged, balance = _reserve_day(
            conn, repo, account_id, current_character_id, day, dungeon_id, signature, paid_only=paid_only,
        )
        mysql = getattr(conn, "dialect", None) == "mysql"
        conflict = "AS incoming ON DUPLICATE KEY UPDATE" if mysql else "ON CONFLICT(account_id) DO UPDATE SET"
        values = "incoming" if mysql else "excluded"
        conn.execute(
            "INSERT INTO imperial_arena_active_runs VALUES (?,?,?,?,?,?,?) "
            f"{conflict} service_day={values}.service_day, dungeon_id={values}.dungeon_id, run_id={values}.run_id, "
            f"recipient_character_id={values}.recipient_character_id, first_character_id={values}.first_character_id, "
            f"second_character_id={values}.second_character_id",
            (account_id, day, dungeon_id, run_id, current_character_id, *prepared_roster),
        )
        return Admission(day, dungeon_id, prepared_roster, run_id, charged, balance)
