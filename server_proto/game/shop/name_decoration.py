"""PVF-paired Cera-shop name decorations and character-local timed state."""
from collections.abc import Iterable
from dataclasses import dataclass
import sqlite3
import time
from types import MappingProxyType
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    from game.character.character_db import CharacterRepository
    from game.shop.cerashop_index import CerashopProduct

_SECONDS_PER_DAY = 86400
_MAX_BATCH_CHARACTERS = 256
_SQLITE_INT_MAX = 0x7FFFFFFFFFFFFFFF


@dataclass(frozen=True)
class NameDecorationOffer:
    commodity_id: int
    item_id: int
    days: int
    cera_price: int


# Exact (SKU, item, days, Cera) rows from the verified CN [visual] catalog.
_CATALOG_ROWS = (
    (100615, 2681313, 7, 300),
    (100616, 2681314, 7, 300),
    (100617, 2681315, 7, 300),
    (100618, 2681316, 7, 300),
    (100619, 2681317, 7, 300),
    (100620, 2681313, 30, 600),
    (100621, 2681314, 30, 600),
    (100622, 2681315, 30, 600),
    (100623, 2681316, 30, 600),
    (100624, 2681317, 30, 600),
    (100772, 2681318, 7, 300),
    (100773, 2681319, 7, 300),
    (100774, 2681318, 30, 600),
    (100775, 2681319, 30, 600),
    (100884, 2681320, 7, 300),
    (100885, 2681320, 30, 600),
    (100886, 2681321, 7, 300),
    (100887, 2681321, 30, 600),
    (100903, 2747068, 7, 300),
    (100904, 2747068, 30, 600),
    (100905, 2747069, 7, 300),
    (100906, 2747069, 30, 600),
    (101057, 2747131, 7, 300),
    (101058, 2747131, 30, 600),
    (101059, 2747132, 7, 300),
    (101060, 2747132, 30, 600),
    (101103, 2747330, 7, 300),
    (101104, 2747330, 30, 600),
    (101105, 2747331, 7, 300),
    (101106, 2747331, 30, 600),
    (101403, 2747543, 30, 600),
    (101404, 2747544, 30, 600),
    (101405, 2747545, 30, 600),
    (101406, 2747546, 30, 600),
    (102057, 2747693, 30, 600),
    (102058, 2747694, 30, 600),
    (102059, 2747695, 30, 600),
    (102060, 2747696, 30, 600),
    (102238, 100330498, 30, 600),
    (102239, 100330499, 30, 600),
    (102240, 100330500, 30, 600),
    (102241, 100330501, 30, 600),
)
NAME_DECORATION_OFFERS = MappingProxyType(
    {row[0]: NameDecorationOffer(*row) for row in _CATALOG_ROWS}
)
NAME_DECORATION_ITEM_IDS = frozenset(offer.item_id for offer in NAME_DECORATION_OFFERS.values())


@dataclass(frozen=True)
class NameDecorationState:
    character_id: int
    commodity_id: int
    item_id: int
    expires_at: int


@dataclass(frozen=True)
class NameDecorationPurchase:
    state: NameDecorationState
    cera_before: int
    cera_after: int
    mileage_before: int
    mileage_after: int


def ensure_name_decoration_schema(conn: sqlite3.Connection) -> None:
    """Add the character-local table inside the caller's write scope."""
    conn.execute("""
        CREATE TABLE IF NOT EXISTS character_name_decorations (
            character_id INTEGER PRIMARY KEY
                REFERENCES characters(character_id) ON DELETE CASCADE,
            commodity_id INTEGER NOT NULL CHECK (commodity_id > 0),
            item_id INTEGER NOT NULL CHECK (item_id > 0),
            expires_at INTEGER NOT NULL CHECK (expires_at > 0),
            updated_at INTEGER NOT NULL CHECK (updated_at >= 0)
        )
    """)


def _timestamp(now_unix: int | None) -> int:
    now = int(time.time()) if now_unix is None else int(now_unix)
    if not 0 <= now <= _SQLITE_INT_MAX:
        raise ValueError("name_decoration_invalid_clock")
    return now


def get_active_name_decorations(
    repo: "CharacterRepository", character_ids: Iterable[int], *, now_unix: int | None = None,
) -> list[NameDecorationState]:
    """Return one query of active, non-deleted characters in the bounded request."""
    now = _timestamp(now_unix)
    cids: set[int] = set()
    for index, raw_character_id in enumerate(character_ids):
        if index >= _MAX_BATCH_CHARACTERS:
            raise ValueError("name_decoration_batch_too_large")
        cid = int(raw_character_id)
        if not 0 < cid <= _SQLITE_INT_MAX:
            raise ValueError("name_decoration_invalid_character")
        cids.add(cid)
    if not cids:
        return []
    placeholders = ",".join("?" for _ in cids)
    try:
        with repo.open() as conn:
            rows = conn.execute(
                "SELECT d.character_id, d.commodity_id, d.item_id, d.expires_at "
                "FROM character_name_decorations d JOIN characters c ON c.character_id = d.character_id "
                f"WHERE d.character_id IN ({placeholders}) "
                "AND d.expires_at > ? AND c.delete_flag = 0 ORDER BY d.character_id",
                (*sorted(cids), now),
            ).fetchall()
    except sqlite3.OperationalError as exc:
        if str(exc) == "no such table: character_name_decorations":
            return []
        raise
    return [NameDecorationState(*(int(value) for value in row)) for row in rows]


def get_active_name_decoration(
    repo: "CharacterRepository", character_id: int, *, now_unix: int | None = None,
) -> NameDecorationState | None:
    """Report active state at read time. Legacy databases have no state to report."""
    states = get_active_name_decorations(repo, (character_id,), now_unix=now_unix)
    return states[0] if states else None


def match_name_decoration_offer(product: "CerashopProduct | None") -> NameDecorationOffer | None:
    """Accept a known offer only when the enabled PVF row agrees with its settlement."""
    if product is None:
        return None
    offer = NAME_DECORATION_OFFERS.get(product.commodity_id)
    if (
        offer is None or product.item_id != offer.item_id
        or product.display_item_id not in (0, offer.item_id)
        or product.quantity != 1 or product.raw_quantity != 1
        or product.cera_price != offer.cera_price
        or product.gold_price or product.mileage_price
        or product.avatar_material_id or product.avatar_material_count
    ):
        return None
    return offer


def purchase_name_decoration(
    repo: "CharacterRepository", *, account_id: int, character_id: int,
    offer: NameDecorationOffer, now_unix: int | None = None,
) -> NameDecorationPurchase:
    """Atomically settle Cera, earn ordinary mileage, and set one character decoration."""
    if NAME_DECORATION_OFFERS.get(offer.commodity_id) != offer:
        raise ValueError("name_decoration_offer_unavailable")
    aid, cid = int(account_id), int(character_id)
    now = _timestamp(now_unix)
    with repo.inventory_transaction_scope() as conn:
        owner = conn.execute(
            "SELECT a.cera FROM characters c JOIN accounts a ON a.account_id = c.account_id "
            "WHERE c.character_id = ? AND c.account_id = ? AND c.delete_flag = 0",
            (cid, aid),
        ).fetchone()
        if owner is None:
            raise ValueError("name_decoration_owner_mismatch")
        cera_before = int(owner[0] or 0)
        if cera_before < offer.cera_price:
            raise ValueError("name_decoration_cera_insufficient")
        is_mysql = getattr(conn, "dialect", None) == "mysql"
        if not is_mysql:
            ensure_name_decoration_schema(conn)
        previous = conn.execute(
            "SELECT item_id, expires_at FROM character_name_decorations WHERE character_id = ?",
            (cid,),
        ).fetchone()
        anchor = now
        if previous is not None and int(previous[0]) == offer.item_id:
            anchor = max(now, int(previous[1]))
        expiry = anchor + offer.days * _SECONDS_PER_DAY
        if expiry > _SQLITE_INT_MAX:
            raise ValueError("name_decoration_expiry_overflow")
        mileage = repo._settle_cerashop_cera_and_mileage_tx(conn, aid, offer.cera_price, 0)
        if mileage is None:
            raise RuntimeError("name_decoration_payment_missing")
        upsert = (
            "INSERT INTO character_name_decorations "
            "(character_id, commodity_id, item_id, expires_at, updated_at) VALUES (?, ?, ?, ?, ?) "
        )
        if is_mysql:
            upsert += (
                "AS incoming ON DUPLICATE KEY UPDATE commodity_id = incoming.commodity_id, "
                "item_id = incoming.item_id, expires_at = incoming.expires_at, updated_at = incoming.updated_at"
            )
        else:
            upsert += (
                "ON CONFLICT(character_id) DO UPDATE SET commodity_id = excluded.commodity_id, "
                "item_id = excluded.item_id, expires_at = excluded.expires_at, updated_at = excluded.updated_at"
            )
        conn.execute(upsert, (cid, offer.commodity_id, offer.item_id, expiry, now))
        purchase = (
            "INSERT INTO account_cerashop_purchases "
            "(account_id, commodity_id, purchase_count, first_purchased_at, updated_at) "
            "VALUES (?, ?, 1, ?, ?) "
        )
        if is_mysql:
            purchase += (
                "AS incoming ON DUPLICATE KEY UPDATE "
                "purchase_count = account_cerashop_purchases.purchase_count + 1, "
                "updated_at = incoming.updated_at"
            )
        else:
            purchase += (
                "ON CONFLICT(account_id, commodity_id) DO UPDATE SET "
                "purchase_count = purchase_count + 1, updated_at = excluded.updated_at"
            )
        purchased_at = time.strftime("%Y-%m-%d %H:%M:%S", time.gmtime(now))
        conn.execute(purchase, (aid, offer.commodity_id, purchased_at, purchased_at))
        state = NameDecorationState(cid, offer.commodity_id, offer.item_id, expiry)
        return NameDecorationPurchase(state, cera_before, cera_before - offer.cera_price, *mileage)
