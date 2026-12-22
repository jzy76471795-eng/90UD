"""Cera shop quotes for main inventory and personal/account vault expansion."""
from dataclasses import dataclass
import sqlite3
import time

_SETTLEMENT_ERRORS = (RuntimeError, sqlite3.Error)
try:
    from pymysql import MySQLError
except ImportError:
    pass
else:
    _SETTLEMENT_ERRORS += (MySQLError,)


SECTION = "item mod or ext"


@dataclass(frozen=True)
class Offer:
    item_id: int
    list_type: int
    previous: int
    target: int
    cera: int = 0
    gold: int = 0
    material_count: int = 0


OFFERS = {
    101098: Offer(2660296, 0, 0, 8, cera=500),
    102046: Offer(2660297, 0, 8, 16, cera=1000),
    4031226: Offer(2660296, 0, 0, 8, gold=300_000),
    4031227: Offer(2660297, 0, 8, 16, gold=500_000),
    100534: Offer(2026121511, 12, 8, 16, cera=2000),
    102045: Offer(2026121514, 12, 32, 40, cera=2000),
    102108: Offer(2026121515, 12, 40, 48, cera=2000),
    102316: Offer(2026121516, 12, 48, 56, cera=2500),
    102659: Offer(2026121517, 12, 56, 64, cera=2500),
    103665: Offer(2026121518, 12, 64, 72, cera=3000),
    103666: Offer(2026121519, 12, 72, 80, cera=3000),
}

_PERSONAL_QUOTES = (
    (100063, 50, 200), (100064, 57, 400), (100065, 58, 800),
    (100066, 59, 1600), (100067, 60, 3200), (100068, 61, 5000),
    (100069, 62, 5000), (101062, 2660235, 3000), (101063, 2660236, 3000),
    (103662, 10098631, 5000), (103663, 10098632, 5000), (103664, 10098633, 5000),
)
for index, (sku, item, price) in enumerate(_PERSONAL_QUOTES):
    before = 8 + 16 * index
    OFFERS[sku] = Offer(item, 2, before, before + 16, cera=price)
    display_sku = 2026121561 + index
    OFFERS[display_sku] = Offer(display_sku, 2, before, before + 16, cera=price)

MATERIAL_ID = 3299


def match_offer(product, sku):
    offer = OFFERS.get(sku)
    if (
        offer is None or product is None or product.section != SECTION
        or product.item_id != offer.item_id or product.quantity != 1 or product.raw_quantity != 1
        or product.cera_price != offer.cera or product.gold_price != offer.gold or product.mileage_price
    ):
        raise ValueError("cargo_quote_mismatch")
    return offer


def _spend_material(repo, conn, cid, amount, now):
    rows = conn.execute(
        "SELECT slot_index, item_uid, stack_count FROM character_items "
        "WHERE character_id=? AND list_type=0 AND item_template_id=? "
        "AND item_kind='stackable' AND COALESCE(equipment_lock_id,0)=0 AND COALESCE(sort_lock_flag,0)=0 "
        "AND (expire_time=0 OR expire_time>?) ORDER BY slot_index",
        (cid, MATERIAL_ID, now),
    ).fetchall()
    if sum(count for _, _, count in rows) < amount:
        raise ValueError("cargo_material_insufficient")
    for slot, uid, count in rows:
        take = min(count, amount)
        ok, _, detail = repo.consume_inventory_item(
            cid, list_type=0, slot_index=slot, count=take, reject_locked=True, expected_item_uid=uid,
        )
        if not ok or detail["removed"] != take:
            raise ValueError("cargo_material_changed")
        amount -= take
        if amount == 0:
            return


def purchase(repo, aid, cid, offer, now):
    with repo.inventory_transaction_scope() as conn:
        owner = conn.execute(
            "SELECT c.level,a.cera FROM characters c JOIN accounts a USING (account_id) "
            "WHERE c.account_id=? AND c.character_id=? AND c.delete_flag=0",
            (aid, cid),
        ).fetchone()
        if owner is None:
            raise ValueError("cargo_owner_mismatch")
        level, cera = map(int, owner)
        if offer.list_type == 12:
            current = repo.get_account_cargo_state(aid, ensure_open=False)["selection_key"]
            if current == 0 and level < repo.ACCOUNT_CARGO_MIN_LEVEL:
                raise ValueError("cargo_level_60_required")
        else:
            current = repo.get_container_list_param(cid, offer.list_type)
        if current != offer.previous:
            raise ValueError("cargo_requires_previous_tier")
        if cera < offer.cera:
            raise ValueError("cargo_cera_insufficient")
        if offer.cera:
            before, after = repo._settle_cerashop_cera_and_mileage_tx(conn, aid, offer.cera, 0)
        else:
            before = after = repo.get_account_mileage(aid)
        if offer.gold:
            repo._settle_cerashop_gold_tx(conn, account_id=aid, character_id=cid, cost=offer.gold)
        if offer.material_count:
            _spend_material(repo, conn, cid, offer.material_count, now)
        if offer.list_type == 12:
            ok, note, actual = repo._ensure_account_cargo_state_tx(conn, aid, selection_key=offer.target)
        else:
            ok, note, actual = repo.set_container_list_param(cid, offer.list_type, offer.target)
        if not ok or actual != offer.target:
            raise RuntimeError("cargo_capacity_not_updated " + note)
    return cera-offer.cera,before,after


def purchase_native_account_cargo(repo, aid, cid, *, expected_previous, creating, now):
    from game.character.account_cargo_gold_cap import next_account_cargo_stage

    current = repo.get_account_cargo_state(aid, ensure_open=False)["selection_key"]
    if current != expected_previous or bool(creating) != (current == 0):
        raise ValueError("cargo_requires_previous_tier")
    level_job = repo.get_character_level_job(cid)
    if level_job is None or level_job[0] < repo.ACCOUNT_CARGO_MIN_LEVEL:
        raise ValueError("cargo_level_60_required")
    stage = next_account_cargo_stage(current)
    if stage is None or stage.cash_shop_id >= 0 or (
        bool(stage.gold_cost) == bool(stage.material_count)
    ):
        raise ValueError("cargo_stage_requires_shop")
    if stage.material_count and stage.material_id != MATERIAL_ID:
        raise ValueError("cargo_native_stage_material_mismatch")
    offer = Offer(0, 12, current, stage.selection_key, gold=stage.gold_cost,
                  material_count=stage.material_count)
    return purchase(repo, aid, cid, offer, now)


def handle_native_account_cargo(server, body, *, opcode, session):
    from game.chain_loader import load_chain
    from game.character.payloads import build_account_cargo_item_list, build_item_list_mode0
    from game.character.inventory_item_view import InventoryItemView

    def reject(reason):
        return [server._codec_response(1, opcode, b"\x00\x7b")], f"account_cargo rejected={reason}"

    aid = getattr(session, "account_id", None)
    cid = getattr(session, "selected_character_id", None)
    previous = getattr(session, "account_cargo_quoted_key", None)
    if body or not aid or not cid or getattr(session, "in_dungeon_run", False) or previous is None:
        return reject("request_or_session")

    repo = server._repo()
    try:
        with repo.inventory_transaction_scope():
            purchase_native_account_cargo(
                repo, aid, cid, expected_previous=previous, creating=opcode == 0x0131, now=int(time.time()),
            )
            state = repo.get_account_cargo_state(aid, ensure_open=False)
            cargo_items = [InventoryItemView(row) for row in repo.list_account_cargo_items(aid)]
            bag, bag_capacity = repo.load_main_inventory_snapshot(cid)
            wallet_ok, _, wallet = repo.get_account_wallet(cid)
            if not wallet_ok:
                raise RuntimeError("cargo_wallet_unavailable")
            wallet_payload = load_chain("helper-dungeon_payloads.py").build_wallet_gold_update_000e(wallet["gold"])
            packets = [
                # The native callback increments its current tier before the snapshots arrive.
                server._codec_response(1, opcode, b"\x01"),
                server._codec_response(0, 0x000D, build_account_cargo_item_list(
                    cargo_items, selection_key=state["selection_key"], cargo_gold=state["value32"],
                )),
                server._codec_response(0, 0x000D, build_item_list_mode0(
                    [InventoryItemView(row) for row in bag], list_param16=bag_capacity,
                )),
                server._codec_response(0, 0x000E, wallet_payload),
            ]
    except ValueError as exc:
        return reject(str(exc))
    except _SETTLEMENT_ERRORS:
        return reject("settlement_unavailable")

    session.account_cargo_quoted_key = state["selection_key"]
    return packets, f"account_cargo purchased {previous}->{state['selection_key']}"
