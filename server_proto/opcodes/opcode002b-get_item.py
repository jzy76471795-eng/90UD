# -*- coding: utf-8 -*-
"""C1/0x002B ENUM_CMDPACKET_GET_ITEM — 场景掉落拾取。

PacketEnum:
  CMD GET_ITEM = 43 (0x2B)
  NOTI GET_ITEM = 39 (0x27)  # 与 C1/DIE_MONSTER 0x27 同号异向

Stage3 IDA（2026-07-19）:
  - DIE 行前缀 u32 sceneObjectKey（``sub_1647080``）
  - S0/0027 读 ``u32 objectKey + u16 picker``（``sub_166E300``）
  - 金币：8×(u8+u32)；物品：8B+u16+u16+u8（共 19B）

流程:
  1. 解析 dropObjectKey（优先 20B / u32）
  2. 从 session.dungeon_drops 按 object_key 取掉落
  3. 金币 → grant_wallet_gold + S0/0027 gold + S0/000E wallet
  4. 物品 → grant_inventory_item + S0/0027 item；复活币再刷新 slot 1 钱包
"""
from __future__ import annotations

from contextlib import nullcontext, suppress
from time import monotonic, time
from typing import Any

from game.chain_loader import load_chain
from game.character.inventory_equipment_lock_ui import (
    ITEM_LOCK_LIST_OPCODE,
    build_item_lock_delta_body,
)
from game.character.inventory_item_view import InventoryItemView
from game.character.inventory_sort_lock_ui import (
    SET_SORT_ITEM_LOCK_RESPONSE_OPCODE,
    build_sort_item_lock_state_body,
)
from game.character.payloads import (
    build_item_list_mode0,
    build_item_list_update_000e as build_common_item_list_update_000e,
)
from game.character.epic_book import (
    EPIC_PIECE_BALANCE_SYNC_OPCODE,
    build_epic_piece_balance_sync_047e,
)
from game.character.revive_coin import is_revive_coin_grant_item_id
from game.character.character_db import (
    is_virtual_inventory_grant,
    parse_virtual_premium_grant,
)
from game.drop.drop_service import passive_drop_ready, peek_session_drop, take_session_drop
from game.quest.adventure_season1 import MATERIAL_PICKUP_EVENTS
from game.quest.quest_common import env_bool
from game.quest.quest_residual import apply_seeking_to_active_quests
from game.quest.quest_session import (
    bind_session_quest_state,
    pack_set_trigger_ack_packets,
    resolve_selected_character_detail,
)

_payloads = load_chain("helper-dungeon_payloads.py")
build_get_item_pickup_gold_0027 = _payloads.build_get_item_pickup_gold_0027
build_get_item_pickup_item_0027 = _payloads.build_get_item_pickup_item_0027
build_wallet_gold_update_000e = _payloads.build_wallet_gold_update_000e
build_wallet_revive_coin_update_000e = _payloads.build_wallet_revive_coin_update_000e
build_item_list_update_000e = _payloads.build_item_list_update_000e

_tower_inventory = load_chain("helper-death_tower_inventory.py")
_system_reward = load_chain("helper-system_reward_activation.py")
build_premium_activation_notice = _system_reward.build_premium_activation_notice


# Stage3 needs a Main-container destination for the native pickup effect.
# The Epic fragment stays on the account, so this temporary slot is restored.
_EPIC_PIECE_PICKUP_EFFECT_SLOT = 64


def _build_main_inventory_refresh(repo: Any, character_id: int) -> tuple[bytes, int]:
    """Build the authoritative list0 snapshot used after a virtual pickup."""
    rows, list_param = repo.load_main_inventory_snapshot(int(character_id))
    items = [InventoryItemView(row) for row in rows]
    body = build_item_list_mode0(
        items, list_type=0, list_param16=int(list_param)
    )
    return body, len(rows)


def _parse_get_item_body(plain: bytes) -> dict[str, Any]:
    """解析 C1/002B。Stage3 普通拾取与 90qiyuan 同为 20B：u32 DropObjectKey 开头。"""
    raw = bytes(plain or b"")
    out: dict[str, Any] = {
        "raw_len": len(raw),
        "raw_hex": raw.hex(" ") if len(raw) <= 64 else raw[:64].hex(" ") + "...",
        "drop_object_key": None,
        "layout": "unknown",
    }
    views = [raw]
    # 部分 codec 前缀 3B，尝试 residual
    if len(raw) >= 5:
        views.append(raw[3:])

    for view in views:
        if len(view) >= 4:
            key = int.from_bytes(view[0:4], "little")
            if key > 0:
                out["drop_object_key"] = key
                if len(view) >= 20:
                    out["layout"] = "u32_key_20b"
                    out["fixed_zero"] = view[4]
                    out["object_context"] = view[5]
                elif len(view) >= 2 and key <= 0xFFFF:
                    out["layout"] = "u32_or_u16_key"
                else:
                    out["layout"] = "u32_key"
                return out
        if len(view) >= 2:
            slot = int.from_bytes(view[0:2], "little")
            if slot > 0:
                out["drop_object_key"] = slot
                out["layout"] = "u16_slot"
                return out
    return out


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


def _picker_actor(session: Any, cid: int) -> int:
    if session is not None:
        for attr in ("user_id", "actor_id", "selected_character_id", "character_id"):
            val = getattr(session, attr, None)
            if val is not None:
                try:
                    uid = int(val) & 0xFFFF
                    if uid > 0:
                        return uid
                except Exception:
                    pass
    return int(cid) & 0xFFFF


def _sync_seeking_capture_pickup(
    server: Any,
    repo: Any,
    *,
    character_id: int,
    item_id: int,
    drop: Any,
    session: Any,
) -> tuple[list[bytes], str]:
    """Advance only the scanner quest that owns a picked-up capture result."""
    if str(getattr(drop, "source", "") or "") != "seeking_capture":
        return [], "capture_pickup=none"
    quest_id = int(getattr(drop, "quest_id", 0) or 0)
    if quest_id <= 0:
        return [], "capture_pickup=skip missing_quest"
    active_rows = repo.list_active_quests(int(character_id))
    active_pairs = [
        (int(active_quest_id), int(trigger))
        for _slot, active_quest_id, trigger in active_rows
        if int(active_quest_id) == quest_id
    ]
    if not active_pairs:
        return [], "capture_pickup=skip inactive q=%d" % quest_id
    held = repo.count_inventory_items_by_template(
        int(character_id),
        list_type=0,
        item_ids=[int(item_id)],
    )
    changed = apply_seeking_to_active_quests(
        active_pairs,
        held_count_by_item=held,
        item_filter=[int(item_id)],
    )
    updated: list[tuple[int, int]] = []
    for changed_quest_id, _old, new, _progress_note in changed:
        ok, _update_note = repo.update_active_quest_trigger(
            int(character_id),
            int(changed_quest_id),
            int(new),
        )
        if ok:
            updated.append((int(changed_quest_id), int(new)))
    if session is not None:
        rows = repo.list_active_quests(int(character_id))
        bind_session_quest_state(
            session,
            active_pairs=[
                (int(active_quest_id), int(trigger))
                for _slot, active_quest_id, trigger in rows
            ],
            finished_ids=[
                int(finished_quest_id)
                for finished_quest_id, _flag in repo.list_finished_quests(int(character_id))
            ],
        )
    if updated and env_bool("USDOF_GAME_QUEST_RESIDUAL_SEND_0021", True):
        packets, packet_note = pack_set_trigger_ack_packets(server, updated)
    elif updated:
        packets, packet_note = [], "S1/0021 skipped"
    else:
        packets, packet_note = [], "S1/0021 none"
    return packets, "capture_pickup q=%d item=%d progress=%d %s" % (
        quest_id,
        int(item_id),
        len(updated),
        packet_note,
    )


class GetItem002BService:
    def __init__(self, server: Any) -> None:
        self.server = server

    def _emit(self, flag: int, opcode: int, body: bytes, mode: str = "codec") -> tuple[bytes, str]:
        mode_norm = (mode or "codec").strip().lower()
        if mode_norm in {"raw", "plain"}:
            return self.server._raw_response(flag, opcode, body), "raw"
        with self._stage("codec"):
            return self.server._codec_response(flag, opcode, body), "codec"

    def _stage(self, name: str) -> Any:
        metrics = getattr(self.server, "hotpath_metrics", None)
        return metrics.stage(name) if metrics is not None else nullcontext()

    def handle_get_item_002b(self, body: bytes, *, session: Any = None) -> tuple[list[bytes], str]:
        if not env_bool("USDOF_GAME_DUNGEON_ITEM_PICKUP", True):
            return [], "C1/002B GET_ITEM gate=OFF"

        parsed = _parse_get_item_body(body)
        key = parsed.get("drop_object_key")
        base = (
            "C1/002B GET_ITEM layout=%s key=%s plain_len=%s"
            % (parsed.get("layout"), key, parsed.get("raw_len"))
        )
        if key is None or int(key) <= 0:
            return [], base + "; skip=no_key"

        key_i = int(key) & 0xFFFFFFFF
        drop = peek_session_drop(session, key_i)
        if drop is None:
            return [], base + "; skip=not_found bag_n=%s" % (
                len(getattr(session, "dungeon_drops", None) or {}) if session else 0
            )
        actor = drop.passive_drop_actor
        if actor is not None and not passive_drop_ready(session, drop):
            if drop.template_id in MATERIAL_PICKUP_EVENTS:
                now = monotonic()
                if now >= getattr(session, "_passive_material_log_after", 0):
                    session._passive_material_log_after = now + 5
                    room = (session.dungeon_cell_x, session.dungeon_cell_y)
                    reason = "wrong_room" if actor[:2] != room else "unreleased"
                    with suppress(OSError):
                        self.server.log(
                            f"[Drop] passive material pickup rejected reason={reason} "
                            f"item={drop.template_id} map={session.dungeon_map_index} "
                            f"phase={session.dungeon_clear_phase} building={actor[2]}"
                        )
            return [], base + "; skip=passive_drop_unavailable"

        wire_key = int(drop.wire_object_key) & 0xFFFFFFFF
        cid = _cid(session, self.server)
        if cid is None:
            return [], base + "; skip=no_cid"

        picker = _picker_actor(session, int(cid))
        packets: list[bytes] = []
        notes: list[str] = []

        if str(getattr(drop, "source", "") or "") == "tower_item":
            item_id = int(drop.template_id) & 0xFFFFFFFF
            count = max(1, int(drop.stack_count or 1))
            with self._stage("session_credit"):
                ok, tower_note, mutation = _tower_inventory.add_death_tower_item(
                    session,
                    item_template_id=item_id,
                    count=count,
                )
            if not ok:
                return [], "%s; fail=death_tower_inventory %s" % (
                    base,
                    tower_note,
                )

            # Session mutation is authoritative. Remove the ground object only
            # after the whole addition preflight succeeds.
            take_session_drop(session, key_i)
            destination_slot = int(mutation["destination_slot"])
            with self._stage("packet_build"):
                body_27 = build_get_item_pickup_item_0027(
                    wire_key,
                    picker,
                    destination_slot & 0xFFFF,
                    move_flag=0,
                )
            pkt27, mode27 = self._emit(0, 0x0027, body_27, "codec")
            packets.append(pkt27)

            update_entries = _tower_inventory.build_death_tower_update_entries(
                session,
                mutation["changed_slots"],
            )
            with self._stage("packet_build"):
                body_e = build_item_list_update_000e(
                    update_entries,
                    list_type=_tower_inventory.DEATH_TOWER_LIST_TYPE,
                )
            pkt_e, mode_e = self._emit(0, 0x000E, body_e, "codec")
            packets.append(pkt_e)
            return packets, (
                "%s; OK death_tower_item item=%d count=%d slot=%d; "
                "0027_item/%s/len=%d; 000E/%s list=0x%02X slots=%s; %s; "
                "chain_file=opcodes/opcode002b-get_item.py"
                % (
                    base,
                    item_id,
                    count,
                    destination_slot,
                    mode27,
                    len(body_27),
                    mode_e,
                    _tower_inventory.DEATH_TOWER_LIST_TYPE,
                    ",".join(str(slot) for slot in mutation["changed_slots"]),
                    tower_note,
                )
            )

        if str(getattr(drop, "source", "")) == "epic_piece":
            item_id = int(drop.template_id)
            count = max(1, int(drop.stack_count or 1))
            effect_slot = _EPIC_PIECE_PICKUP_EFFECT_SLOT
            try:
                repo = self.server._repo()
                with repo.inventory_transaction_scope():
                    with self._stage("db_credit"):
                        ok, note, balance = repo.add_epic_piece_for_character(int(cid), item_id, count)
                        if not ok:
                            return [], base + "; fail=epic_piece %s" % note
                    with self._stage("inventory_slot"):
                        slots = repo.read_inventory_move_slots(int(cid), {0: {effect_slot}})
                        if slots is None:
                            raise RuntimeError("inconsistent Epic pickup slot")
                        row = slots.get((0, effect_slot))
                        if row is not None and 0 < row["expire_time"] <= int(time()):
                            row = None
                    with self._stage("packet_build"):
                        if row is None:
                            body_e = build_item_list_update_000e([(effect_slot, -1, 0)], list_type=0)
                        else:
                            body_e = build_common_item_list_update_000e([InventoryItemView(row)], list_type=0)
                        body_27 = build_get_item_pickup_item_0027(wire_key, picker, effect_slot, move_flag=0)
                        body_epic = build_epic_piece_balance_sync_047e({item_id: int(balance)}, reset_client=False)
            except Exception as exc:
                return [], "%s; fail=epic_piece persist_fail=%s" % (base, type(exc).__name__)

            # The credit is committed. A retry cannot claim the same ground object.
            take_session_drop(session, key_i)
            pkt27, mode27 = self._emit(0, 0x0027, body_27, "codec")
            pkt_e, mode_e = self._emit(0, 0x000E, body_e, "codec")
            packets.extend((pkt27, pkt_e))
            if row is not None:
                if row["item_kind"] == "equipment" and row["sort_lock_flag"]:
                    sort_lock = build_sort_item_lock_state_body(0, effect_slot)
                    packets.append(self._emit(1, SET_SORT_ITEM_LOCK_RESPONSE_OPCODE, sort_lock)[0])
                if row["equipment_lock_id"]:
                    equipment_lock = build_item_lock_delta_body(0, effect_slot)
                    packets.append(self._emit(0, ITEM_LOCK_LIST_OPCODE, equipment_lock)[0])
            pkt_epic, mode_epic = self._emit(0, EPIC_PIECE_BALANCE_SYNC_OPCODE, body_epic, "codec")
            packets.append(pkt_epic)
            return packets, (
                f"{base}; OK epic_piece id={item_id} +{count} balance={balance}; "
                f"0027_item/{mode27}/len={len(body_27)} effect_slot={effect_slot}; "
                f"000E/{mode_e} slot={effect_slot} action={'clear' if row is None else 'restore'}; "
                f"047E/{mode_epic} absolute={balance}"
            )

        if drop.is_gold:
            amount = max(0, int(drop.stack_count or 0))
            if amount <= 0:
                take_session_drop(session, key_i)
                return [], base + "; skip=gold_amount_0 removed"

            repo = self.server._repo()
            with self._stage("db_credit"):
                ok, wnote, total = repo.grant_wallet_gold(int(cid), amount)
            if not ok:
                return [], base + "; fail=wallet %s" % wnote

            # 提交成功后再从场景移除，防重复发奖
            take_session_drop(session, key_i)

            with self._stage("packet_build"):
                body_27 = build_get_item_pickup_gold_0027(
                    wire_key, picker, amount, extra_gold=0
                )
            pkt27, mode27 = self._emit(0, 0x0027, body_27, "codec")
            packets.append(pkt27)
            notes.append(
                "0027_gold/%s/len=%d key=%d amt=%d"
                % (mode27, len(body_27), wire_key, amount)
            )

            if env_bool("USDOF_GAME_DUNGEON_PICKUP_SEND_000E", True):
                with self._stage("packet_build"):
                    body_e = build_wallet_gold_update_000e(int(total))
                pkt_e, mode_e = self._emit(0, 0x000E, body_e, "codec")
                packets.append(pkt_e)
                notes.append("000E_wallet/%s total=%d" % (mode_e, total))

            notes.append("wallet %s" % wnote)
            return packets, "%s; OK gold; %s; chain_file=opcodes/opcode002b-get_item.py" % (
                base,
                ", ".join(notes),
            )

        # Only these ground drops have a verified self-only percentage recovery.
        # The native client applies the PVF effect. Never also grant a potion.
        heal = {10158901: 100, 10158893: 30}.get(int(drop.template_id))
        if heal is not None:
            import re
            import struct
            from game.character.item_metadata import resolve_item_metadata, _get_reader
            if (not getattr(session, "in_dungeon_run", False)
                    or getattr(session, "dungeon_death_pending", False)
                    or int(drop.stack_count) != 1):
                return [], base + "; skip=recovery_unavailable"
            item_id = int(drop.template_id)
            try:
                meta = resolve_item_metadata(item_id)
                if (meta.stackable_type.strip().lower() not in {"[virtual]", "[virtual] 1"}
                        or not re.search(r"(?m)^\[hp recovery\]\s+\x60%\x60\s+" + str(heal)
                                         + r"\s+1000\s+\x60myself\x60\s*$",
                                         _get_reader().read_text(meta.source_path))):
                    return [], base + "; skip=recovery_data_changed"
                # 0027 displays a temporary pickup. Restore the actual slot, even
                # for a full bag, before asking the client to use the effect.
                slot = _EPIC_PIECE_PICKUP_EFFECT_SLOT
                slots = self.server._repo().read_inventory_move_slots(int(cid), {0: {slot}})
                if slots is None:
                    return [], base + "; skip=recovery_inventory_unavailable"
                row = slots.get((0, slot))
                if row is not None and 0 < row["expire_time"] <= int(time()):
                    row = None
                restore = (build_item_list_update_000e([(slot, -1, 0)], list_type=0)
                           if row is None else build_common_item_list_update_000e([InventoryItemView(row)], list_type=0))
                packets.append(self._emit(0, 0x0027, build_get_item_pickup_item_0027(
                    wire_key, picker, slot, move_flag=0))[0])
                packets.append(self._emit(0, 0x000E, restore)[0])
                if row is not None:
                    if row["item_kind"] == "equipment" and row["sort_lock_flag"]:
                        packets.append(self._emit(1, SET_SORT_ITEM_LOCK_RESPONSE_OPCODE,
                                                  build_sort_item_lock_state_body(0, slot))[0])
                    if row["equipment_lock_id"]:
                        packets.append(self._emit(0, ITEM_LOCK_LIST_OPCODE, build_item_lock_delta_body(0, slot))[0])
                packets.append(self._emit(0, 0x0346, struct.pack("<I", item_id))[0])
            except Exception as exc:
                return [], base + "; fail=recovery_prepare_" + type(exc).__name__
            if take_session_drop(session, key_i) is None:
                return [], base + "; skip=already_taken"
            return packets, base + "; OK native_hp_recovery=%s item=%s" % (heal, item_id)

        # 普通物品
        item_id = int(drop.template_id) & 0xFFFFFFFF
        count = max(1, int(drop.stack_count or 1))
        if item_id <= 0:
            take_session_drop(session, key_i)
            return [], base + "; skip=bad_item_id"

        repo = self.server._repo()
        with self._stage("db_credit"):
            if item_id in MATERIAL_PICKUP_EVENTS:
                ok, detail, inv_slot = repo.grant_adventure_material_pickup(int(cid), item_id, count)
            else:
                ok, detail, inv_slot = repo.grant_inventory_item(int(cid), item_id, count)
        virtual_grant = bool(ok and is_virtual_inventory_grant(detail))
        if not ok or (inv_slot < 0 and not virtual_grant):
            return [], base + "; fail=inv_full_or_err %s slot=%s" % (detail, inv_slot)

        take_session_drop(session, key_i)
        with self._stage("packet_build"):
            body_27 = build_get_item_pickup_item_0027(
                wire_key,
                picker,
                (
                    1
                    if virtual_grant and is_revive_coin_grant_item_id(item_id)
                    else (_EPIC_PIECE_PICKUP_EFFECT_SLOT if virtual_grant else int(inv_slot))
                )
                & 0xFFFF,
                move_flag=0,
            )
        pkt27, mode27 = self._emit(0, 0x0027, body_27, "codec")
        packets.append(pkt27)
        notes.append(
            "0027_item/%s/len=%d key=%d tid=%d inv=%d %s"
            % (mode27, len(body_27), wire_key, item_id, inv_slot, detail)
        )
        if is_revive_coin_grant_item_id(item_id):
            wallet_ok, wallet_note, wallet = repo.get_account_wallet(int(cid))
            if not wallet_ok:
                return packets, "%s; fail=revive_wallet_refresh %s" % (
                    base,
                    wallet_note,
                )
            revive_total = int(wallet.get("revive_coin", 0) or 0)
            with self._stage("packet_build"):
                body_e = build_wallet_revive_coin_update_000e(revive_total)
            pkt_e, mode_e = self._emit(0, 0x000E, body_e, "codec")
            packets.append(pkt_e)
            notes.append(
                "000E_revive_wallet/%s total=%d" % (mode_e, revive_total)
            )
        if virtual_grant:
            notes.append("virtual_grant=account_consumed")
            if session is not None:
                try:
                    session.account_premium_effects = None
                except Exception:
                    pass
            premium_notice = parse_virtual_premium_grant(detail)
            if premium_notice is not None:
                body_d, snapshot_count = _build_main_inventory_refresh(
                    repo,
                    int(cid),
                )
                pkt_d, mode_d = self._emit(0, 0x000D, body_d, "codec")
                packets.append(pkt_d)
                premium_type, remaining = premium_notice
                packet_42, mode_42 = self._emit(
                    0,
                    0x0042,
                    build_premium_activation_notice(premium_type, remaining),
                )
                packets.append(packet_42)
                notes.append(
                    "0042_premium/%s type=%d remaining=%d"
                    % (mode_42, premium_type, remaining)
                )
                notes.append(
                    "000D_main/%s entries=%d" % (mode_d, snapshot_count)
                )
        try:
            capture_packets, capture_note = _sync_seeking_capture_pickup(
                self.server,
                repo,
                character_id=int(cid),
                item_id=int(item_id),
                drop=drop,
                session=session,
            )
            packets.extend(capture_packets)
            if capture_note != "capture_pickup=none":
                notes.append(capture_note)
        except Exception as exc:
            notes.append("capture_pickup=error type=%s" % type(exc).__name__)
        return packets, "%s; OK item; %s; chain_file=opcodes/opcode002b-get_item.py" % (
            base,
            ", ".join(notes),
        )
