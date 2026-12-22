"""Adventure Group raid exchange on the existing authenticated shop operation."""
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from time import time
import os

from game.character.character_db import _AdventureFeatureTransactionReject
from game.character.cn2018_shop import ShopRejected
from game.character.item_metadata import resolve_item_metadata
from game.quest.adventure_season1 import record_game_actions
from game.shop.purchase_limits import SCHEMA as PURCHASE_SCHEMA, reservation

FATE = 10304529
FIRST_REQUEST = 0x60000000
SNAPSHOT = 0x7FCF0310
PRICE_SNAPSHOT = SNAPSHOT + 0x90
FATE_INVITATION_BOX = 990027204
FATE_CHARACTER_LIMIT = 12


@dataclass(frozen=True)
class Offer:
    item: int
    cost: int = 0
    material: int = FATE
    extra_materials: tuple[tuple[int, int], ...] = ()
    gold: int = 0
    channel: int = 0

    @property
    def materials(self):
        if self.cost:
            return ((self.material, self.cost), *self.extra_materials)
        return self.extra_materials


# Preserve the request numbers used by the other shops. Inactive positions
# reject legacy requests from the previous nine-slot 90US implementation.
OFFERS = (Offer(FATE_INVITATION_BOX, 40),) + (None,) * 8

# The first nine request slots are kept for the trophy catalog.
RETURNS = (
    Offer(10303739, 1, 10094738), Offer(10304574, 1, 10304573), Offer(10303741, 1, 10096834),
    Offer(10304847, 1, 10304375), Offer(10304848, 1, 10304376), Offer(10303771, 1, 10096047),
    Offer(10303776, 1, 10096048), Offer(10303777, 1, 10096049), Offer(10303778, 1, 10096050),
    Offer(10303779, 1, 10096051), Offer(10303780, 1, 10096052), Offer(490009827, 1, 10304471),
    Offer(490009828, 1, 10304472), Offer(490009829, 1, 10304473),
)
LEGACY_INGREDIENTS = frozenset({10304573, 10304375, 10304376, 10304471, 10304472, 10304473})
MAIN_OFFERS = (
    Offer(10162064, 50, 3341, channel=23),
    Offer(10095702, 120, 10093974),
    Offer(10094063, 4, 10093974),
    Offer(10096834, 3, 10093974),
    Offer(10094738, 4, 10095702),
    Offer(10304374, 20, 10095702),
    Offer(10304375, 10, 10095702),
    Offer(10304376, 10, 10095702),
    Offer(10304378, 30, 10093974),
    Offer(10304377, 30, 10093974),
    Offer(10304510, 405, 10093971),
    Offer(10162065, 5, 10158964, extra_materials=((10099829, 10),), channel=32),
    Offer(10159623, 5, 10159143),
    Offer(10304384, 10, 10158964),
    Offer(10304379, gold=1000000),
    Offer(10304381, gold=1000000),
    Offer(10304380, gold=1000000),
    Offer(10304383, gold=1000000),
    Offer(10304382, gold=1000000),
    Offer(100344527, 100, 10159623, gold=2500000),
    Offer(100390011, 100, 10159623, gold=2500000),
    Offer(100352839, 100, 10159623, gold=2500000),
    Offer(10304511, 950, 10159142),
    Offer(10159168, 40, 10159623),
    Offer(10159184, 75, 10159623),
    Offer(10159809, 500, 10159142),
    Offer(10159814, 50, 10159623),
    Offer(10305894, 21, 10159623),
)

# These newly restored items have no other 90US vendor.
NEW_CATALOG_ITEMS = frozenset((
    10304374,
    10304378,
    10304377,
    10304510,
    10304384,
    10304379,
    10304381,
    10304380,
    10304383,
    10304382,
    10304511,
    10305894,
))

REQUESTS = OFFERS + RETURNS + MAIN_OFFERS
MATERIAL_IDS = tuple(sorted({material for offer in REQUESTS if offer is not None for material, _ in offer.materials}))
EXCLUSIVE_ITEMS = (
    frozenset({FATE, FATE_INVITATION_BOX, 10304528, 990027201, 990027202, 990027203, 990027211, 990027212, 990027213, *(o.item for o in RETURNS)})
    | LEGACY_INGREDIENTS | NEW_CATALOG_ITEMS
)



def enabled():
    return os.environ.get("USDOF_ADVENTURE_RAID_SHOP", os.environ.get("USDOF_CN2018_SHOP")) == "1"


def is_request(item):
    return FIRST_REQUEST <= item < FIRST_REQUEST + len(REQUESTS)


def _metadata(item, *, material=False):
    metadata = resolve_item_metadata(item)
    kinds = ("stackable",) if material else ("stackable", "equipment")
    if metadata.source_path and metadata.item_kind in kinds and metadata.inventory_list_type() == 0:
        return metadata
    return None


def fate_metadata():
    metadata = _metadata(FATE)
    return metadata if metadata is not None and metadata.inventory_list_type() == 0 else None


def _week_key(now):
    day = (datetime.fromtimestamp(now, timezone(timedelta(hours=8))) - timedelta(hours=6)).date()
    return (day - timedelta(days=(day.weekday()-3) % 7)).isoformat()


def _fate_state(repo, character, week):
    from game.raid.ledger import FATE_WEEKLY_LIMIT

    with repo.open() as conn:
        if getattr(conn, "dialect", None) == "mysql":
            tables = conn.execute(
                "SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() "
                "AND TABLE_TYPE='BASE TABLE' AND TABLE_NAME IN ('raid_fate_weekly','shop_purchase_counts')"
            )
        else:
            tables = conn.execute(
                "SELECT name FROM sqlite_master WHERE type='table' AND name IN ('raid_fate_weekly','shop_purchase_counts')"
            )
        exists = {name for (name,) in tables}
        earned = conn.execute(
            "SELECT weekly.quantity FROM characters AS c JOIN raid_fate_weekly AS weekly ON weekly.account_id=c.account_id "
            "WHERE c.character_id=? AND c.delete_flag=0 AND weekly.week_start=?", (character,week)
        ).fetchone() if "raid_fate_weekly" in exists else None
        used = _fate_box_count(conn, character, week) if "shop_purchase_counts" in exists else 0
    return int(earned[0]) if earned else 0, FATE_WEEKLY_LIMIT, used


def _fate_box_count(conn, character, week):
    row = conn.execute(
        "SELECT purchase_count FROM shop_purchase_counts WHERE scope='character' AND owner_id=? AND item_id=? "
        "AND period_kind='weekly' AND period_key=?", (character,FATE_INVITATION_BOX,"raid-fate:"+week)
    ).fetchone()
    return int(row[0]) if row else 0


def snapshot_rows(repo, character, channel=0):
    if not enabled() or not fate_metadata():
        return ()
    balances = repo.count_inventory_items_by_template(character, list_type=0, item_ids=MATERIAL_IDS)
    have_gold, _, wallet = repo.get_account_wallet(character)
    gold = wallet["gold"] if have_gold else 0
    earned, week_limit, box_used = _fate_state(repo, character, _week_key(time()))

    def available(offer):
        return (
            offer is not None
            and (offer.item != FATE_INVITATION_BOX or box_used < FATE_CHARACTER_LIMIT)
            and (not offer.channel or offer.channel == channel) and gold >= offer.gold
            and _metadata(offer.item) is not None
            and all(_metadata(item, material=True) is not None and balances.get(item, 0) >= quantity
                    for item, quantity in offer.materials)
        )

    return ((SNAPSHOT, 1), (SNAPSHOT + 1, min(balances.get(FATE, 0), 0xFFFFFFFF)),
            (SNAPSHOT + 128, int(channel or 0)),
            *((SNAPSHOT + 2 + index, int(available(offer))) for index, offer in enumerate(REQUESTS)),
            (PRICE_SNAPSHOT, 1), (PRICE_SNAPSHOT + 1, min(max(0, gold), 0xFFFFFFFF)),
            (PRICE_SNAPSHOT + 0x30, earned), (PRICE_SNAPSHOT + 0x31, week_limit),
            (PRICE_SNAPSHOT + 0x32, box_used), (PRICE_SNAPSHOT + 0x33, FATE_CHARACTER_LIMIT),
            *((PRICE_SNAPSHOT + 2 + index, min(max(0, balances.get(item, 0)), 0xFFFFFFFF))
              for index, item in enumerate(MATERIAL_IDS)))


def buy(repo, account, character, key, quantity, request_id, now, *, channel=0):
    if not enabled() or not is_request(key) or quantity != 1 or not 0 < request_id <= 0xFFFFFFFF:
        raise ShopRejected("raid_shop_request_unavailable")
    offer = REQUESTS[key - FIRST_REQUEST]
    if offer is None:
        raise ShopRejected("raid_shop_item_unavailable")
    metadata = _metadata(offer.item)
    if not metadata or any(_metadata(material, material=True) is None for material, _ in offer.materials):
        raise ShopRejected("raid_shop_item_unavailable")
    with repo.inventory_transaction_scope() as conn:
        mysql = getattr(conn, "dialect", None) == "mysql"
        owner = conn.execute(
            "SELECT 1 FROM characters WHERE character_id=? AND account_id=? AND delete_flag=0",
            (character, account),
        ).fetchone()
        if owner is None:
            raise ShopRejected("raid_shop_character_unavailable")
        receipt = conn.execute(
            "SELECT character_id,item_id,quantity FROM account_cn2018_shop_receipts WHERE account_id=? AND request_id=?",
            (account, request_id),
        ).fetchone()
        if receipt is not None:
            if tuple(receipt) != (character, key, quantity):
                raise ShopRejected("request_id_conflict")
            return False
        trophy_box = offer.item == FATE_INVITATION_BOX
        if trophy_box:
            if not mysql:
                conn.execute(PURCHASE_SCHEMA)
            week = _week_key(now)
            bought = _fate_box_count(conn, character, week)
            if bought >= FATE_CHARACTER_LIMIT:
                raise ShopRejected("raid_shop_purchase_limit")
        if offer.channel and channel != offer.channel:
            raise ShopRejected("raid_shop_requires_raid_channel")
        with reservation(repo, character, metadata, quantity, now=now) as quota:
            if not quota.allowed:
                raise ShopRejected("raid_shop_purchase_limit")
            for material, cost in offer.materials:
                paid, _note, _detail = repo.consume_inventory_by_template(character, material, cost, list_type=0)
                if not paid:
                    raise ShopRejected("raid_shop_currency_insufficient")
            if offer.gold and not repo.spend_wallet_gold(character, offer.gold)[0]:
                raise ShopRejected("raid_shop_gold_insufficient")
            if metadata.item_kind == "equipment":
                granted, reason, _ = repo.grant_inventory_item(
                    character, offer.item, quantity, metadata=metadata, require_full_capacity=True,
                )
                if not granted:
                    raise ShopRejected(reason)
            else:
                try:
                    repo._grant_adventure_feature_item_tx(
                        conn, character_id=character, item_id=offer.item, count=quantity,
                        metadata=metadata, now_unix=now,
                    )
                except _AdventureFeatureTransactionReject as exc:
                    raise ShopRejected(exc.reason) from None
            quota.commit()
        if trophy_box:
            insert = ("INSERT INTO shop_purchase_counts(scope,owner_id,item_id,period_kind,period_key,purchase_count) "
                      "VALUES('character',?,?,'weekly',?,?)")
            count = bought + 1
            parameters = (character, FATE_INVITATION_BOX, "raid-fate:" + week, count)
            if mysql:
                conn.execute(insert + " ON DUPLICATE KEY UPDATE purchase_count=?", (*parameters, count))
            else:
                conn.execute(insert + " ON CONFLICT(scope,owner_id,item_id,period_kind,period_key) "
                             "DO UPDATE SET purchase_count=excluded.purchase_count", parameters)
        if any(material == FATE for material, _ in offer.materials):
            record_game_actions(conn, account, "raid_fate_spent", (f"raid-shop:{request_id}",), now=now)
        conn.execute(
            "INSERT INTO account_cn2018_shop_receipts(account_id,request_id,character_id,item_id,quantity) VALUES (?,?,?,?,?)",
            (account, request_id, character, key, quantity),
        )
    return True
