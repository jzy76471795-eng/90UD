"""Launcher assistance settled on the selected Game connection thread."""
from __future__ import annotations

import re
import struct
import time

from control.contracts import ControlApiError
from game.chain_loader import load_chain
from game.character.character_db import EQUIP_TOP_QUALITY_SEED
from game.character.disjoint_repository import DisjointReward, DisjointTarget, apply_disjoint_batch
from game.character.inventory_item_view import InventoryItemView
from game.character.inventory_sort_lock_ui import build_main_inventory_lock_restore_packets
from game.character.item_metadata import resolve_item_metadata
from game.character.payloads import build_item_list_mode0
from game.drop.drop_service import passive_drop_ready
from game.normal_party import current as current_party
from game.quest.quest_common import env_bool
from login.session_registry import get_login_registry


RARITIES = frozenset(range(7))
PICKUP_LEASE = 12.0
PICKUP_BAG_FULL_RETRY_SECONDS = 2.0
ADVENTURE_ACTIONS = frozenset((
    "adventure-status", "adventure-complete", "adventure-claim", "adventure-claim-all", "adventure-visit-shop",
))
ADVENTURE_TOWN = r"([0-9]{1,20}/[1-9][0-9]{0,19}:[0-9]{1,20})"
ADVENTURE_TARGETS = {
    "adventure-complete": re.compile(ADVENTURE_TOWN + r"/([1-9][0-9]{0,11})/(daily|weekly|season)/([0-9]{1,3})/([0-9]{1,5})"),
    "adventure-claim": re.compile(ADVENTURE_TOWN + r"/([1-9][0-9]{0,11})/([1-9][0-9]?)(/advanced)?"),
    "adventure-claim-all": re.compile(ADVENTURE_TOWN + r"/([1-9][0-9]{0,11})(/advanced|/both)?"),
}
PROTECTED_FIELDS = (
    "equipment_lock_id", "sort_lock_flag", "option_value",
    "expire_time", "pet_serial_or_handle",
)


def _automatic_pickup_keys(session, now=None):
    """Select visible drops that are ready for automatic pickup."""
    moment = time.monotonic() if now is None else float(now)
    return [
        key for key, drop in (getattr(session, "dungeon_drops", None) or {}).items()
        if drop.assist_pickup_retry_after <= moment
        and (drop.source != "passive_object_item" or passive_drop_ready(session, drop, now=moment))
    ]


def _reject(code, message, status=409):
    raise ControlApiError(code, message, status=status)


def _town_target(session):
    if (not session.selected_character_id or not session.enter_seria_settled
            or session.enter_seria_in_progress or session.in_dungeon_run
            or session.in_dungeon_select or session.channel_move_settled):
        return ""
    return f"{session.selected_character_id}:{session.chat_selection_generation}"


RANDOM_BOX_ACTIONS = frozenset(("randombox-prepare", "randombox-open"))
RANDOM_BOX_SLOTS = r"([0-9]{1,5})/([0-9]{1,10})/([0-9]{1,5})/([0-9]{1,10})"
RANDOM_BOX_PREPARE = re.compile(RANDOM_BOX_SLOTS)
RANDOM_BOX_OPEN = re.compile(ADVENTURE_TOWN + "/" + RANDOM_BOX_SLOTS + r"/([1-9][0-9]{0,18})/([0-9]{1,19})/(1|10)")


def _random_box_request(action, value):
    expression = RANDOM_BOX_PREPARE if action == "randombox-prepare" else RANDOM_BOX_OPEN
    match = expression.fullmatch(value) if isinstance(value, str) else None
    if not match:
        _reject("INVALID_REQUEST", "无效的礼盒请求", 400)
    fields = match.groups()
    connection = "" if action == "randombox-prepare" else fields[0]
    arguments = tuple(map(int, fields if not connection else fields[1:]))
    slot, item, material_slot, material = arguments[:4]
    if (slot > 0x7FFF or not 0 < item <= 0xFFFFFFFF or not 0 < material <= 0xFFFFFFFF
            or (material_slot != 0xFFFF and (material_slot > 0x7FFF or material_slot == slot))
            or any(uid > 0x7FFFFFFFFFFFFFFF for uid in arguments[4:6])):
        _reject("INVALID_REQUEST", "礼盒编号或格子超出范围", 400)
    return connection, arguments


def _random_box_rows(repo, cid, arguments, count):
    from game.character.random_container_index import resolve_random_box
    from game.character.seria_luck_index import resolve_seria_luck_max
    slot, item, material_slot, material_id = arguments
    definition = resolve_random_box(item) if resolve_seria_luck_max(item) else None
    if definition is None:
        _reject("BOX_CHANGED", "该道具无法使用赛丽亚的幸运开启功能")
    box = repo.get_inventory_item_at(cid, list_type=0, slot_index=slot)
    if not box or int(box["item_template_id"]) != item or int(box["stack_count"]) < count:
        _reject("BOX_CHANGED", "礼盒位置或数量已变化")
    seal = definition.sealing_removal_item
    if seal is None:
        if material_slot != 0xFFFF or material_id != 0xFFFFFFFF:
            _reject("MATERIAL_CHANGED", "该礼盒无需幸运魔锤")
        return int(box["item_uid"]), 0
    if material_slot == 0xFFFF or material_id != seal.item_id:
        _reject("MATERIAL_CHANGED", "缺少正确的幸运魔锤")
    key = repo.get_inventory_item_at(cid, list_type=0, slot_index=material_slot)
    if not key or int(key["item_template_id"]) != material_id or int(key["stack_count"]) < seal.count * count:
        _reject("MATERIAL_CHANGED", "幸运魔锤位置或数量已变化")
    return int(box["item_uid"]), int(key["item_uid"])


def _random_box(game, session, action, connected, request):
    expected, arguments = request
    if not connected or expected and expected != connected:
        _reject("TARGET_CHANGED", "请在当前角色的城镇中开启礼盒")
    repo = game._repo()
    cid = int(session.selected_character_id)
    if action == "randombox-prepare":
        identities = _random_box_rows(repo, cid, arguments, 10)
        target = "/".join([connected, *map(str, arguments + identities)])
        return [], {"target": target}, "seria box prepared"
    from game.player_exchange import service_for
    exchange = service_for(game)
    with exchange.lock, repo.inventory_transaction_scope():
        if exchange.busy(exchange.owned(session)) or session.pending_disjoint_item_bodies:
            _reject("TRADE_ACTIVE", "请结束当前交易或分解后再开启礼盒")
        count = arguments[6]
        if _random_box_rows(repo, cid, arguments[:4], count) != arguments[4:6]:
            _reject("BOX_CHANGED", "礼盒或幸运魔锤已换过位置，请重新选择")
        slot, box_id, material_slot, key_id = arguments[:4]
        if count == 1:
            packets, note = game._handle_use_random_box_item_00d0(struct.pack("<HH", slot, material_slot), session=session)
            okay = note.startswith("C1/00D0 USE_RANDOM_BOX OK")
        else:
            expand = load_chain("opcode0468-use_randombox_item_expand.py")
            packets, note = expand.handle_use_randombox_item_expand(
                game, expand.REQUEST.pack(4, slot, box_id, material_slot, key_id, count), session=session,
            )
            okay = note.startswith("C1/0468 SERIA TEN OK")
        if not okay:
            # The outer transaction owns the identity check and the inventory.
            # A failed nested settlement has to unwind it before retry is possible.
            _reject("BOX_OPEN_FAILED", "礼盒开启未完成，请检查背包和魔锤")
    return packets, {"opened": count}, note


def _adventure_mail_packets(game, handlers, session):
    try:
        packets, _, _ = handlers["manager.mailbox_refresh"]({}, session)
        return packets
    except Exception as exc:
        # The reward transaction has committed. The mailbox can synchronize again at its next refresh.
        game.log(f"[Adventure] mailbox refresh deferred: {type(exc).__name__}")
        return []


def _adventure(game, handlers, session, action, town, params):
    if not town:
        _reject("TARGET_CHANGED", "请在当前角色的城镇中使用")
    connection = f'{params["connection_generation"]}/{town}'
    if action == "adventure-status":
        packets, state, note = handlers["adventure_season1.status"]({}, session)
        return packets, {**state, "adventure_target": connection}, note
    if action == "adventure-visit-shop":
        from game.quest.adventure_season1 import cash_shop_certificate_stock, record_cash_shop_visit
        try:
            recorded = record_cash_shop_visit(game, session)
            stock = cash_shop_certificate_stock(game, session)
        except ValueError as exc:
            raise ControlApiError("ADVENTURE_ACTION_REJECTED", str(exc), status=409) from exc
        return [], {"recorded": recorded, "certificate_stock": stock}, "adventure native shop visit"
    target, activity, *selection = params["adventure_target"]
    if connection != target:
        _reject("TARGET_CHANGED", "请重新打开当前角色的探险记")
    from game.quest.adventure_season1 import (
        active_start, claim_all_rewards, claim_reward, complete_mission,
    )
    now = time.time()
    start = int(activity)
    if active_start(now) != start:
        _reject("TARGET_CHANGED", "赛季已刷新，请重新查看探险记")
    try:
        if action == "adventure-complete":
            period, bucket, mission_id = selection
            completed = complete_mission(game, session, period, int(bucket), int(mission_id), now=now)
            return [], {"completed": completed}, "adventure mission completed"
        if action == "adventure-claim":
            level, advanced = selection
            delivered = claim_reward(game, session, int(level), advanced=bool(advanced), now=now)
            result, received = {"delivered": delivered}, delivered
        elif selection[0] == "/both":
            with game._repo().inventory_transaction_scope():
                levels = claim_all_rewards(game, session, now=now)
                advanced_levels = claim_all_rewards(game, session, advanced=True, now=now)
            result = {"claimed_levels": levels, "claimed_advanced_levels": advanced_levels}
            received = bool(levels or advanced_levels)
        else:
            levels = claim_all_rewards(game, session, advanced=bool(selection[0]), now=now)
            result, received = {"claimed_levels": levels}, bool(levels)
    except ValueError as exc:
        raise ControlApiError("ADVENTURE_ACTION_REJECTED", str(exc), status=409) from exc
    packets = _adventure_mail_packets(game, handlers, session) if received else []
    return packets, result, "adventure rewards claimed"


def _candidates(rows, rarities, action):
    for row in rows:
        slot = int(row["slot_index"])
        if (slot <= 1 or row["stack_count"] != 1 or row["item_kind"] != "equipment"
                or any(row.get(field) for field in PROTECTED_FIELDS)
                or int(row.get("instance_value") or 0) not in (0, EQUIP_TOP_QUALITY_SEED)
                or row.get("extra_json") not in (None, "", "{}")):
            continue
        meta = resolve_item_metadata(row["item_template_id"])
        if (not meta.is_equipment or meta.is_avatar or meta.is_pet_inventory_item or meta.is_guild_medal
                or meta.rarity not in rarities or meta.normalized_attach_type() == "trade delete"
                or action in {str(value).strip("[] ").lower() for value in meta.impossible_contents or ()}):
            continue
        if action == "sell" and meta.sell_gold <= 0:
            continue
        yield slot, meta


def _batch_notice(game, text):
    from game.native_chat import dstring

    body = b"\x00\x00" + dstring("系统".encode("utf-8")) + b"\x00" + dstring(text.encode("utf-8"))
    return game._codec_response(0, 0x0041, body)


def _settle(game, session, action, rarities):
    repo = game._repo()
    cid = int(session.selected_character_id)
    gold = 0
    rewards = []
    with repo.inventory_transaction_scope() as conn:
        rows, _ = repo.load_main_inventory_snapshot(cid)
        candidates = list(_candidates(rows, rarities, action))
        if not candidates:
            operation = "出售" if action == "sell" else "分解"
            notices = [_batch_notice(game, f"没有符合条件的装备可{operation}。")]
            return notices, {"processed": 0}, "assist no eligible equipment"
        if action == "sell":
            from game.quest.adventure_season1 import record_game_actions
            owner = repo.get_account_id_for_character(cid)
            if owner is None or int(owner) != int(session.account_id):
                _reject("TARGET_CHANGED", "角色已变化，请重新打开出售界面")
            sold = []
            for slot, meta in candidates:
                # The snapshot and deletion share the same immediate transaction.
                ok, _, detail = repo.consume_inventory_item(cid, list_type=0, slot_index=slot, count=1)
                if (not ok or detail["item_template_id"] != meta.item_id
                        or detail.get("item_kind") != "equipment" or detail.get("removed") != 1):
                    _reject("ITEM_CHANGED", "背包装备已变化，本次未出售")
                sold.append(detail["item_uid"])
                gold += int(meta.sell_gold)
            ok, _, _ = repo.grant_wallet_gold(cid, gold)
            if not ok:
                _reject("WALLET_LIMIT", "金币无法入账，本次未出售")
            record_game_actions(conn, int(owner), "sell_equipment", sold)
        else:
            disjoint = load_chain("opcode001a-disjoint_item.py")
            targets = []
            for slot, meta in candidates:
                materials, _ = disjoint._select_disjoint_materials(
                    sell_gold=int(meta.sell_gold), rarity=int(meta.rarity), minimum_level=int(meta.minimum_level or 0)
                )
                if not materials:
                    continue
                targets.append(DisjointTarget(slot, int(meta.item_id), 1))
                for material in materials:
                    item_id = int(material.item_template_id)
                    rewards.append(DisjointReward(item_id, int(material.count), resolve_item_metadata(item_id)))
            if not targets:
                notices = [_batch_notice(game, "没有符合条件的装备可分解。")]
                return notices, {"processed": 0}, "assist no equipment with disjoint rewards"
            ok, reason, settlement = apply_disjoint_batch(
                repo, character_id=cid, targets=targets, tool_uses=(), rewards=rewards,
            )
            if not ok:
                if reason.startswith("inventory_full"):
                    _reject("INVENTORY_FULL", "分解材料放不下，本次未分解")
                _reject("DISJOINT_FAILED", "无法结算分解材料，本次未分解")
            candidates = targets
        final_rows, param = repo.load_main_inventory_snapshot(cid)
        snapshot = build_item_list_mode0(
            [InventoryItemView(row) for row in final_rows], list_type=0, list_param16=param,
        )
        packets = [game._codec_response(0, 0x000D, snapshot)]
        lock_packets, lock_note = build_main_inventory_lock_restore_packets(
            game, repo, character_id=cid,
        )
        packets.extend(lock_packets)

    if action == "sell":
        packets.append(_batch_notice(game, f"已出售 {len(candidates)} 件装备，获得 {gold:,} 金币。"))
    else:
        progress, _ = game.disjoint_item_001a._daily_challenge_progress(
            repo, character_id=cid, event_count=len(candidates),
        )
        packets.extend(progress)
        names = {reward.item_template_id: reward.metadata.name for reward in rewards}
        text = f"已分解 {len(candidates)} 件装备，获得"
        separator = " "
        for row in settlement["reward_rows"]:
            item_id = row["item_template_id"]
            name = " ".join((names[item_id] or f"道具 {item_id}").split())[:80]
            material = f"{name} ×{row['granted_count']}"
            if len(text) + len(separator) + len(material) > 240:
                packets.append(_batch_notice(game, text))
                text = f"获得 {material}"
            else:
                text += separator + material
            separator = "、"
        packets.append(_batch_notice(game, text))
    return (
        packets, {"processed": len(candidates), "gold": gold},
        f"assist {action} count={len(candidates)} gold={gold}; {lock_note}",
    )


def install(game, handlers, live_contexts):
    from game.character import collectbox_buff_panel as profiles, upgrade_window
    from game.character.collectbox_buff import FeatureError
    from game import dungeon_supervision as supervision
    from game.shop import devil_hp_mp

    def reject_retired_action(action):
        if action in ("configure", "sell", "disjoint"):
            _reject("FEATURE_DISABLED", "游戏辅助已移除")

    def handle(params, session):
        action = params["action"]
        reject_retired_action(action)
        if action in devil_hp_mp.ACTIONS:
            return devil_hp_mp.handle(game, session, action, params.get("devil_hp_mp_target"))
        target = _town_target(session)
        if action == "configure":
            persist = params.get("pickup_session", False)
            result = {"target": f'{params["connection_generation"]}/{target}' if target else ""}
            if persist:
                if not get_login_registry().set_assist_pickup(session.account_id, session.login_session_id, params["pickup"]):
                    _reject("SESSION_NOT_READY", "登录会话已失效，请重新登录")
                session.assist_pickup_until = 0
                result["pickup_session"] = True
            else:
                session.assist_pickup_until = time.monotonic() + PICKUP_LEASE if params["pickup"] else 0
            return [], result, "assist settings"
        if action == "festival_progress":
            if not target:
                _reject("TARGET_CHANGED", "请在当前角色的城镇中查看赠礼")
            from game.shop.festival_purchase import festival_progress
            state = festival_progress(game._repo(), session, params["event_id"])
            return [], state, "festival progress"
        if action in RANDOM_BOX_ACTIONS:
            connected = f'{params["connection_generation"]}/{target}' if target else ""
            return _random_box(game, session, action, connected, params["random_box_target"])
        if action in upgrade_window.ACTIONS:
            connected = f'{params["connection_generation"]}/{target}' if target else ""
            return upgrade_window.execute(game, session, action, connected, params["upgrade_target"])
        if action in ADVENTURE_ACTIONS:
            return _adventure(game, handlers, session, action, target, params)
        if action in supervision.ACTIONS:
            if not target:
                _reject("TARGET_CHANGED", "请在当前角色的城镇中使用")
            connected = f'{params["connection_generation"]}/{target}'
            if params.get("supervision_connection", connected) != connected:
                _reject("TARGET_CHANGED", "当前角色已变化，请重新打开窗口")
            if action == "supervision-submit":
                from game.player_exchange import service_for
                exchange = service_for(game)
                with exchange.lock:
                    if exchange.busy(exchange.owned(session)) or session.pending_disjoint_item_bodies:
                        _reject("TRADE_ACTIVE", "请结束当前交易或分解后再举报")
                    try:
                        state = supervision.execute(game._repo(), session.selected_character_id,
                                                    action, params["supervision_arguments"])
                    except supervision.ReportError as error:
                        _reject("SUPERVISION_REJECTED", str(error))
                wallet = load_chain("helper-dungeon_payloads.py").build_wallet_gold_update_000e(state["gold"])
                return [game._codec_response(0, 0x000E, wallet)], dict(state, target=connected), "supervision report"
            try:
                state = supervision.execute(game._repo(), session.selected_character_id,
                                            action, params["supervision_arguments"])
            except supervision.ReportError as error:
                _reject("SUPERVISION_REJECTED", str(error))
            return [], dict(state, target=connected), "supervision records"
        if action in profiles.ACTIONS:
            if not target:
                _reject("TARGET_CHANGED", "请在当前角色的城镇中使用")
            connected = f'{params["connection_generation"]}/{target}'
            expected, arguments = params.get("feature_target", (connected, ()))
            if expected != connected:
                _reject("TARGET_CHANGED", "当前角色已变化，请重新打开面板")
            from game.player_exchange import service_for
            exchange = service_for(game)
            try:
                with exchange.lock:
                    if (action not in profiles.VIEW_ACTIONS and action != "buff-register-items"
                            and (exchange.busy(exchange.owned(session)) or session.pending_disjoint_item_bodies)):
                        _reject("TRADE_ACTIVE", "请结束当前交易或分解后再操作")
                    packets, state = profiles.execute(game, session, action, arguments)
            except FeatureError as error:
                _reject("FEATURE_ACTION_REJECTED", str(error))
            return packets, dict(state, target=connected), "collection/BUFF panel"
        if not target or target != params["target"].split("/", 1)[1]:
            _reject("TARGET_CHANGED", "请在当前角色的城镇中使用")
        if session.pending_disjoint_item_bodies:
            _reject("DISJOINT_ACTIVE", "请等待当前分解完成")
        if action == "disjoint" and not env_bool("USDOF_GAME_HANDLE_DISJOINT_ITEM_001A", True):
            _reject("DISJOINT_DISABLED", "分解暂不可用")
        now = time.monotonic()
        if now < getattr(session, "assist_batch_next", 0):
            _reject("ASSIST_COOLDOWN", "装备处理过于频繁，请稍后重试")
        session.assist_batch_next = now + 0.5
        from game.player_exchange import service_for
        exchange = service_for(game)
        with exchange.lock:
            if exchange.busy(exchange.owned(session)):
                _reject("TRADE_ACTIVE", "交易期间无法批量处理装备")
            return _settle(game, session, action, params["rarities"])

    def request(body):
        aid, sid = body["account_id"], body["session_id"]
        action, rid = body["action"], body["request_id"]
        if (type(aid) is not int or aid < 1 or not isinstance(sid, str) or not sid
                or not isinstance(action, str)
                or not isinstance(rid, str) or re.fullmatch(r"[a-f0-9]{32}", rid) is None):
            _reject("INVALID_REQUEST", "无效的游戏辅助请求", 400)
        reject_retired_action(action)
        params = {"action": action}
        common = {"account_id", "session_id", "action", "request_id"}
        if action in devil_hp_mp.ACTIONS:
            if not devil_hp_mp.enabled():
                _reject("FEATURE_DISABLED", "自动恢复尚未开放")
            if action == devil_hp_mp.PREPARE and set(body) == common:
                pass
            elif action == devil_hp_mp.RECOVER and set(body) == common | {"target"}:
                try:
                    params["devil_hp_mp_target"] = devil_hp_mp.parse_target(body["target"])
                except ValueError:
                    _reject("INVALID_REQUEST", "自动恢复参数或血量无效", 400)
            else:
                _reject("INVALID_REQUEST", "自动恢复参数无效", 400)
        elif action == "festival_progress":
            value = body.get("target")
            if (set(body) != common | {"target"} or not isinstance(value, str)
                    or not re.fullmatch(r"6000[1-6]", value)):
                _reject("INVALID_REQUEST", "无效的赠礼活动", 400)
            params["event_id"] = int(value)
        elif (action in RANDOM_BOX_ACTIONS and env_bool("USDOF_GAME_NATIVE_BOX_UPGRADE_UI", True)
                and set(body) == common | {"target"}):
            params["random_box_target"] = _random_box_request(action, body["target"])
        elif (action in upgrade_window.ACTIONS and env_bool("USDOF_GAME_NATIVE_BOX_UPGRADE_UI", True)
              and set(body) == common | {"target"}):
            params["upgrade_target"] = upgrade_window.parse_target(action, body["target"])
        elif action in supervision.ACTIONS and supervision.enabled():
            try:
                if action == "supervision-status" and set(body) == common:
                    params["supervision_arguments"] = supervision.parse_target(action, "")
                else:
                    raw = body.get("target")
                    match = re.fullmatch(ADVENTURE_TOWN + r"/(.{1,400})", raw) if isinstance(raw, str) else None
                    if not match or set(body) != common | {"target"} or action == "supervision-status":
                        raise supervision.ReportError("请重新打开窗口")
                    connection, arguments = match.groups()
                    params["supervision_connection"] = connection
                    params["supervision_arguments"] = supervision.parse_target(action, arguments)
            except supervision.ReportError as error:
                _reject("INVALID_REQUEST", str(error), 400)
        elif action in ("adventure-status", "adventure-visit-shop") and set(body) == common:
            pass
        elif action in ADVENTURE_TARGETS and set(body) == common | {"target"}:
            target = body["target"]
            match = ADVENTURE_TARGETS[action].fullmatch(target) if isinstance(target, str) else None
            if match is None:
                _reject("INVALID_REQUEST", "无效的探险记请求", 400)
            params["adventure_target"] = match.groups()
        elif action in profiles.VIEW_ACTIONS and set(body) == common:
            pass
        elif action in profiles.TARGET_ACTIONS and set(body) == common | {"target"}:
            target = body["target"]
            width = profiles.TARGET_ACTIONS[action]
            pattern = ADVENTURE_TOWN + "".join(r"/([0-9]{1,19})" for _ in range(width))
            match = re.fullmatch(pattern, target) if isinstance(target, str) else None
            if not match:
                _reject("INVALID_REQUEST", "无效的收集箱或 BUFF 登记参数", 400)
            connection, *numbers = match.groups()
            arguments = tuple(map(int, numbers))
            if any(number > 0xFFFFFFFF for number in arguments[:-1]) or arguments[-1] > (
                0x7FFFFFFFFFFFFFFF if action == "buff-register-insert" else 0xFFFFFFFF
            ):
                _reject("INVALID_REQUEST", "收集箱或 BUFF 登记编号超出范围", 400)
            params["feature_target"] = (connection, arguments)
        elif (action == "configure" and type(body.get("pickup")) is bool
                and (set(body) == common | {"pickup"}
                     or set(body) == common | {"pickup", "pickup_session"} and body["pickup_session"] is True)):
            params["pickup"] = body["pickup"]
            params["pickup_session"] = body.get("pickup_session") is True
        elif action in ("sell", "disjoint") and set(body) in (common | {"rarities"}, common | {"target", "rarities"}):
            rarities = body["rarities"]
            if (not isinstance(rarities, list) or not 1 <= len(rarities) <= len(RARITIES)
                    or any(type(value) is not int or value not in RARITIES for value in rarities)
                    or len(set(rarities)) != len(rarities)):
                _reject("INVALID_REQUEST", "请选择有效的装备品阶", 400)
            params["rarities"] = sorted(rarities)
            if "target" in body:
                target = body["target"]
                if not isinstance(target, str) or re.fullmatch(r"[0-9]+/[1-9][0-9]*:[0-9]+", target) is None:
                    _reject("INVALID_REQUEST", "无效的游戏辅助目标", 400)
                params["target"] = target
        else:
            _reject("INVALID_REQUEST", "无效的游戏辅助设置", 400)
        contexts = [entry["context"] for entry in live_contexts() if entry["account_id"] == aid
                    and entry["context"].session.login_session_id == sid]
        if len(contexts) != 1:
            _reject("SESSION_NOT_READY", "请先进入游戏角色")
        context = contexts[0]
        if action in ("sell", "disjoint") and "target" not in params:
            target = _town_target(context.session)
            if not target:
                _reject("TARGET_CHANGED", "请在当前角色的城镇中使用")
            params["target"] = f"{context.generation}/{target}"
        if action in ("configure", "festival_progress") or action in ADVENTURE_ACTIONS or action in profiles.ACTIONS or action in RANDOM_BOX_ACTIONS or action in upgrade_window.ACTIONS or action in supervision.ACTIONS or action in devil_hp_mp.ACTIONS:
            params["connection_generation"] = context.generation
        elif params["target"].split("/", 1)[0] != str(context.generation):
            _reject("TARGET_CHANGED", "游戏连接已改变，请稍后重试")
        params["_manager_expected_character"] = int(context.session.selected_character_id or 0)
        params["_manager_expected_epoch"] = context.generation
        return game.submit_control_command(
            request_id=f"assist:{sid}:{rid}", command="player.assist", params=params,
            timeout=2 if action == "configure" else 8,
        )


    handlers["player.assist"] = handle
    game._player_assist = request
