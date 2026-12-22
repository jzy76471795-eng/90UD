"""Native CN ten-open request for the PVF-configured Seria lucky box."""
from __future__ import annotations

from collections import Counter, defaultdict
from dataclasses import replace
from datetime import datetime
import secrets
import struct
import time
from typing import Any

from game.chain_loader import load_chain
from game.character.item_metadata import resolve_item_metadata
from game.character.random_container_index import RANDOM_BOX_TYPE, merge_random_rewards, resolve_random_box
from game.character.seria_luck_index import (
    is_seria_mall_pet_egg,
    resolve_seria_luck_fixed_reward_items,
    resolve_seria_luck_max,
)

OPCODE = 0x0468
REQUEST = struct.Struct("<BHIHIH")
OPEN_COUNT = 10
BONUS_COPIES = 2
ENTRY_BYTES = 0x77
_helpers = load_chain("helper-random_container.py")
_activation = load_chain("helper-system_reward_activation.py")


def _reward_list(
    rows: Counter[tuple[int, int]],
    equipment: dict[tuple[int, int], tuple[int, int, int]],
) -> bytes:
    body = bytearray(struct.pack("<H", len(rows)))
    for (slot, item_id), count in rows.items():
        row = bytearray(ENTRY_BYTES)
        struct.pack_into("<HII", row, 0, slot, item_id, count)
        instance = equipment.get((slot, item_id))
        if instance is not None:
            seed, durability, seal = instance
            struct.pack_into("<I", row, 0x06, seed)
            struct.pack_into("<HB", row, 0x0B, durability, seal)
        body.extend(row)
    return bytes(body)


def build_seria_batch_ack(
    box_slot: int, normal: Counter[tuple[int, int]], bonus: Counter[tuple[int, int]],
    *, material_slot: int = 0xFFFF,
    equipment: dict[tuple[int, int], tuple[int, int, int]] | None = None,
) -> bytes:
    # The right column shows a single copy under the stock ×2 heading.
    header = struct.pack("<BBBHHH", 4, 4, bool(bonus), OPEN_COUNT, box_slot, material_slot)
    instances = equipment or {}
    return header + _reward_list(normal, instances) + b"\x00\x00" + _reward_list(bonus, instances)


def handle_use_randombox_item_expand(
    server: Any, body: bytes, *, session: Any = None
) -> tuple[list[bytes], str]:
    def failure(note: str):
        return [server._codec_response(1, OPCODE, b"\x00")], f"C1/0468 SERIA TEN FAIL {note}"

    if len(body) != REQUEST.size:
        return failure("invalid_body_length")
    list_type, box_slot, box_id, material_slot, material_id, count = REQUEST.unpack(body)
    if list_type != 4 or box_slot > 0x7FFF or count != OPEN_COUNT:
        return failure("unsupported_ten_open_request")
    maximum = resolve_seria_luck_max(box_id)
    if not maximum:
        return failure("unsupported_box")
    definition = resolve_random_box(box_id)
    if definition is None:
        return failure("box_definition_invalid")
    material = definition.sealing_removal_item
    if material is None:
        if material_slot != 0xFFFF or material_id != 0xFFFFFFFF:
            return failure("unexpected_material")
    elif material_slot > 0x7FFF or material_slot == box_slot or material_id != material.item_id:
        return failure("invalid_material_slot_or_id")
    fixed_reward_items = resolve_seria_luck_fixed_reward_items(box_id)
    character_id = _helpers.selected_character_id(session)
    if character_id is None:
        return failure("selected_character_missing")
    repo = server._repo()
    account_id = _helpers.account_id_for_character(repo, character_id)
    if account_id is None or account_id != int(getattr(server, "account_id", 0) or 0):
        return failure("character_account_mismatch")
    source_metadata = resolve_item_metadata(box_id)
    rolled_at = datetime.now()
    now_unix = int(time.time())
    normal: Counter[tuple[int, int]] = Counter()
    bonus: Counter[tuple[int, int]] = Counter()
    equipment: dict[tuple[int, int], tuple[int, int, int]] = {}
    changed: dict[int, set[int]] = defaultdict(set)
    activations: list[dict[str, Any]] = []
    luck_before = luck_after = 0
    doubled_opens: list[int] = []

    try:
        with repo.inventory_transaction_scope():
            source = repo.get_inventory_item_at(character_id, list_type=0, slot_index=box_slot)
            if (
                source is None or int(source["item_template_id"]) != box_id
                or int(source["stack_count"]) < OPEN_COUNT
            ):
                return failure("box_stack_changed_or_insufficient")
            if material is not None:
                key = repo.get_inventory_item_at(character_id, list_type=0, slot_index=material_slot)
                if (
                    key is None or int(key["item_template_id"]) != material.item_id
                    or int(key["stack_count"]) < material.count * OPEN_COUNT
                ):
                    return failure("material_stack_changed_or_insufficient")
            for opening in range(1, OPEN_COUNT + 1):
                rewards = merge_random_rewards(definition.roll(now=rolled_at, randbelow=secrets.randbelow))
                grants, _metadata = _helpers.build_random_reward_grants(
                    rewards, now_unix=now_unix, source_box_id=box_id,
                )
                if any(
                    grant.metadata.item_kind != "stackable"
                    and not (grant.metadata.is_equipment and not grant.metadata.is_avatar
                             and grant.metadata.inventory_list_type() == 0)
                    and not is_seria_mall_pet_egg(box_id, grant.metadata)
                    for grant in grants
                ):
                    raise ValueError("unsupported_batch_equipment_reward")
                okay, note, detail = repo.open_cera_package(
                    account_id=account_id,
                    character_id=character_id,
                    source_slot=box_slot,
                    expected_package_item_id=box_id,
                    grants=grants,
                    source_metadata=source_metadata,
                    allowed_source_types=(RANDOM_BOX_TYPE,),
                    material_slot=material_slot if material is not None else None,
                    expected_material_item_id=material.item_id if material is not None else 0,
                    material_count=material.count if material is not None else 0,
                    enforce_reward_job_restrictions=False,
                    activate_system_rewards=True,
                    now_unix=now_unix,
                    seria_luck_max=maximum,
                    seria_luck_double_only_item_ids=fixed_reward_items,
                    seria_luck_bonus_copies=BONUS_COPIES,
                )
                if not okay:
                    raise ValueError(note)
                multiplier = detail["reward_multiplier"]
                if opening == 1:
                    luck_before = detail["seria_luck_before"]
                luck_after = detail["seria_luck_after"]
                if multiplier > 1:
                    doubled_opens.append(opening)
                granted = tuple(
                    replace(reward, count=reward.count * (
                        min(multiplier, 2) if reward.item_id in fixed_reward_items else multiplier
                    ))
                    for reward in rewards
                )
                slots, _refresh = _helpers.resolve_random_box_display_slots(detail, granted)
                for slot, reward, awarded, grant in zip(slots, rewards, granted, detail["grants"], strict=True):
                    instances = grant.get("equipment_instances", ())
                    if instances:
                        if len(instances) != awarded.count:
                            raise ValueError("incomplete_batch_equipment_grant")
                        # Each equipment row represents a distinct committed slot. The right
                        # column shows one of the two extra copies for each base reward.
                        base_count = reward.count
                        for index, (equip_slot, seed, durability, seal) in enumerate(instances[:2 * base_count]):
                            key = (equip_slot, reward.item_id)
                            equipment[key] = (seed, durability, seal)
                            (normal if index < base_count else bonus)[key] = 1
                        continue
                    if is_seria_mall_pet_egg(box_id, _metadata[reward.item_id]):
                        pet_slots = grant["slots"]
                        if len(pet_slots) != awarded.count:
                            raise ValueError("incomplete_batch_pet_egg_grant")
                        for index, pet_slot in enumerate(pet_slots[:2 * reward.count]):
                            (normal if index < reward.count else bonus)[(pet_slot, reward.item_id)] = 1
                        continue
                    key = (slot, reward.item_id)
                    if reward.item_id in fixed_reward_items:
                        normal[key] += awarded.count
                    else:
                        normal[key] += reward.count
                        if multiplier > 1:
                            bonus[key] += reward.count
                for kind, indices in detail["changed_slots"].items():
                    changed[kind].update(indices)
                activations.extend(detail["premium_activations"])

            ack = server._codec_response(1, OPCODE, build_seria_batch_ack(
                box_slot, normal, bonus, material_slot=material_slot, equipment=equipment,
            ))
            aggregate = {
                "changed_slots": changed,
                "changed_list_types": sorted(changed),
                "premium_activations": activations,
                "system_activation_now": now_unix,
            }
            refresh, _notes = _helpers.build_changed_inventory_refreshes(
                server, repo, character_id=character_id, detail=aggregate, now_unix=now_unix
            )
            notices, _notes = _activation.build_system_reward_activation_packets(
                server, repo, detail=aggregate, account_id=account_id,
                character_id=character_id, session=session,
            )
    except Exception as exc:
        return failure(f"transaction_rolled_back {type(exc).__name__}:{exc}")

    normal_rows = [(item, count) for (_, item), count in normal.items()]
    bonus_rows = [(item, count) for (_, item), count in bonus.items()]
    contract_grants = [
        (timer["item_id"], timer["count"], timer["duration_seconds"])
        for timer in activations
    ]
    return [ack] + notices + refresh, (
        f"C1/0468 SERIA TEN OK box={box_id} slot={box_slot} opens={OPEN_COUNT} "
        f"luck={luck_before}->{luck_after} doubled={doubled_opens} "
        f"normal={normal_rows} bonus={bonus_rows} contracts={contract_grants}"
    )
