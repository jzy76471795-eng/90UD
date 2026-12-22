"""Atomic Cera purchase and immediate opening of the original three 2017 gifts."""

from game.chain_loader import load_chain
from game.shop.cera_package_index import resolve_cera_package
from game.shop.purchase_limits import Rule, rule_for

NEW_YEAR_PACKAGE_ITEM_IDS = {
    490700699: 490700699,
    490700700: 490700700,
    490700701: 490700701,
    **dict.fromkeys(range(490792000, 490792012), 490700699),
    **dict.fromkeys(range(490792012, 490792024), 490700700),
    **dict.fromkeys(range(490792024, 490792036), 490700701),
}
NEW_YEAR_FORTUNE_BAG_ID = 490700702
NEW_YEAR_RANDOM_BOX_IDS = frozenset((NEW_YEAR_FORTUNE_BAG_ID, 490770000))
NEW_YEAR_SECONDARY_BOX_ID = 2682272
_PACKAGE_GRANTS = load_chain("opcode0207-open_cera_package.py")._build_package_grants


class _RollbackNewYearGift(ValueError):
    """Roll back checkout if opening rejects any of its original contents."""


def new_year_gift_quota(metadata):
    try:
        return rule_for(metadata) == (Rule("account", 1, "lifetime"),)
    except (KeyError, ValueError):
        return False


def settle_new_year_gift(repo, *, now_unix, **purchase):
    definition = resolve_cera_package(purchase["item_id"])
    if definition is None:
        return False, "new_year_gift_definition_missing", {}
    grants, note = _PACKAGE_GRANTS(definition, (), now_unix=now_unix)
    if grants is None or note != "ok":
        return False, f"new_year_gift_contents_invalid: {note}", {}

    try:
        with repo.inventory_transaction_scope():
            bought, note, detail = repo.purchase_cerashop_item(**purchase)
            if not bought:
                raise _RollbackNewYearGift(note)
            if detail["list_type"] != 0 or len(detail["changed_slots"]) != 1:
                raise _RollbackNewYearGift("invalid_new_year_gift_inventory_slot")

            slot = detail["changed_slots"][0]
            opened, note, rewards = repo.open_cera_package(
                account_id=purchase["account_id"],
                character_id=purchase["character_id"],
                source_slot=slot,
                expected_package_item_id=purchase["item_id"],
                source_metadata=purchase["metadata"],
                grants=grants,
                now_unix=now_unix,
            )
            if not opened:
                raise _RollbackNewYearGift(note)

            changed_slots = dict(rewards["changed_slots"])
            if repo.get_inventory_item_at(purchase["character_id"], list_type=0, slot_index=slot) is None:
                changed_slots[0] = [changed for changed in changed_slots.get(0, ()) if changed != slot]
            detail.update(
                changed_slots=changed_slots.get(0, []),
                changed_slots_by_list_type=changed_slots,
                premium_activations=rewards["premium_activations"],
                system_activation_now=rewards["system_activation_now"],
            )
            return True, "ok new_year_gift_opened_at_checkout", detail
    except _RollbackNewYearGift as exc:
        return False, str(exc), {}
