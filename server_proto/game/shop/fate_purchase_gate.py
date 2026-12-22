"""Check documented Fate checkout eligibility against the held original coupon."""
GATES = {
    "Fate/Zero称号收集家礼包": (2683012, 21000),
    "Fate/Zero卡片收集家礼包": (2683011, 18900),
    "Fate/Zero诸王的命运装扮": (2683010, 30000),
}


FATE_DESIGN_IDS = frozenset(range(2683029, 2683035))


class FatePurchaseRejected(Exception):
    pass


def settle_fate_purchase(repo, settle, *, rule, now_unix, character_id, **purchase):
    coupon, price = rule
    if (purchase["total_cera_cost"], purchase["total_gold_cost"], purchase.get("total_mileage_cost", 0)) != (price, 0, 0):
        return False, "fate_purchase_price_definition_mismatch", {}
    try:
        with repo.inventory_transaction_scope():
            present = any(
                int(row["item_template_id"]) == coupon and int(row["stack_count"]) > 0
                and row["item_kind"] == "stackable"
                and (not row.get("expire_time") or int(row["expire_time"]) > now_unix)
                for row in repo.list_inventory_items(character_id, list_type=0)
            )
            if not present:
                raise FatePurchaseRejected(f"fate_purchase_coupon_missing item={coupon}")
            success, note, details = settle(character_id=character_id, **purchase)
            if not success:
                raise FatePurchaseRejected(note)
            return success, note, details
    except FatePurchaseRejected as error:
        return False, str(error), {}
