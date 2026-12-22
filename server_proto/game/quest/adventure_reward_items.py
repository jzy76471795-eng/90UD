"""Redeem the Explorer coupons through the normal inventory use path."""

from time import time

ANTON_RESET = 10304840
LUKE_RESET = 10304841
CERA_COUPON = 491049083
RAID_RESET_FAMILIES = {ANTON_RESET: "anton", LUKE_RESET: "luke"}
COUPON_IDS = frozenset((*RAID_RESET_FAMILIES, CERA_COUPON))
CERA_AMOUNT = 1000


class CouponRejected(ValueError):
    pass


def redeem(server, session, character_id, item_id, list_type, slot, instance, reserved):
    from game.raid.clear_quota import ledger_for, mark_display_dirty, restore_clear
    from game.raid.ownership import owns_raid_membership

    account_id = getattr(session, "account_id", None)
    if (not account_id or getattr(server, "account_id", None) != account_id
            or getattr(session, "selected_character_id", None) != character_id
            or not getattr(session, "enter_seria_settled", False)
            or list_type != 0 or slot < 2 or instance <= 0 or reserved
            or getattr(session, "in_dungeon_run", False)
            or getattr(session, "in_dungeon_select", False)
            or getattr(session, "channel_move_settled", False)
            or owns_raid_membership(server, session)):
        raise CouponRejected("请在城镇的背包中使用该兑换券。")

    repo = server._repo()
    family = RAID_RESET_FAMILIES.get(item_id)
    if family:
        # Schema creation commits independently before starting the use transaction.
        ledger_for(server)
    now = time()
    with repo.inventory_transaction_scope() as conn:
        if repo.get_account_id_for_character(character_id) != account_id:
            raise CouponRejected("当前角色与账号不匹配。")
        row = conn.execute(
            "SELECT instance_value, expire_time, sort_lock_flag, equipment_lock_id FROM character_items "
            "WHERE character_id=? AND list_type=0 AND slot_index=? AND item_template_id=? "
            "AND item_kind='stackable' AND stack_count>0",
            (character_id, slot, item_id),
        ).fetchone()
        if row is None or row["instance_value"] != instance:
            raise CouponRejected("兑换券已不在该物品栏位置。")
        if row["sort_lock_flag"] or row["equipment_lock_id"]:
            raise CouponRejected("请先解除物品锁定。")
        if row["expire_time"] and row["expire_time"] <= now:
            raise CouponRejected("该兑换券已过期。")
        ok, _note, detail = repo.consume_stackable_at(
            character_id, list_type=0, slot_index=slot, expected_item_id=item_id,
        )
        if not ok:
            raise CouponRejected("兑换券未能使用。")
        if family:
            if not restore_clear(conn, character_id, family, now):
                raise CouponRejected("该团本还有可用次数，无需使用重置券。")
        else:
            ok, _note, balance = repo.grant_account_cera(account_id, CERA_AMOUNT)
            if not ok:
                raise CouponRejected("账号无法再接收 1,000 点券。")
            detail["cera_balance"] = balance
    if family:
        mark_display_dirty()
    return detail
