"""C1/00D0 PVF multi-upgradable random-box flow for frozen Stage3."""
from __future__ import annotations

import secrets
import struct
import time
from dataclasses import dataclass, replace
from datetime import datetime
from typing import Any, Callable

from game.chain_loader import load_chain
from game.character.item_metadata import resolve_item_metadata
from game.character.seria_luck_index import is_seria_mall_pet_egg, resolve_seria_luck_max
from game.character.random_container_index import (
    RANDOM_BOX_TYPE,
    merge_random_rewards,
    resolve_random_box,
)
from game.shop.new_year_gift import NEW_YEAR_FORTUNE_BAG_ID


_helper = load_chain("helper-random_container.py")
_activation = load_chain("helper-system_reward_activation.py")


@dataclass(frozen=True)
class UseRandomBoxRequest:
    box_slot: int
    material_slot: int


def parse_use_random_box_request(body: bytes) -> UseRandomBoxRequest | None:
    raw = bytes(body or b"")
    if len(raw) != 4:
        return None
    box_slot, material_slot = struct.unpack_from("<HH", raw)
    return UseRandomBoxRequest(
        box_slot=int(box_slot),
        material_slot=int(material_slot),
    )


class UseRandomBoxItem00D0Service:
    def __init__(
        self,
        server: Any,
        *,
        randbelow: Callable[[int], int] = secrets.randbelow,
        now: Callable[[], datetime] = datetime.now,
    ) -> None:
        self.server = server
        self.randbelow = randbelow
        self.now = now

    def _emit(self, flag: int, opcode: int, body: bytes) -> bytes:
        return self.server._codec_response(flag, opcode, body)

    def _failure(self, note: str) -> tuple[list[bytes], str]:
        packet = self._emit(1, 0x00D0, _helper.build_random_container_failure())
        return [packet], "C1/00D0 USE_RANDOM_BOX FAIL attempt=3/3 %s" % note

    def handle_use_random_box_item_00d0(
        self,
        body: bytes,
        *,
        session: Any = None,
    ) -> tuple[list[bytes], str]:
        request = parse_use_random_box_request(body)
        if request is None:
            return self._failure("malformed_request plain_len=%d" % len(body or b""))
        return self._open_box(request, session=session)

    def open_fortune_bag_from_stackable(
        self,
        *,
        box_slot: int,
        session: Any,
        acknowledge: Callable[[bool], bytes],
        complete: Callable[[], bytes] | None,
    ) -> tuple[list[bytes], str]:
        return self._open_box(
            UseRandomBoxRequest(box_slot, 0xFFFF),
            session=session,
            stackable_ack=acknowledge,
            stackable_complete=complete,
        )

    def _open_box(
        self,
        request: UseRandomBoxRequest,
        *,
        session: Any,
        stackable_ack: Callable[[bool], bytes] | None = None,
        stackable_complete: Callable[[], bytes] | None = None,
    ) -> tuple[list[bytes], str]:
        def failure(note: str) -> tuple[list[bytes], str]:
            if stackable_ack is None:
                return self._failure(note)
            return [stackable_ack(False)], "C1/002C USE_NEW_YEAR_FORTUNE_BAG FAIL %s" % note

        character_id = _helper.selected_character_id(session)
        if character_id is None:
            return failure("selected_character_missing")
        repo = self.server._repo()
        account_id = _helper.account_id_for_character(repo, character_id)
        if account_id is None:
            return failure("character_account_missing cid=%d" % character_id)
        source = repo.get_inventory_item_at(
            character_id,
            list_type=0,
            slot_index=request.box_slot,
        )
        if source is None:
            return failure("box_slot_empty=%d" % request.box_slot)
        source_item_id = int(source.get("item_template_id", 0) or 0) & 0xFFFFFFFF
        if stackable_ack is not None and source_item_id != NEW_YEAR_FORTUNE_BAG_ID:
            return failure("fortune_bag_source_changed")
        definition = resolve_random_box(source_item_id)
        if definition is None:
            return failure("random_box_definition_missing item=%d" % source_item_id)

        material = definition.sealing_removal_item
        if material is None and request.material_slot != 0xFFFF:
            return failure(
                "unexpected_material_slot=%d item=%d"
                % (request.material_slot, source_item_id)
            )
        if material is not None and request.material_slot == 0xFFFF:
            return failure(
                "material_slot_missing item=%d need=%dx%d"
                % (source_item_id, material.item_id, material.count)
            )

        try:
            rolled = definition.roll(now=self.now(), randbelow=self.randbelow)
            rewards = merge_random_rewards(rolled)
            now_unix = int(time.time())
            grants, _reward_metadata = _helper.build_random_reward_grants(
                rewards,
                now_unix=now_unix,
                source_box_id=source_item_id,
            )
        except ValueError as exc:
            return failure("reward_error item=%d error=%s" % (source_item_id, exc))

        source_metadata = resolve_item_metadata(source_item_id)
        ok, settlement_note, detail = repo.open_cera_package(
            account_id=account_id,
            character_id=character_id,
            source_slot=request.box_slot,
            expected_package_item_id=source_item_id,
            grants=grants,
            source_metadata=source_metadata,
            allowed_source_types=(RANDOM_BOX_TYPE,),
            material_slot=(request.material_slot if material is not None else None),
            expected_material_item_id=(material.item_id if material is not None else 0),
            material_count=(material.count if material is not None else 0),
            enforce_reward_job_restrictions=False,
            activate_system_rewards=True,
            now_unix=now_unix,
            seria_luck_max=resolve_seria_luck_max(source_item_id),
        )
        if not ok:
            return failure(
                "item=%d box_slot=%d material_slot=%d transaction=%s"
                % (
                    source_item_id,
                    request.box_slot,
                    request.material_slot,
                    settlement_note,
                )
            )

        multiplier = int(detail.get("reward_multiplier", 1))
        if multiplier != 1:
            rewards = tuple(replace(row, count=row.count * multiplier) for row in rewards)

        if stackable_ack is not None:
            # The generic item-use reader expects its own acknowledgement.
            # A 00D0 result would operate on a different pending action.
            result_packets = [stackable_ack(True)]
            pre_refresh_notes = ()
        else:
            result_packets, pre_refresh_notes = self._native_result(
                repo, character_id, request, source_item_id, material, rewards,
                _reward_metadata, detail, now_unix,
            )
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
            # The award is committed. A secondary notice must never hide the
            # open result or leave the client waiting to open the box again.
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
        if stackable_complete is not None:
            refresh_packets.append(stackable_complete())
        reward_text = ["%dx%d" % (row.item_id, row.count) for row in rewards]
        route = (
            "C1/00D0 USE_RANDOM_BOX OK attempt=3/3"
            if stackable_ack is None else "C1/002C USE_NEW_YEAR_FORTUNE_BAG OK"
        )
        return result_packets + activation_packets + refresh_packets, (
            "%s source=%d box_slot=%d "
            "material=%s rewards=%s source_remaining=%d material_remaining=%d "
            "groups=%d merged=%d pre_refresh=%s refresh=%s; %s"
            % (
                route,
                source_item_id,
                request.box_slot,
                (
                    "%dx%d@%d" % (material.item_id, material.count, request.material_slot)
                    if material is not None
                    else "none"
                ),
                reward_text,
                int(detail.get("source_remaining", 0) or 0),
                int(detail.get("material_remaining", 0) or 0),
                len(rolled),
                len(rewards),
                list(pre_refresh_notes),
                list(refresh_notes) + list(activation_notes),
                settlement_note,
            )
        )

    def _native_result(
        self, repo, character_id, request, source_item_id, material, rewards,
        reward_metadata, detail, now_unix,
    ):
        display_slots, reward_refresh_slots = _helper.resolve_random_box_display_slots(
            detail,
            rewards,
        )
        # Prime only newly granted reward objects first.  The special UI still
        # needs the pre-consumption source/key objects when it reads S1/00D0,
        # so their final refresh remains after the result packet.
        pre_refresh_slots = {
            list_type: set(slots)
            for list_type, slots in reward_refresh_slots.items()
        }
        held_main_slots = {request.box_slot}
        if material is not None:
            held_main_slots.add(request.material_slot)
        main_pre_refresh_slots = pre_refresh_slots.get(0)
        if main_pre_refresh_slots is not None:
            main_pre_refresh_slots.difference_update(held_main_slots)
        pre_refresh_slots = {
            list_type: tuple(sorted(slots))
            for list_type, slots in pre_refresh_slots.items()
            if slots
        }
        try:
            pre_refresh_packets, pre_refresh_notes = _helper.build_changed_inventory_refreshes(
                self.server,
                repo,
                character_id=character_id,
                detail=detail,
                now_unix=now_unix,
                only_slots_by_list_type=pre_refresh_slots,
            )
        except Exception as exc:
            pre_refresh_packets = []
            pre_refresh_notes = ("pre_refresh_error=%s:%s" % (type(exc).__name__, exc),)

        display_rewards = []
        result_slots = []
        for reward, slot, grant in zip(rewards, display_slots, detail["grants"], strict=True):
            # Settlement can reuse a consumed box/key slot. Those Main slots
            # still represent the inputs while the client reads the result.
            # Use a different primed slot or the reader's temporary item path.
            held_slots = held_main_slots if grant["list_type"] == 0 else ()
            equipment = grant.get("equipment_instances", ())
            if equipment:
                display_rewards.extend(replace(reward, count=1) for _ in equipment)
                result_slots.extend(
                    0xFFFF if instance[0] in held_slots else instance[0] for instance in equipment
                )
            elif is_seria_mall_pet_egg(source_item_id, reward_metadata[reward.item_id]):
                pet_slots = grant["slots"]
                display_rewards.extend(replace(reward, count=1) for _ in pet_slots)
                result_slots.extend(0xFFFF if pet_slot in held_slots else pet_slot for pet_slot in pet_slots)
            else:
                display_rewards.append(reward)
                if slot in held_slots:
                    slot = next(
                        (reward_slot for reward_slot in grant["slots"] if reward_slot not in held_slots),
                        0xFFFF,
                    )
                result_slots.append(slot)
        result_body = _helper.build_random_box_success(
            box_slot=request.box_slot,
            material_slot=request.material_slot,
            rewards=display_rewards,
            display_slots=result_slots,
        )
        result_packet = self._emit(1, 0x00D0, result_body)
        return pre_refresh_packets + [result_packet], pre_refresh_notes


__all__ = [
    "UseRandomBoxItem00D0Service",
    "UseRandomBoxRequest",
    "parse_use_random_box_request",
]
