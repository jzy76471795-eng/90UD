"""Native checkout/opening level checks for the three original CN daily gift tiers."""
from __future__ import annotations

import logging
import sqlite3


_PACK_FLOOR = 50_065_101
_LEVELS = ((40, 59), (60, 79), (80, 84))
_JOB_COUNT = 13
_LOG = logging.getLogger(__name__)
_SETTLEMENT_ERRORS = (sqlite3.Error, OSError, RuntimeError, ValueError)
try:
    from pymysql import MySQLError
except ImportError:
    pass
else:
    _SETTLEMENT_ERRORS += (MySQLError,)


class DailyGiftRejected(ValueError):
    pass


def daily_gift_level_range(item_id: int) -> tuple[int, int] | None:
    index = int(item_id) - _PACK_FLOOR
    if 0 <= index < len(_LEVELS) * _JOB_COUNT:
        return _LEVELS[index // _JOB_COUNT]
    return None


def settle_daily_gift(repo, settle, *, daily_gift_item_id: int, character_id: int, **kwargs):
    limits = daily_gift_level_range(daily_gift_item_id)
    if limits is None:
        return settle(character_id=character_id, **kwargs)
    low, high = limits
    try:
        with repo.inventory_transaction_scope() as conn:
            row = conn.execute(
                "SELECT level FROM characters WHERE character_id = ? AND account_id = ? "
                "AND delete_flag = 0",
                (int(character_id), int(kwargs["account_id"])),
            ).fetchone()
            if row is None:
                raise DailyGiftRejected("daily_gift_character_missing")
            level = int(row["level"])
            if not low <= level <= high:
                raise DailyGiftRejected(f"daily_gift_level_restricted level={level} range={low}-{high}")
            ok, note, detail = settle(character_id=character_id, **kwargs)
            if not ok:
                raise DailyGiftRejected(note)
            return ok, note, detail
    except DailyGiftRejected as exc:
        return False, str(exc), {}
    except _SETTLEMENT_ERRORS:
        _LOG.exception("Daily gift settlement failed for character %s", character_id)
        return False, "daily_gift_settlement_failed", {}
