"""Atomic gameplay rules for the three cash-shop profession-change books."""
from __future__ import annotations

import logging
import sqlite3
from dataclasses import dataclass
from typing import Any

from game.chain_loader import load_chain
from game.character.item_metadata import resolve_item_metadata
from game.quest.quest_rewards import resolve_quest_reward
from game.shop.cera_package_index import resolve_cera_package

BOOK_LEVELS = {
    2660702: (15, 50),
    2660779: (51, 70),
    10094714: (71, 90),
}
CLASS_CHANGE_ACTION = "[class change]"
CLASS_CHANGE_PACKAGE_IDS = range(50_065_001, 50_065_040)
_MAIN_BAG = 0
_LOG = logging.getLogger(__name__)


@dataclass(frozen=True)
class BookChangeResult:
    ok: bool
    note: str
    item_id: int = 0
    slot_index: int = -1
    remaining: int = 0
    job: int = 0
    level: int = 0
    previous_grow_type: int = 0
    new_grow_type: int = 0
    skills: tuple = ()
    remaining_sp: int = 0
    remaining_tp: int = 0


class BookChangeRejected(ValueError):
    """A settlement failure that must unwind the borrowed transaction."""


def book_level_allowed(item_id: int, level: int) -> bool:
    low, high = BOOK_LEVELS[int(item_id)]
    return low <= int(level) <= high


def resolve_class_change_book_id(item_id: int, *, package=None) -> int | None:
    """Find the single profession book delivered directly or by a dedicated offer."""
    if item_id in BOOK_LEVELS:
        return item_id
    if item_id not in CLASS_CHANGE_PACKAGE_IDS:
        return None
    definition = package if package is not None else resolve_cera_package(item_id)
    if definition is not None and len(definition.rewards) == 1:
        reward = definition.rewards[0]
        if reward.count == 1 and reward.item_id in BOOK_LEVELS:
            return reward.item_id
    raise BookChangeRejected("class_change_book_package_invalid")


def settle_class_change_book(
    repo: Any, settle, *, character_id: int, book_id: int, required_job_metadata=None, **kwargs
):
    """Gate native package purchase or opening inside the same settlement transaction."""
    try:
        with repo.inventory_transaction_scope() as conn:
            row = conn.execute(
                "SELECT job, level FROM characters WHERE character_id = ? AND delete_flag = 0",
                (int(character_id),),
            ).fetchone()
            if row is None:
                raise BookChangeRejected("class_change_book_character_missing")
            level = int(row["level"])
            if not book_level_allowed(book_id, level):
                low, high = BOOK_LEVELS[book_id]
                raise BookChangeRejected(f"class_change_book_level_not_allowed level={level} range={low}-{high}")
            job = int(row["job"])
            if not resolve_item_metadata(book_id).is_job_allowed(job):
                raise BookChangeRejected("class_change_book_job_not_allowed")
            if required_job_metadata is not None and not required_job_metadata.is_purchase_job_allowed(job):
                raise BookChangeRejected("class_change_book_job_not_allowed")
            ok, note, detail = settle(character_id=character_id, **kwargs)
            if not ok:
                raise BookChangeRejected(note)
            return ok, note, detail
    except BookChangeRejected as exc:
        return False, str(exc), {}
    except (sqlite3.Error, OSError, RuntimeError, ValueError):
        _LOG.exception("Profession-change book settlement failed for character %s", character_id)
        return False, "class_change_book_settlement_failed", {}


def _target_grow(job_change, job: int, current_grow: int, target_branch: int) -> int:
    first, awakening = job_change.decode_grow_type(current_grow)
    if not first:
        raise BookChangeRejected("class_change_not_advanced")
    if first == target_branch:
        raise BookChangeRejected("class_change_same_profession")
    profession = next((row for row in job_change.load_profession_catalog() if row["job_id"] == job), None)
    branches = {int(row["grow_number"]): row for row in (profession["branches"] if profession else ())}
    target = branches.get(target_branch)
    if first not in branches or target is None:
        raise BookChangeRejected("class_change_invalid_profession")
    for branch in (branches[first], target):
        if awakening and not any(row["grow_number"] == awakening for row in branch["awakenings"]):
            raise BookChangeRejected("class_change_invalid_awakening")
    return job_change.encode_grow_type(target_branch, awakening)


def apply_class_change_book(
    repo: Any, *, account_id: int, character_id: int, slot_index: int, target_branch: int,
    expected_item_id: int | None = None, expected_previous_grow_type: int | None = None,
    now_unix: int | None = None,
) -> BookChangeResult:
    """Validate an owned book, then consume and replace the character state together."""
    cid, slot, target = int(character_id), int(slot_index), int(target_branch)
    if cid <= 0 or int(account_id) <= 0 or not 2 <= slot <= 0xFFFF or not 1 <= target <= 0xF:
        return BookChangeResult(False, "class_change_invalid_request")
    if getattr(repo, "is_pvp_skill_profile", False) is True:
        return BookChangeResult(False, "class_change_requires_town")

    job_change = load_chain("helper-job_change.py")
    skill_points = load_chain("helper-skill_points.py")
    try:
        with repo.inventory_transaction_scope() as conn:
            record = conn.execute(
                "SELECT account_id, job, grow_type, level, bonus_sp, bonus_tp "
                "FROM characters WHERE character_id = ? AND delete_flag = 0",
                (cid,),
            ).fetchone()
            if record is None or int(record["account_id"]) != int(account_id):
                raise BookChangeRejected("class_change_character_not_owned")
            job, level, previous = (int(record[key]) for key in ("job", "level", "grow_type"))
            if expected_previous_grow_type is not None and previous != expected_previous_grow_type:
                raise BookChangeRejected("class_change_state_changed")

            item = repo.get_inventory_item_at(cid, list_type=_MAIN_BAG, slot_index=slot, now_unix=now_unix)
            if not item or item["item_kind"] != "stackable" or int(item["stack_count"]) < 1:
                raise BookChangeRejected("class_change_book_missing_or_expired")
            item_id = int(item["item_template_id"])
            if item_id not in BOOK_LEVELS or (expected_item_id is not None and item_id != expected_item_id):
                raise BookChangeRejected("class_change_wrong_book")
            meta = resolve_item_metadata(item_id)
            if meta.action_type != CLASS_CHANGE_ACTION or not meta.is_job_allowed(job):
                raise BookChangeRejected("class_change_book_job_not_allowed")
            if not book_level_allowed(item_id, level):
                raise BookChangeRejected("class_change_book_level_not_allowed")

            new_grow = _target_grow(job_change, job, previous, target)
            for _, quest_id, _ in repo.list_active_quests(cid):
                reward = resolve_quest_reward(
                    quest_id, player_level=level, player_job=job, player_grow_type=previous
                )
                if reward.chain_type in (1, 2):
                    raise BookChangeRejected("class_change_profession_quest_active")

            first, awakening = job_change.decode_grow_type(new_grow)
            skills = tuple(job_change.build_job_change_skill_snapshot(
                job, first_grow=first, second_grow=awakening, level=level
            ))
            if not skills:
                raise BookChangeRejected("class_change_missing_skill_profile")
            total_sp = skill_points.total_sp_for_level(level, int(record["bonus_sp"] or 0))
            total_tp = skill_points.total_tp_for_level(level, int(record["bonus_tp"] or 0))
            old_points = repo.get_character_skill_points(cid) or {}

            ok, note, consumed = repo.consume_stackable_at(
                cid, list_type=_MAIN_BAG, slot_index=slot, expected_item_id=item_id, count=1
            )
            if not ok or int(consumed.get("removed") or 0) != 1:
                raise BookChangeRejected(f"class_change_consume_failed:{note}")
            if repo.update_character_grow_type(cid, new_grow) != 1:
                raise BookChangeRejected("class_change_grow_update_failed")
            if repo.replace_character_skills(cid, skills, clear_all_pages=True) != len(skills):
                raise BookChangeRejected("class_change_skill_update_failed")
            if not repo.upsert_character_skill_points(
                cid, total_sp=total_sp, remaining_sp=total_sp,
                total_tp=total_tp, remaining_tp=total_tp, synced_level=level,
                total_sfp=int(old_points.get("total_sfp") or 0),
                remaining_sfp=int(old_points.get("remaining_sfp") or 0),
            ):
                raise BookChangeRejected("class_change_points_update_failed")
            return BookChangeResult(
                True, "class_change_book_consumed", item_id, slot, int(consumed["remaining"]),
                job, level, previous, new_grow, skills, total_sp, total_tp,
            )
    except BookChangeRejected as exc:
        return BookChangeResult(False, str(exc))
    except Exception:
        _LOG.exception("Profession-change book transaction failed for character %s", cid)
        return BookChangeResult(False, "class_change_transaction_failed")
