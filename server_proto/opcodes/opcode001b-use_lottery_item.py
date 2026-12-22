"""C1/001B PVF legacy lottery-item open flow for frozen Stage3."""
from __future__ import annotations

import secrets
import sqlite3
import struct
import time
from dataclasses import dataclass, replace
from typing import Any, Callable

from game.chain_loader import load_chain
from game.character.item_metadata import resolve_item_metadata
from game.character.random_container_index import LOTTERY_TYPES, resolve_lottery_container
from game.shop import devil_contract
from game.shop.devil_jar_actions import take_jar_choice


_helper = load_chain("helper-random_container.py")
_activation = load_chain("helper-system_reward_activation.py")


@dataclass(frozen=True)
class UseLotteryItemRequest:
    source_slot: int
    double: bool = False


@dataclass(frozen=True)
class LotteryReward:
    item_id: int
    count: int
    include_item_extensions: bool
    detail: dict[str, Any]
    note: str


class LotteryRejected(ValueError):
    pass


def parse_use_lottery_item_request(body: bytes) -> UseLotteryItemRequest | None:
    raw = bytes(body or b"")
    if len(raw) == 4:
        mode, slot = struct.unpack("<HH", raw)
        if mode == 1 and slot < 0x8000:
            return UseLotteryItemRequest(slot, double=True)
        return None
    if len(raw) != 2:
        return None
    return UseLotteryItemRequest(source_slot=int(struct.unpack_from("<H", raw)[0]))


class UseLotteryItem001BService:
    def __init__(
        self,
        server: Any,
        *,
        randbelow: Callable[[int], int] = secrets.randbelow,
    ) -> None:
        self.server = server
        self.randbelow = randbelow

    def _emit(self, flag: int, opcode: int, body: bytes) -> bytes:
        return self.server._codec_response(flag, opcode, body)

    def _failure(self, note: str) -> tuple[list[bytes], str]:
        packet = self._emit(1, 0x001B, _helper.build_random_container_failure())
        return [packet], "C1/001B USE_LOTTERY_ITEM FAIL attempt=1/3 %s" % note

    def handle_use_lottery_item_001b(
        self,
        body: bytes,
        *,
        session: Any = None,
    ) -> tuple[list[bytes], str]:
        request = parse_use_lottery_item_request(body)
        if request is None:
            return self._failure("malformed_request plain_len=%d" % len(body or b""))
        character_id = _helper.selected_character_id(session)
        if character_id is None:
            return self._failure("selected_character_missing")
        repo = self.server._repo()
        account_id = _helper.account_id_for_character(repo, character_id)
        if account_id is None or account_id != int(self.server.account_id or 0):
            return self._failure("character_account_missing cid=%d" % character_id)
        choice = None
        if len(body) == 2:
            choice, stale_choice = take_jar_choice(session, character_id)
            if stale_choice:
                return self._choice_failure(stale_choice)
        if choice and choice.double:
            request = replace(request, double=True)
        now_unix = int(time.time())
        database_errors = (LotteryRejected, sqlite3.Error)
        if getattr(repo, "_mysql_backend", None) is not None:
            from pymysql import MySQLError

            database_errors += (MySQLError,)
        try:
            if choice and choice.fast:
                return self._open_batch(
                    repo, session, request, account_id, character_id, now_unix, choice.count,
                )
            reward = self._open_one(repo, request, account_id, character_id, now_unix)
        except database_errors as error:
            if choice:
                return self._choice_failure(str(error))
            return self._failure(str(error))
        return self._publish_reward(
            reward, repo, session, request, account_id, character_id, now_unix,
        )

    def _choice_failure(self, note):
        from game.native_chat import system_notice

        packets, message = self._failure(note)
        label = {
            "double_lottery_not_supported": "该袖珍罐不支持双倍开罐。",
            "double_lottery_unavailable": "双倍开罐契约已到期或今日次数已用完。",
            "fast_lottery_unavailable": "高效开罐契约已到期。",
            "jar_choice_expired": "开罐选择已超时，袖珍罐未扣除。请重新选择。",
            "jar_choice_left_town": "魔王开罐选择只在城镇有效，袖珍罐未扣除。",
        }.get(note, "魔王契约开罐未结算。请检查罐、钥匙、金币和背包空间。")
        return packets + [system_notice(self.server, label)], message

    def _open_one(self, repo, request, account_id, character_id, now_unix, *, expected_item=None):
        source = repo.get_inventory_item_at(
            character_id,
            list_type=0,
            slot_index=request.source_slot,
        )
        if source is None:
            raise LotteryRejected("source_slot_empty=%d" % request.source_slot)
        source_item_id = int(source.get("item_template_id", 0) or 0) & 0xFFFFFFFF
        if expected_item is not None and expected_item != source_item_id:
            raise LotteryRejected("fast_lottery_source_changed")
        definition = resolve_lottery_container(source_item_id)
        if definition is None:
            raise LotteryRejected("lottery_definition_missing item=%d" % source_item_id)
        if request.double and source_item_id not in devil_contract.live_catalog().double_jars:
            raise LotteryRejected("double_lottery_not_supported")
        source_metadata = resolve_item_metadata(source_item_id)
        material = definition.required_item
        material_slot = None
        if material is not None:
            eligibility = repo.get_character_level_job(character_id)
            if eligibility is None:
                raise LotteryRejected("selected_character_missing")
            level, job = eligibility
            if not source_metadata.is_level_allowed(level) or not source_metadata.is_purchase_job_allowed(job):
                raise LotteryRejected(f"keyed_lottery_source_restricted item={source_item_id} job={job} level={level}")
            # The client sends only the lottery's source slot. The settlement
            # rechecks the matching key stack before consuming either item.
            material_slot = next((
                row["slot_index"]
                for row in repo.list_inventory_items(character_id, list_type=0, now_unix=now_unix)
                if row["item_template_id"] == material.item_id
                and row["stack_count"] >= material.count + (row["slot_index"] == request.source_slot)
            ), None)
            if material_slot is None:
                raise LotteryRejected(f"lottery_material_missing item={source_item_id} need={material.item_id}x{material.count}")

        try:
            reward = definition.roll(
                randbelow=self.randbelow,
            )
            is_gold_reward = int(reward.item_id) == 0
            if is_gold_reward:
                grants = []
                include_item_extensions = False
            else:
                grants, reward_metadata = _helper.build_random_reward_grants(
                    (reward,),
                    now_unix=now_unix,
                )
                include_item_extensions = _helper.lottery_item_uses_extension_blobs(
                    reward_metadata[reward.item_id]
                )
            _helper.build_lottery_item_success(
                source_slot=request.source_slot,
                reward_slot=0,
                item_id=reward.item_id,
                count=reward.count,
                include_item_extensions=include_item_extensions,
            )
        except (KeyError, ValueError) as exc:
            raise LotteryRejected("reward_error item=%d error=%s" % (source_item_id, exc)) from exc

        open_args = dict(
            account_id=account_id,
            character_id=character_id,
            source_slot=request.source_slot,
            expected_package_item_id=source_item_id,
            grants=grants,
            source_metadata=source_metadata,
            allowed_source_types=LOTTERY_TYPES,
            material_slot=material_slot,
            expected_material_item_id=material.item_id if material is not None else 0,
            material_count=material.count if material is not None else 0,
            enforce_reward_job_restrictions=False,
            gold_reward=reward.count if is_gold_reward else 0,
            gold_cost=definition.gold_cost,
            activate_system_rewards=True,
            now_unix=now_unix,
        )
        count = reward.count
        if request.double:
            count *= 2
            try:
                _helper.build_lottery_item_success(
                    source_slot=request.source_slot, reward_slot=0, item_id=reward.item_id,
                    count=count, include_item_extensions=include_item_extensions,
                )
            except ValueError as error:
                raise LotteryRejected(f"double_lottery_invalid_reward source={source_item_id}") from error
            with repo.inventory_transaction_scope() as conn:
                if not devil_contract.consume_daily(
                    conn, account_id, character_id, devil_contract.DOUBLE_JAR, now_unix,
                ):
                    raise LotteryRejected("double_lottery_unavailable")
                ok, settlement_note, detail = repo.open_cera_package(**dict(
                    open_args,
                    grants=tuple(replace(grant, count=grant.count * 2) for grant in grants),
                    gold_reward=count if is_gold_reward else 0,
                ))
                if not ok:
                    raise LotteryRejected(f"double_lottery_rolled_back source={source_item_id} {settlement_note}")
        else:
            ok, settlement_note, detail = repo.open_cera_package(**open_args)
        if not ok:
            raise LotteryRejected(
                "item=%d slot=%d transaction=%s"
                % (source_item_id, request.source_slot, settlement_note)
            )
        return LotteryReward(reward.item_id, count, include_item_extensions, detail, settlement_note)

    def _publish_reward(self, reward, repo, session, request, account_id, character_id, now_unix):
        detail = reward.detail
        # open_cera_package proves and returns this slot before applying any
        # writes. All other result fields were validated by the preflight
        # builder above, so no failure response is possible after commit.
        reward_slot = _helper.resolve_lottery_reward_slot(detail)
        result_body = _helper.build_lottery_item_success(
            source_slot=request.source_slot,
            reward_slot=reward_slot,
            item_id=reward.item_id,
            count=reward.count,
            include_item_extensions=reward.include_item_extensions,
        )

        result_packet = self._emit(1, 0x001B, result_body)
        try:
            activation_packets, activation_notes = _activation.build_system_reward_activation_packets(
                self.server,
                repo,
                detail=detail,
                account_id=account_id,
                character_id=character_id,
                session=session,
            )
        except Exception as exc:
            # Premium detail is a follow-up to the committed lottery result.
            activation_packets = []
            activation_notes = ("activation_notice_error=%s" % type(exc).__name__,)
        try:
            refresh_packets, refresh_notes = _helper.build_changed_inventory_refreshes(
                self.server,
                repo,
                character_id=character_id,
                detail=detail,
                now_unix=now_unix,
            )
        except Exception as exc:
            refresh_packets = []
            refresh_notes = ("refresh_error=%s:%s" % (type(exc).__name__, exc),)
        return [result_packet] + activation_packets + refresh_packets, (
            "C1/001B USE_LOTTERY_ITEM OK attempt=1/3 source=%d slot=%d "
            "reward=%dx%d reward_slot=%d currency=%s source_remaining=%d refresh=%s; %s"
            % (
                int(detail["package_item_id"]),
                request.source_slot,
                reward.item_id,
                reward.count,
                reward_slot,
                "gold" if reward.item_id == 0 else "item",
                int(detail.get("source_remaining", 0) or 0),
                list(refresh_notes) + list(activation_notes),
                reward.note,
            )
        )

    def _open_batch(self, repo, session, request, account_id, character_id, now_unix, count):
        from game.native_chat import system_notice

        changed_slots = {}
        activations = []
        opened = 0
        stopped = None
        with repo.inventory_transaction_scope() as conn:
            if not devil_contract.active(conn, account_id, devil_contract.FAST_JAR, now_unix):
                raise LotteryRejected("fast_lottery_unavailable")
            source = repo.get_inventory_item_at(character_id, list_type=0, slot_index=request.source_slot)
            if source is None:
                raise LotteryRejected("source_slot_empty=%d" % request.source_slot)
            source_item = int(source["item_template_id"])
            available = int(source["stack_count"])
            wanted = available if count is None else min(count, available)
            initial_wallet = repo.get_character_economy(character_id)[2]
            for _ in range(wanted):
                try:
                    # A failure in this unit cannot consume any part of this jar.
                    with repo.inventory_transaction_scope():
                        reward = self._open_one(
                            repo, request, account_id, character_id, now_unix, expected_item=source_item,
                        )
                except LotteryRejected as error:
                    stopped = error
                    break
                opened += 1
                for list_type, slots in reward.detail["changed_slots"].items():
                    changed_slots.setdefault(list_type, set()).update(slots)
                activations.extend(reward.detail["premium_activations"])
            if not opened:
                raise stopped or LotteryRejected("fast_lottery_source_empty")

        merged = dict(
            reward.detail, changed_slots=changed_slots, changed_list_types=sorted(changed_slots),
            premium_activations=activations,
        )
        packets, note = self._publish_reward(
            replace(reward, detail=merged), repo, session, request, account_id, character_id, now_unix,
        )
        if merged["wallet_gold"] != initial_wallet:
            wallet_update = load_chain("helper-dungeon_payloads.py").build_wallet_gold_update_000e
            packets.append(self._emit(0, 0x000E, wallet_update(merged["wallet_gold"])))
        if stopped:
            reason = "双倍资格或次数不足" if str(stopped) == "double_lottery_unavailable" else "剩余罐本次未扣除"
            summary = f"高效开罐已结算 {opened}/{wanted} 个，{reason}。"
        else:
            summary = f"高效开罐已结算 {opened} 个。"
        packets.append(system_notice(self.server, summary))
        return packets, f"{note} fast_opened={opened} fast_requested={wanted} stop={stopped}"


__all__ = [
    "UseLotteryItem001BService",
    "UseLotteryItemRequest",
    "parse_use_lottery_item_request",
]
