"""Settle the PVF's character-specific festival package rewards at checkout."""

from collections import defaultdict
from dataclasses import dataclass
from datetime import date, datetime, timedelta, timezone
from functools import lru_cache
import sqlite3

from game.character.item_metadata import resolve_item_metadata
from game.mail_store import ITEM_ID_BASE, MailError
from game.native_mailbox import store_for
from game.shop.festival_calendar import CALENDAR_ACTIVITIES
from game.shop.cerashop_index import CERASHOP_BONUS_PATH, _decode_reader_tokens, pvf_runtime

FESTIVAL_CALENDAR_PATH = "etc/codex_festival_calendar.etc"
BEIJING = timezone(timedelta(hours=8))


@dataclass(frozen=True)
class Festival:
    event_id: int
    title: str
    tiers: tuple[tuple[int, int, int], ...]
    repeat: tuple[int, int, int] | None


class FestivalCheckoutRejected(Exception):
    """The purchase or its reward mail could not settle."""


SCHEMA = """CREATE TABLE IF NOT EXISTS shop_festival_character_purchase_totals (
    character_id INTEGER NOT NULL,
    festival_id INTEGER NOT NULL,
    purchased INTEGER NOT NULL CHECK (purchased > 0),
    PRIMARY KEY (character_id, festival_id),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
)"""


def _rows(tokens, label, width):
    tag = f"[{label}]"
    if tag not in tokens:
        return ()
    left = tokens.index(tag) + 1
    right = tokens.index(f"[/{label}]", left)
    if (right - left) % width:
        raise ValueError(f"Malformed festival table {label}")
    return tuple(tokens[offset:offset + width] for offset in range(left, right, width))


def parse_festival_rules(tokens):
    periods = {}
    tiers = defaultdict(list)
    for event, threshold, item_id, amount in _rows(tokens, "private festival rewards", 4):
        event, threshold, item_id, amount = map(int, (event, threshold, item_id, amount))
        if min(event, threshold, item_id, amount) <= 0:
            raise ValueError("Invalid festival reward")
        tiers[event].append((threshold, item_id, amount))

    for event, title, threshold, item_id, amount in _rows(tokens, "private festival periods", 5):
        event, threshold, item_id, amount = map(int, (event, threshold, item_id, amount))
        title = title.strip("\x60")
        if event <= 0 or event in periods or not title:
            raise ValueError("Invalid or duplicate festival period")
        if (threshold, item_id, amount) != (0, 0, 0) and min(threshold, item_id, amount) <= 0:
            raise ValueError("Invalid repeating festival reward")
        rewards = tuple(sorted(tiers.pop(event, ())))
        if len({cutoff for cutoff, _, _ in rewards}) != len(rewards):
            raise ValueError("Duplicate festival reward threshold")
        repeat = (threshold, item_id, amount) if threshold else None
        if repeat and rewards and threshold <= rewards[-1][0]:
            raise ValueError("Repeating reward overlaps festival milestones")
        if not rewards and not repeat:
            raise ValueError("Festival has no reward")
        periods[event] = Festival(event, title, rewards, repeat)

    offers = {}
    for sku, event in _rows(tokens, "private festival commodities", 2):
        sku, event = int(sku), int(event)
        if sku <= 0 or sku in offers or event not in periods:
            raise ValueError("Invalid or duplicate festival commodity")
        offers[sku] = periods[event]
    if tiers or {period.event_id for period in offers.values()} != periods.keys():
        raise ValueError("Unlinked festival reward configuration")
    return offers


def parse_festival_dates(tokens):
    windows = {}
    for event, start_text, end_text in _rows(tokens, "festival dates", 3):
        event_id = int(event)
        start, end = date.fromisoformat(start_text), date.fromisoformat(end_text)
        if event_id <= 0 or event_id in windows or end < start:
            raise ValueError("Invalid festival calendar date range")
        windows[event_id] = (start, end)
    return windows


@lru_cache(maxsize=1)
def _festival_configuration():
    reader = pvf_runtime.ensure_shared_reader()
    try:
        tokens = _decode_reader_tokens(reader, CERASHOP_BONUS_PATH)
    except (KeyError, FileNotFoundError):
        return {}, {}
    offers = parse_festival_rules(tokens)
    try:
        windows = parse_festival_dates(_decode_reader_tokens(reader, FESTIVAL_CALENDAR_PATH))
    except KeyError:
        windows = {}
    if windows and set(windows) != {event.event_id for event in offers.values()}:
        raise ValueError("Calendar and checkout have different festival IDs")
    return offers, windows


def festival_calendar_ready():
    offers, _ = _festival_configuration()
    return {offer.event_id for offer in offers.values()} == {
        period for _, period, _ in CALENDAR_ACTIVITIES
    }


def active_festival_offer(commodity_id, now_unix):
    offers, windows = _festival_configuration()
    festival = offers.get(commodity_id)
    if festival is None or festival.event_id not in windows:
        return festival
    start, end = windows[festival.event_id]
    today = datetime.fromtimestamp(now_unix, BEIJING).date()
    return festival if start <= today <= end else None


def festival_progress(repo, session, event_id):
    period = dict((event, period_id) for event, period_id, _ in CALENDAR_ACTIVITIES)[event_id]
    offers, _ = _festival_configuration()
    if not any(offer.event_id == period for offer in offers.values()):
        raise ValueError("Missing festival period")
    account, cid = session.account_id, session.selected_character_id
    with repo.open() as conn:
        owner = conn.execute(
            "SELECT account_id FROM characters WHERE character_id=? AND delete_flag=0", (cid,)
        ).fetchone()
        if not owner or owner[0] != account or not account:
            raise ValueError("Festival character owner mismatch")
        present = getattr(conn, 'dialect', None) == 'mysql' or conn.execute(
            "SELECT 1 FROM sqlite_master WHERE type='table' AND name='shop_festival_character_purchase_totals'"
        ).fetchone()
        row = conn.execute(
            "SELECT purchased FROM shop_festival_character_purchase_totals WHERE character_id=? AND festival_id=?",
            (cid, period),
        ).fetchone() if present else None
    return {"event_id": event_id, "period_id": period, "purchased": row[0] if row else 0}


def earned_rewards(festival, previous, current):
    rewards = [(item_id, amount) for cutoff, item_id, amount in festival.tiers
               if previous < cutoff <= current]
    if festival.repeat is not None:
        cutoff, item_id, amount = festival.repeat
        earned = max(0, current - max(previous, cutoff - 1))
        if earned:
            rewards.append((item_id, earned * amount))
    return rewards


@lru_cache(maxsize=64)
def _festival_reward_names(festival):
    tiers = festival.tiers + ((festival.repeat,) if festival.repeat is not None else ())
    metadata = {item_id: resolve_item_metadata(item_id) for _, item_id, _ in tiers}
    if any(meta.item_kind != "stackable" or not meta.name for meta in metadata.values()):
        raise FestivalCheckoutRejected("festival_mail_item_unavailable")
    return {item_id: meta.name for item_id, meta in metadata.items()}


def _deliver(server, conn, character_id, festival, current, rewards, item_names):
    if not rewards:
        return None
    mail_id = store_for(server).send_mail(
        {"characterId": character_id, "title": f"{festival.title}第{current}套赠礼",
         "body": "本角色累计购买奖励，请查收附件。"},
        conn,
    )
    if mail_id >= ITEM_ID_BASE:
        raise FestivalCheckoutRejected("festival_mail_id_overflow")
    for position, (item_id, amount) in enumerate(rewards):
        if not 0 < amount <= 0xFFFFFFFF:
            raise FestivalCheckoutRejected("festival_mail_quantity_out_of_range")
        attachment = conn.execute(
            "INSERT INTO gmkit_mail_items(mail_id,position,item_id,quantity,item_name) VALUES(?,?,?,?,?)",
            (mail_id, position, item_id, amount, item_names[item_id]),
        )
        if attachment.lastrowid >= ITEM_ID_BASE:
            raise FestivalCheckoutRejected("festival_attachment_id_overflow")
    return mail_id


def settle_festival_purchase(repo, server, operation, *, festival, units, **purchase):
    # CN counts one paid package per cart line, independently of its contents.
    if units != 1:
        return False, "festival_invalid_purchase_quantity", {}
    database_errors = (MailError, sqlite3.Error)
    if getattr(repo, "mysql_backend", None) is not None:
        from pymysql import MySQLError
        database_errors += (MySQLError,)
    try:
        item_names = _festival_reward_names(festival)
        with repo.inventory_transaction_scope() as conn:
            bought, note, detail = operation(**purchase)
            if not bought:
                raise FestivalCheckoutRejected(note)
            if getattr(conn, 'dialect', None) != 'mysql':
                conn.execute(SCHEMA)
            character_id = int(purchase["character_id"])
            row = conn.execute(
                "SELECT purchased FROM shop_festival_character_purchase_totals WHERE character_id=? AND festival_id=?",
                (character_id, festival.event_id),
            ).fetchone()
            previous = int(row[0]) if row else 0
            current = previous + units
            mail_id = _deliver(server, conn, character_id, festival, current,
                               earned_rewards(festival, previous, current), item_names)
            if row is None:
                conn.execute(
                    "INSERT INTO shop_festival_character_purchase_totals (character_id,festival_id,purchased) VALUES (?,?,?)",
                    (character_id, festival.event_id, current),
                )
            else:
                conn.execute(
                    "UPDATE shop_festival_character_purchase_totals SET purchased=? WHERE character_id=? AND festival_id=?",
                    (current, character_id, festival.event_id),
                )
            detail["festival_purchase_total"] = current
            if mail_id is not None:
                detail["festival_mail_id"] = mail_id
            return True, note, detail
    except FestivalCheckoutRejected as exc:
        return False, str(exc), {}
    except database_errors as exc:
        return False, f"festival_reward_settlement_failed:{type(exc).__name__}", {}
