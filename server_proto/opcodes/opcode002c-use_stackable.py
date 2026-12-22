# -*- coding: utf-8 -*-
"""C1/0x002C ENUM_CMDPACKET_USE_STACKABLE — 使用消耗品（快捷栏/背包）。

PacketEnum: CMD USE_STACKABLE = 44 (0x2C)

Stage3 直播（2026-07-19 11:22 地下城快捷栏喝药）::

  plain: 03 00 00 07 09 00 00 59 04 00 00 00 00 00 00 00
  → i16 slot=3 | u8 list=0 | i32 instance=0x907 | i32 item=0x459 | u32 reserved=0
  （codec 常 pad 到 16B；语义体 15B，与 90qiyuan / S4A12 一致）

死亡之塔实机（2026-07-31 21:47，塔内药剂 6518）同样编码 ``list=0``，
临时库存的服务端同步容器才是 S0/000E ``list=0x1C``。因此塔内分流必须
使用活跃塔会话与临时槽/物品匹配，不能要求 C1 字段等于 ``0x1C``。

回包（S4A12 UseStackableAckBuilder / 90qiyuan buildUseStackableSuccessAck）::

  成功 S1/002C:
    u8  01
    i16 slot
    u8  list_type
    i32 instance_value   # 回声请求值
    i32 item_template_id
  失败 S1/002C:
    u8  00
    u8  list_type
    i32 item_template_id
    i32 instance_value

S4/90 普通消耗：成功只回 class1 ACK（客户端本地扣 1），**不**再发 000E。
本服：DB 扣 1 + S1/002C ACK；默认再发 S0/000E 单格同步剩余（防重开漂移）。
副本内成功路径在单格同步后补空 S0/0012，收束 Stage3 共享库存动作等待态。

空槽硬规则（S4A12 ``CreateEmptyCommonItem`` / ``WriteEmptyEntry``）::
  item_template_id = **-1** (wire ``0xFFFFFFFF``)，count=0
  **禁止** item_id=0：list0 上 item_id=0 是**钱包金币槽**语义，
  会把快捷栏/背包格刷成金币图标（2026-07-19 用户反馈）。
"""
from __future__ import annotations

from contextlib import nullcontext
import sqlite3
import struct
from game.shop.new_year_gift import (
    NEW_YEAR_FORTUNE_BAG_ID,
    NEW_YEAR_RANDOM_BOX_IDS,
    NEW_YEAR_SECONDARY_BOX_ID,
)
from secrets import randbelow
from time import monotonic, time
from game.character.random_title_enchant import RANDOM_TITLE_BEAD_IDS
from game.character.sao_crystal_light import (
    CRYSTAL_LIGHT_ITEM_ID, GM_PRIVILEGE_ITEM_ID, activate_crystal_light,
)
from typing import Any

from game.chain_loader import load_chain
from game.character import exp_bonus_consumable as _exp_bonus_consumable
from game.character import experience_consumable as _experience_consumable
from game.character.item_metadata import EPIC_PRODUCTION_PLUS_COUNT, resolve_item_metadata
from game.character.character_db import InventoryGrantSpec
from game.character.personal_safe_ticket import SEASON_SAFE_TICKET
from game.character.collectbox_buff import COLLECTION_EXTENSION_TICKET, CollectionBoxes, FeatureError, load_catalog
from game.quest import adventure_reward_items
from game.quest.quest_common import env_bool
from game.quest.quest_residual import (
    apply_used_item_to_active_quests,
    arm_seeking_capture_ground_drop,
    pending_seeking_capture_drop,
    resolve_seeking_capture_use,
)
from game.quest.quest_session import (
    bind_session_quest_state,
    pack_set_trigger_ack_packets,
    resolve_selected_character_detail,
)

_COUPON_SETTLEMENT_ERRORS = (adventure_reward_items.CouponRejected, sqlite3.Error)
try:
    from pymysql import MySQLError
except ImportError:
    pass
else:
    _COUPON_SETTLEMENT_ERRORS += (MySQLError,)

_payloads = load_chain("helper-dungeon_payloads.py")
build_item_list_update_000e = _payloads.build_item_list_update_000e
build_item_list_clear_slot_000e = _payloads.build_item_list_clear_slot_000e

_tower_inventory = load_chain("helper-death_tower_inventory.py")
_skill_point_books = load_chain("helper-skill_point_books.py")
skill_point_book_effect = _skill_point_books.skill_point_book_effect

# Original PVF [chn random image percent] weights and reward item IDs.
LEGACY_FAIRY_TAIL_BAG_IDS = frozenset((2682802, 2682806))
UNLIMITED_WAREHOUSE_OWL_ID = 51
UNLIMITED_WAREHOUSE_OWL_COOLDOWN_SECONDS = 3
_CNY_FIREWORKS = {
    10008554: ((30000, None), (30000, None), (39000, None), (1000, 10008555)),
    490700711: ((30000, None), (30000, None), (39000, None), (1000, 490700712)),
    490701730: ((99000, None), (1000, 490701733)),
}


def _draw_cny_firework(item_id: int, draw: Any) -> int | None:
    branches = _CNY_FIREWORKS[item_id]
    total = sum(weight for weight, _ in branches)
    cursor = draw(total)
    if not 0 <= cursor < total:
        raise ValueError("firework_roll_out_of_range")
    for weight, reward in branches:
        if cursor < weight:
            return reward
        cursor -= weight
    raise ValueError("firework_weight_invalid")


def parse_use_stackable_body(plain: bytes) -> dict[str, Any] | None:
    """解析 C1/002C。语义体 15B：slot|list|instance|item|reserved。"""
    data = bytes(plain or b"")
    if len(data) < 11:
        return None
    slot = int(struct.unpack_from("<h", data, 0)[0])
    list_type = int(data[2]) & 0xFF
    instance = int(struct.unpack_from("<i", data, 3)[0])
    item_id = int(struct.unpack_from("<i", data, 7)[0]) if len(data) >= 11 else 0
    reserved = int(struct.unpack_from("<I", data, 11)[0]) if len(data) >= 15 else 0
    if slot < 0:
        return None
    return {
        "layout": "slot_list_instance_item15",
        "slot_index": slot,
        "list_type": list_type,
        "instance_value": instance,
        "item_template_id": item_id,
        "reserved": reserved,
        "raw_len": len(data),
        "raw_hex": data[:16].hex(" "),
    }


def build_use_stackable_ack_ok(
    *,
    slot_index: int,
    list_type: int,
    instance_value: int,
    item_template_id: int,
) -> bytes:
    """S1/002C 成功体。"""
    return (
        bytes([0x01])
        + struct.pack("<h", int(slot_index))
        + bytes([int(list_type) & 0xFF])
        + struct.pack("<i", int(instance_value))
        + struct.pack("<i", int(item_template_id))
    )


def build_use_stackable_ack_error(
    *,
    list_type: int = 0,
    item_template_id: int = 0,
    instance_value: int = 0,
    native_quest_elixir: bool = False,
) -> bytes:
    """S1/002C 失败体（S4 UseStackableAckBuilder.BuildError）。"""
    if native_quest_elixir:
        # Stage3 consumes the failure code before the item-use callback
        # reads the inventory list and two optional cooldown fields.
        return struct.pack("<BBBii", 0, 0, int(list_type) & 0xFF, 0, 0)
    return (
        bytes([0x00, int(list_type) & 0xFF])
        + struct.pack("<i", int(item_template_id))
        + struct.pack("<i", int(instance_value))
    )


def _cid(session: Any, server: Any) -> int | None:
    if session is not None:
        for attr in ("selected_character_id", "character_id", "cid"):
            val = getattr(session, attr, None)
            if val is not None:
                try:
                    cid = int(val)
                    if cid > 0:
                        return cid
                except Exception:
                    pass
    try:
        detail = resolve_selected_character_detail(server, session)
        cid = detail.get("character_id")
        if cid is not None and int(cid) > 0:
            return int(cid)
    except Exception:
        pass
    return None


def _in_dungeon_run(session: Any) -> bool:
    """Only use the explicit run flag; stale dungeon ids are not a run state."""
    return bool(session is not None and getattr(session, "in_dungeon_run", False))


def _session_hardcore(session: Any) -> bool:
    return bool(
        session is not None
        and (
            getattr(session, "hardcore_mode", False)
            or getattr(session, "is_hardcore_mode", False)
        )
    )


class UseStackable002CService:
    def __init__(self, server: Any, *, firework_draw: Any = randbelow) -> None:
        self.server = server
        self._firework_draw = firework_draw

    def _handle_unlimited_warehouse_owl(self, parsed, repo, character_id, session, base):
        slot = parsed["slot_index"]
        list_type = parsed["list_type"]
        instance = parsed["instance_value"]
        item_id = UNLIMITED_WAREHOUSE_OWL_ID

        def reject(reason):
            ack = build_use_stackable_ack_error(
                list_type=list_type, item_template_id=item_id, instance_value=instance,
            )
            packet, mode = self._emit(1, 0x002C, ack)
            return [packet], f"{base}; reject=unlimited_warehouse_owl:{reason}; ACK_fail/{mode}"

        if list_type != 0 or slot < 2 or not _in_dungeon_run(session):
            return reject("requires_dungeon_main_inventory")
        account_id = int(getattr(session, "account_id", 0) or 0)
        if account_id <= 0 or repo.get_account_id_for_character(character_id) != account_id:
            return reject("not_character_owner")
        metadata = resolve_item_metadata(item_id)
        if not metadata.is_stackable or metadata.stackable_type != "[unlimited waste] 0":
            return reject("unexpected_pvf_type")

        now = monotonic()
        previous = getattr(session, "unlimited_warehouse_owl_used_at", None)
        generation = getattr(session, "chat_selection_generation", 0)
        if (previous is not None and previous[:2] == (character_id, generation)
                and now - previous[2] < UNLIMITED_WAREHOUSE_OWL_COOLDOWN_SECONDS):
            return reject("cooldown")
        row = repo.get_inventory_item_at(character_id, list_type=0, slot_index=slot)
        if row is None or row["item_template_id"] != item_id or not row["stack_count"]:
            return reject("source_not_owned")

        ack = build_use_stackable_ack_ok(
            slot_index=slot, list_type=0, instance_value=instance or row["stack_count"],
            item_template_id=item_id,
        )
        packet, mode = self._emit(1, 0x002C, ack)
        updates, _ = load_chain("helper-random_container.py").build_changed_inventory_refreshes(
            self.server, repo, character_id=character_id,
            detail={"changed_slots": {0: (slot,)}, "changed_list_types": (0,)},
            now_unix=int(time()),
        )
        complete, _ = self._emit(0, 0x0012, _payloads.build_quiet_inventory_completion_0012())
        session.unlimited_warehouse_owl_used_at = (character_id, generation, now)
        return [packet, *updates, complete], (
            f"{base}; unlimited_warehouse_owl kept={row['stack_count']}; ACK_ok/{mode}"
        )

    def _handle_cny_firework(
        self, parsed: dict[str, Any], *, repo: Any, character_id: int, session: Any, base: str,
    ) -> tuple[list[bytes], str]:
        item_id = int(parsed["item_template_id"])
        slot = int(parsed["slot_index"])
        instance = int(parsed["instance_value"])
        list_type = int(parsed["list_type"])

        def reject(reason: str) -> tuple[list[bytes], str]:
            body = build_use_stackable_ack_error(
                list_type=list_type, item_template_id=item_id, instance_value=instance,
            )
            packet, mode = self._emit(1, 0x002C, body)
            return [packet], f"{base}; reject=cny_firework:{reason}; ACK_fail/{mode}"

        if list_type != 0:
            return reject("main_inventory_required")
        account_id = int(getattr(session, "account_id", 0) or 0)
        if account_id <= 0 or repo.get_account_id_for_character(character_id) != account_id:
            return reject("not_character_owner")
        firework = resolve_item_metadata(item_id)
        source_type = str(firework.stackable_type or "").casefold().split("]", 1)[0] + "]"
        allowed_types = ("[random reward item]", "[waste]")
        if not firework.is_stackable or source_type not in allowed_types:
            return reject("unsupported_source_type")

        reward = _draw_cny_firework(item_id, self._firework_draw)
        if reward is None:
            ok, note, detail = repo.consume_stackable_at(
                character_id, list_type=0, slot_index=slot, expected_item_id=item_id, count=1,
            )
            remaining = detail.get("remaining", 0)
            refresh = {"changed_slots": {0: (slot,)}, "changed_list_types": (0,)}
        else:
            reward_meta = resolve_item_metadata(reward)
            if not reward_meta.is_stackable or not str(reward_meta.stackable_type or "").casefold().startswith("[booster]"):
                return reject("missing_reward_box")
            ok, note, detail = repo.open_cera_package(
                account_id=account_id,
                character_id=character_id,
                source_slot=slot,
                expected_package_item_id=item_id,
                source_metadata=firework,
                allowed_source_types=allowed_types,
                grants=(InventoryGrantSpec(reward, 1, metadata=reward_meta),),
            )
            remaining = detail.get("source_remaining", 0)
            refresh = detail
        if not ok:
            return reject(note)

        body = build_use_stackable_ack_ok(
            slot_index=slot, list_type=0, instance_value=instance or (1+int(remaining)),
            item_template_id=item_id,
        )
        packet, mode = self._emit(1, 0x002C, body)
        packets = [packet]
        # Use settled rows so a newly inserted box can safely reuse the consumed slot.
        updates, update_notes = load_chain("helper-random_container.py").build_changed_inventory_refreshes(
            self.server, repo, character_id=character_id, detail=refresh, now_unix=int(time()),
        )
        packets.extend(updates)
        if _in_dungeon_run(session):
            completion, _ = self._emit(0, 0x0012, _payloads.build_quiet_inventory_completion_0012())
            packets.append(completion)
        return packets, f"{base}; cny_firework reward={reward} source_remaining={remaining}; ACK_ok/{mode}; {update_notes}"

    def _emit(self, flag: int, opcode: int, body: bytes, mode: str = "codec") -> tuple[bytes, str]:
        mode_norm = (mode or "codec").strip().lower()
        if mode_norm in {"raw", "plain"}:
            return self.server._raw_response(flag, opcode, body), "raw"
        with self._stage("codec"):
            return self.server._codec_response(flag, opcode, body), "codec"

    def _stage(self, name: str) -> Any:
        metrics = getattr(self.server, "hotpath_metrics", None)
        return metrics.stage(name) if metrics is not None else nullcontext()

    def _handle_death_tower_use(
        self,
        parsed: dict[str, Any],
        *,
        session: Any,
        base: str,
    ) -> tuple[list[bytes], str]:
        list_type = int(parsed["list_type"]) & 0xFF
        slot = int(parsed["slot_index"])
        instance = int(parsed["instance_value"])
        requested_item = int(parsed["item_template_id"])
        with self._stage("session_consume"):
            ok, consume_note, detail = (
                _tower_inventory.consume_death_tower_waste(
                    session,
                    slot_index=slot,
                    expected_item_id=requested_item,
                )
            )
        actual_item = int(detail.get("item_template_id", requested_item) or 0)
        if not ok:
            ack = build_use_stackable_ack_error(
                list_type=list_type,
                item_template_id=actual_item,
                instance_value=instance,
            )
            packet, mode = self._emit(1, 0x002C, ack)
            return [packet], "%s; reject=death_tower:%s; ACK_fail/%s" % (
                base,
                consume_note,
                mode,
            )

        ack = build_use_stackable_ack_ok(
            slot_index=slot,
            list_type=list_type,
            instance_value=instance,
            item_template_id=actual_item,
        )
        packets: list[bytes] = []
        packet_ack, mode_ack = self._emit(1, 0x002C, ack)
        packets.append(packet_ack)

        update_entries = _tower_inventory.build_death_tower_update_entries(
            session,
            detail["changed_slots"],
        )
        body_e = build_item_list_update_000e(
            update_entries,
            list_type=_tower_inventory.DEATH_TOWER_LIST_TYPE,
        )
        packet_e, mode_e = self._emit(0, 0x000E, body_e)
        packets.append(packet_e)

        completion_body = _payloads.build_quiet_inventory_completion_0012()
        packet_done, mode_done = self._emit(0, 0x0012, completion_body)
        packets.append(packet_done)
        return packets, (
            "%s; OK death_tower removed=%d remain=%d item=%d; "
            "ACK_ok/%s; 000E/%s list=0x%02X; "
            "0012_COMPLETE/%s entry_count=0; %s; "
            "chain_file=opcodes/opcode002c-use_stackable.py"
            % (
                base,
                int(detail.get("removed", 0) or 0),
                int(detail.get("remaining", 0) or 0),
                actual_item,
                mode_ack,
                mode_e,
                _tower_inventory.DEATH_TOWER_LIST_TYPE,
                mode_done,
                consume_note,
            )
        )

    def _sync_use_item_progress(
        self,
        character_id: int,
        *,
        item_id: int,
        used_count: int,
        session: Any,
    ) -> tuple[list[bytes], str]:
        if not env_bool("USDOF_GAME_QUEST_RESIDUAL_USE_ITEM", True):
            return [], "use_item_progress=OFF"
        repo = self.server._repo()
        active_rows = repo.list_active_quests(int(character_id))
        active_pairs = [
            (int(quest_id), int(trigger))
            for _slot, quest_id, trigger in active_rows
        ]
        changed = apply_used_item_to_active_quests(
            active_pairs,
            item_id=int(item_id),
            used_count=int(used_count),
        )
        if not changed:
            return [], "use_item_progress=none"

        updated: list[tuple[int, int]] = []
        notes: list[str] = []
        for quest_id, _old, new, progress_note in changed:
            ok, update_note = repo.update_active_quest_trigger(
                int(character_id),
                int(quest_id),
                int(new),
            )
            if ok:
                updated.append((int(quest_id), int(new)))
                notes.append(progress_note)
            else:
                notes.append("q=%s db_skip=%s" % (quest_id, update_note))
        if not updated:
            return [], "use_item_progress updated=0 %s" % "; ".join(notes)

        if session is not None:
            current_rows = repo.list_active_quests(int(character_id))
            bind_session_quest_state(
                session,
                active_pairs=[
                    (int(quest_id), int(trigger))
                    for _slot, quest_id, trigger in current_rows
                ],
                finished_ids=[
                    int(quest_id)
                    for quest_id, _flag in repo.list_finished_quests(
                        int(character_id)
                    )
                ],
            )

        packets: list[bytes] = []
        packet_note = "S1/0021 skipped"
        if env_bool("USDOF_GAME_QUEST_RESIDUAL_SEND_0021", True):
            packets, packet_note = pack_set_trigger_ack_packets(
                self.server,
                updated,
            )
        return packets, "use_item_progress n=%s %s %s" % (
            len(updated),
            packet_note,
            "; ".join(notes),
        )

    def handle_use_stackable_002c(
        self, body: bytes, *, session: Any = None
    ) -> tuple[list[bytes], str]:
        if not env_bool("USDOF_GAME_HANDLE_USE_STACKABLE_002C", True):
            return [], "C1/002C USE_STACKABLE gate=OFF"

        parsed = parse_use_stackable_body(body)
        if parsed is None:
            ack = build_use_stackable_ack_error()
            pkt, mode = self._emit(1, 0x002C, ack)
            return [pkt], (
                "C1/002C USE_STACKABLE parse_fail plain_len=%s; ACK_fail/%s"
                % (len(body or b""), mode)
            )

        list_type = int(parsed["list_type"]) & 0xFF
        slot = int(parsed["slot_index"])
        instance = int(parsed["instance_value"])
        req_item = int(parsed["item_template_id"])
        reserved = int(parsed["reserved"])
        base = (
            "C1/002C USE_STACKABLE layout=%s list=%s slot=%s item=%s iv=0x%X res=0x%X plain=%s"
            % (
                parsed.get("layout"),
                list_type,
                slot,
                req_item,
                instance & 0xFFFFFFFF,
                reserved & 0xFFFFFFFF,
                parsed.get("raw_hex"),
            )
        )

        if (
            list_type in (0, _tower_inventory.DEATH_TOWER_LIST_TYPE)
            and _tower_inventory.request_targets_death_tower_waste(
                session,
                slot_index=slot,
                expected_item_id=req_item,
            )
        ):
            return self._handle_death_tower_use(
                parsed,
                session=session,
                base=base,
            )

        # Main / Avatar / PersonalCargo / Pet
        if list_type not in (0, 1, 2, 7):
            ack = build_use_stackable_ack_error(
                list_type=list_type, item_template_id=req_item, instance_value=instance
            )
            pkt, mode = self._emit(1, 0x002C, ack)
            return [pkt], base + "; reject=list_type; ACK_fail/%s" % mode

        if list_type == 0 and slot == 0:
            ack = build_use_stackable_ack_error(
                list_type=list_type, item_template_id=req_item, instance_value=instance
            )
            pkt, mode = self._emit(1, 0x002C, ack)
            return [pkt], base + "; reject=wallet_slot; ACK_fail/%s" % mode

        cid = _cid(session, self.server)
        if cid is None:
            ack = build_use_stackable_ack_error(
                list_type=list_type, item_template_id=req_item, instance_value=instance
            )
            pkt, mode = self._emit(1, 0x002C, ack)
            return [pkt], base + "; skip=no_cid; ACK_fail/%s" % mode

        repo = self.server._repo()
        if req_item == UNLIMITED_WAREHOUSE_OWL_ID:
            return self._handle_unlimited_warehouse_owl(parsed, repo, cid, session, base)
        if req_item in _CNY_FIREWORKS:
            return self._handle_cny_firework(parsed, repo=repo, character_id=cid, session=session, base=base)
        if req_item == NEW_YEAR_FORTUNE_BAG_ID and list_type == 0:
            def acknowledge(ok: bool) -> bytes:
                if ok:
                    ack = build_use_stackable_ack_ok(
                        slot_index=slot, list_type=list_type,
                        instance_value=instance, item_template_id=req_item,
                    )
                else:
                    ack = build_use_stackable_ack_error(
                        list_type=list_type, item_template_id=req_item, instance_value=instance,
                    )
                return self._emit(1, 0x002C, ack)[0]

            def complete() -> bytes:
                return self._emit(0, 0x0012, _payloads.build_quiet_inventory_completion_0012())[0]

            return self.server.use_random_box_item_00d0.open_fortune_bag_from_stackable(
                box_slot=slot, session=session, acknowledge=acknowledge,
                complete=complete if _in_dungeon_run(session) else None,
            )
        # add-fatigue uses the independently observed C1/0204 action 0x36.
        # Do not let the generic drink path consume a potion without its effect.
        dedicated_actions = {
            EPIC_PRODUCTION_PLUS_COUNT: "epic_production_unavailable",
            "[add fatigue]": "fatigue_requires_0204",
            "[character name change]": "rename_requires_01fe",
            "[cargo transport stone]": "cargo_transport_requires_022e",
            "[limited cube]": "limited_cube_requires_0152",
            "[add battleship dungeon enter count]": "national_day_battleship_entry_unavailable",
        }
        # A legacy skill-style voucher must never fall through to a generic drink.
        reason = ("legacy_skill_style_voucher" if req_item == 821 else
                  "zero_template" if req_item == 0 else
                  dedicated_actions.get(resolve_item_metadata(req_item & 0xFFFFFFFF).action_type))
        if req_item in NEW_YEAR_RANDOM_BOX_IDS:
            reason = "new_year_random_box_requires_00d0"
        elif req_item == NEW_YEAR_SECONDARY_BOX_ID:
            reason = "new_year_secondary_reward_table_unavailable"
        if req_item in LEGACY_FAIRY_TAIL_BAG_IDS:
            reason = "fairy_tail_historical_material_source_unavailable"
        if req_item in RANDOM_TITLE_BEAD_IDS:
            # This request has no target title. Consuming a bead here would leave the title unchanged.
            reason = "random_title_enchant_requires_target"
        if req_item == 10015524:
            # Never spend the assistant through generic consumption without a stall.
            reason = "disjoint_shop_requires_open"
        if req_item == SEASON_SAFE_TICKET:
            reason = "personal_safe_ticket_requires_0198"
        if req_item == GM_PRIVILEGE_ITEM_ID:
            reason = "sao_gm_privilege_original_effect_unavailable"
        if reason:
            ack = build_use_stackable_ack_error(
                list_type=list_type, item_template_id=req_item, instance_value=instance
            )
            packet, mode = self._emit(1, 0x002C, ack)
            return [packet], base + "; reject=%s; ACK_fail/%s" % (reason, mode)
        active_rows = repo.list_active_quests(int(cid))
        active_pairs = [
            (int(quest_id), int(trigger))
            for _slot, quest_id, trigger in active_rows
        ]
        capture, capture_match_note = resolve_seeking_capture_use(
            active_pairs,
            item_id=req_item,
            session=session,
        )
        if capture is None and capture_match_note.startswith("capture=reject"):
            ack = build_use_stackable_ack_error(
                list_type=list_type,
                item_template_id=req_item,
                instance_value=instance,
            )
            pkt, mode = self._emit(1, 0x002C, ack)
            return [pkt], "%s; %s; ACK_fail/%s" % (base, capture_match_note, mode)
        if capture is not None:
            pending_capture, _pending_note = pending_seeking_capture_drop(session)
            if pending_capture is not None:
                ack = build_use_stackable_ack_error(
                    list_type=list_type,
                    item_template_id=req_item,
                    instance_value=instance,
                )
                pkt, mode = self._emit(1, 0x002C, ack)
                return [pkt], (
                    "%s; %s; capture_drop=reject already_armed; ACK_fail/%s"
                    % (base, capture_match_note, mode)
                )
        point_book_effect = skill_point_book_effect(req_item)
        experience_rule = _experience_consumable.resolve_experience_consumable(req_item)
        if point_book_effect is not None or experience_rule is not None:
            # Stage3 uses C1/001E (i16 Main quickslot), not USE_STACKABLE, for
            # SP/TP books and direct experience items. Keep the wrong opcode
            # side-effect free.
            ack = build_use_stackable_ack_error(
                list_type=list_type,
                item_template_id=req_item,
                instance_value=instance,
            )
            pkt, mode = self._emit(1, 0x002C, ack)
            required_note = (
                "skill_point_book_requires_001e"
                if point_book_effect is not None
                else "experience_item_requires_001e"
            )
            return [pkt], (
                "%s; reject=%s; ACK_fail/%s"
                % (base, required_note, mode)
            )
        exp_bonus_rule = _exp_bonus_consumable.resolve_exp_bonus_consumable(req_item)
        with self._stage("db_consume"):
            if req_item in adventure_reward_items.COUPON_IDS:
                try:
                    detail = adventure_reward_items.redeem(
                        self.server, session, int(cid), req_item, list_type, slot, instance, reserved,
                    )
                    ok, consume_note = True, "adventure_coupon_redeemed"
                except _COUPON_SETTLEMENT_ERRORS as exc:
                    from game.native_chat import system_notice

                    ack = build_use_stackable_ack_error(
                        list_type=list_type, item_template_id=req_item, instance_value=instance,
                    )
                    packet, mode = self._emit(1, 0x002C, ack)
                    notice = str(exc) if isinstance(exc, adventure_reward_items.CouponRejected) else "兑换失败，请稍后再试。"
                    return [packet, system_notice(self.server, notice)], base + "; reject=adventure_coupon; ACK_fail/" + mode
            elif req_item == COLLECTION_EXTENSION_TICKET:
                try:
                    if (list_type != 0 or _in_dungeon_run(session)
                            or not env_bool("USDOF_COLLECTBOX_BUFF_PREVIEW", False)):
                        raise FeatureError("collectbox_extension_requires_town")
                    account_id = int(getattr(session, "account_id", 0) or 0)
                    detail = CollectionBoxes(repo, load_catalog()).extend(int(cid), account_id, int(slot))
                    session.collectbox_expiry_watch = None
                    ok, consume_note = True, "collectbox_extended"
                except FeatureError as exc:
                    ok, consume_note, detail = False, str(exc), {}
            elif req_item == CRYSTAL_LIGHT_ITEM_ID:
                ok, consume_note, detail = activate_crystal_light(
                    repo, int(getattr(session, "account_id", 0) or 0), int(cid),
                    list_type=list_type, slot=int(slot), instance=instance, reserved=parsed["reserved"],
                )
            elif exp_bonus_rule is not None:
                ok, consume_note, detail = (
                    _exp_bonus_consumable.activate_exp_bonus_consumable_at(
                        repo,
                        int(cid),
                        list_type=list_type,
                        slot_index=int(slot),
                        expected_item_id=req_item,
                        rule=exp_bonus_rule,
                        hardcore=_session_hardcore(session),
                    )
                )
            else:
                ok, consume_note, detail = repo.consume_stackable_at(
                    int(cid),
                    list_type=list_type,
                    slot_index=int(slot),
                    expected_item_id=req_item,
                    count=1,
                )
        item_id = int(detail.get("actual_item_id") or req_item or 0)
        stack = max(0, int(detail.get("original_count") or 0))
        removed = int(detail.get("removed") or 0)
        remaining = int(detail.get("remaining") or 0)
        if not ok or removed <= 0:
            ack = build_use_stackable_ack_error(
                list_type=list_type, item_template_id=item_id, instance_value=instance,
                native_quest_elixir=exp_bonus_rule is not None and exp_bonus_rule.quest_bonus,
            )
            pkt, mode = self._emit(1, 0x002C, ack)
            return [
                pkt
            ], base + "; reject=%s db=%s; ACK_fail/%s" % (
                consume_note,
                int(detail.get("actual_item_id") or 0),
                mode,
            )

        echo_iv = instance if instance != 0 else max(0, stack)
        with self._stage("packet_build"):
            ack = build_use_stackable_ack_ok(
                slot_index=int(slot),
                list_type=list_type,
                instance_value=int(echo_iv),
                item_template_id=int(item_id),
            )
        packets: list[bytes] = []
        notes = [
            base,
            "OK removed=1 remain=%s item=%s consume=%s"
            % (remaining, item_id, consume_note),
        ]
        if exp_bonus_rule is not None:
            notes.append(
                "exp_bonus rate_ppm=%d duration_ms=%d expires_at=%d source=%s"
                % (
                    int(detail.get("bonus_rate_ppm") or 0),
                    int(exp_bonus_rule.duration_ms),
                    int(detail.get("expires_at") or 0),
                    exp_bonus_rule.source_path,
                )
            )

        pkt_ack, mode_ack = self._emit(1, 0x002C, ack)
        packets.append(pkt_ack)
        notes.append("ACK_ok/%s len=%d" % (mode_ack, len(ack)))

        if env_bool("USDOF_GAME_USE_STACKABLE_SEND_000E", True):
            if remaining > 0:
                with self._stage("packet_build"):
                    body_e = build_item_list_update_000e(
                        [(int(slot), int(item_id), int(remaining))],
                        list_type=list_type,
                    )
                clear_note = "remain=%s item=%s" % (remaining, item_id)
            else:
                # 空槽：item_id=-1，绝不用 0（0=金币）
                with self._stage("packet_build"):
                    body_e = build_item_list_clear_slot_000e(
                        int(slot), list_type=list_type
                    )
                clear_note = "remain=0 clear_empty item_id=-1"
            pkt_e, mode_e = self._emit(0, 0x000E, body_e)
            packets.append(pkt_e)
            notes.append("000E/%s %s" % (mode_e, clear_note))

        if _in_dungeon_run(session):
            # Stage3's S0/0012 reader clears the shared inventory-action wait
            # even when entry_count is zero.  ACK+000E alone left that wait
            # armed across leave/re-enter and after the revive wallet refresh,
            # so the client stopped emitting the next C1/002C.
            completion_body = _payloads.build_quiet_inventory_completion_0012()
            pkt_done, mode_done = self._emit(0, 0x0012, completion_body)
            packets.append(pkt_done)
            notes.append(
                "0012_COMPLETE/%s entry_count=0 clear_inventory_wait" % mode_done
            )

        if req_item == adventure_reward_items.CERA_COUPON:
            from game.cera_notifications import CERA_BALANCE_OPCODE, build_cera_balance

            packet, _ = self._emit(0, CERA_BALANCE_OPCODE, build_cera_balance(detail["cera_balance"]))
            packets.append(packet)

        if req_item == COLLECTION_EXTENSION_TICKET:
            refresh = load_chain("helper-enter_seria_equip_refresh.py")
            applied, summary = refresh.build_post_settle_equip_refresh_packets(
                self.server, character_id=int(cid), account_id=account_id, reason="collectbox", session=session)
            packets.extend(packet for packet, _ in applied)
            notes.append(summary)

        if capture is not None:
            capture_armed, capture_drop_note = arm_seeking_capture_ground_drop(
                session,
                capture,
            )
            notes.append(capture_match_note)
            notes.append(capture_drop_note)
            if not capture_armed:
                notes.append("capture_drop=arm_failed_after_consume")
        else:
            notes.append(capture_match_note)

        quest_packets, quest_note = self._sync_use_item_progress(
            int(cid),
            item_id=int(item_id),
            used_count=int(removed),
            session=session,
        )
        packets.extend(quest_packets)
        notes.append(quest_note)

        return packets, "%s; chain_file=opcodes/opcode002c-use_stackable.py" % (
            "; ".join(notes)
        )
