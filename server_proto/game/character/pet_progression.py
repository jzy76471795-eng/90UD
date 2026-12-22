"""Settle ordinary equipped-pet experience and satiety."""
from bisect import bisect_right
from dataclasses import dataclass
import re
import sqlite3
from time import monotonic

from game.character.item_metadata import (
    _extract_equipment_type, _extract_int_field, _load_equipment_map,
    _parse_lst_id_path_map, _relative_script_path,
)
from game.character.payloads import build_creature_item_list
from pvf.pvf_runtime import get_shared_reader

try:
    from pymysql import MySQLError
except ImportError:
    STORAGE_ERRORS = (sqlite3.Error, RuntimeError, ValueError)
else:
    STORAGE_ERRORS = (sqlite3.Error, MySQLError, RuntimeError, ValueError)


@dataclass
class SatietyClock:
    owner: tuple[int, int]
    fighting: bool
    since: float
    remainder: float = 0


_thresholds = ()
_maximum_levels = {}
_artifact_bonuses = {}


def warmup():
    global _thresholds, _maximum_levels, _artifact_bonuses
    reader = get_shared_reader()
    thresholds = tuple(map(int, reader.read_text("creature/exptable.tbl").split()))
    if not thresholds or thresholds[0] <= 0 or any(a >= b for a, b in zip(thresholds, thresholds[1:])):
        raise ValueError("invalid creature experience table")
    species = {}
    for species_id, path in _parse_lst_id_path_map(reader.read_text("creature/creature.lst")).items():
        text = reader.read_text(_relative_script_path("creature", path))
        maximum = _extract_int_field(text, "max level")
        if maximum and "[selective grow creature]" not in text and not _extract_int_field(text, "using exp item"):
            species[species_id] = min(maximum, len(thresholds) + 1)
    equipment = {}
    artifacts = {}
    for item_id, path in _load_equipment_map(reader).items():
        normalized = path.replace("\\", "/").lower()
        if not any("creature" in component or "pet" in component for component in normalized.split("/")[:-1]):
            continue
        text = reader.read_text(_relative_script_path("equipment", path))
        equipment_type = _extract_equipment_type(text)
        if equipment_type in {"[artifact red]", "[artifact blue]", "[artifact green]"}:
            match = re.search(r"(?m)^\[creature experience amount rate\]\s*\n\s*(-?\d+(?:\.\d+)?)", text)
            if match:
                artifacts[item_id] = (_extract_int_field(text, "creature minimum level") or 0, float(match[1]))
            continue
        if equipment_type != "[creature]" or _extract_int_field(text, "sub type") == 1:
            continue
        species_id = _extract_int_field(text, "creature species")
        if species_id in species:
            equipment[item_id] = species[species_id]
    if not equipment:
        raise ValueError("no ordinary creature equipment definitions")
    _thresholds, _maximum_levels, _artifact_bonuses = thresholds, equipment, artifacts
    return dict(ok=1, thresholds=len(thresholds), ordinary_pets=len(equipment), bonus_artifacts=len(artifacts))


def _change(repo, owner, *, exp=0, satiety=0, revive=False):
    cid, aid = owner
    with repo.inventory_transaction_scope() as conn:
        row = conn.execute(
            "SELECT e.item_id,p.creature_key,p.field04,p.progress_value,p.field_after_value "
            "FROM character_equipped_entries e "
            "JOIN character_creatures p ON p.character_id=e.character_id AND p.creature_key=e.marker_16 "
            "JOIN characters c ON c.character_id=e.character_id "
            "WHERE e.character_id=? AND c.account_id=? AND c.delete_flag=0 AND e.slot=26",
            (cid, aid),
        ).fetchone()
        if row is None:
            return None
        item_id, key, previous_food, previous_exp, previous_level = map(int, row)
        maximum = _maximum_levels.get(item_id)
        if maximum is None:
            return None
        food = min(100, max(0, previous_food + satiety))
        if revive and food == 0:
            food = 1
        total, level = previous_exp, previous_level
        if exp > 0 and food > 0 and level < maximum:
            if _artifact_bonuses:
                worn = conn.execute(
                    "SELECT item_id FROM character_equipped_entries WHERE character_id=? AND slot IN (27,28,29)",
                    (cid,),
                )
                bonus = sum(rate for minimum, rate in
                            (_artifact_bonuses.get(int(row[0]), (0, 0)) for row in worn)
                            if level >= minimum)
                exp = max(0, exp + int(exp * bonus / 100))
            ceiling = _thresholds[maximum - 2]
            total = max(total, min(ceiling, total + exp))
            level = max(level, min(maximum, bisect_right(_thresholds, total) + 1))
        changed = (food, total, level) != (previous_food, previous_exp, previous_level)
        if changed:
            conn.execute(
                "UPDATE character_creatures SET field04=?,progress_value=?,field_after_value=? "
                "WHERE character_id=? AND creature_key=?",
                (food, total, level, cid, key),
            )
    return level, food, changed


def _owner(session):
    cid = getattr(session, "selected_character_id", None)
    aid = getattr(session, "account_id", None)
    return (int(cid), int(aid)) if cid and aid else None


def _fight(session):
    return bool(getattr(session, "in_dungeon_run", False) and getattr(session, "_ordinary_fatigue_run", None))


def _project(server, session, owner, level):
    if level is None:
        return ()
    session.equipped_creature_level = level
    body = build_creature_item_list(server._repo().list_creature_states(owner[0]))
    return (server._codec_response(0, 0x0069, body),)


def record_room_debit(session, token, cell, spent):
    ledger = getattr(session, "_pet_room_debits", None)
    if ledger is None or ledger[0] != token:
        ledger = (token, {})
        session._pet_room_debits = ledger
    ledger[1].setdefault(cell, spent)


def queue_room_clear(session, cell):
    run = getattr(session, "_ordinary_fatigue_run", None)
    ledger = getattr(session, "_pet_room_debits", None)
    if not run or not ledger or run[0] != ledger[0]:
        return
    spent = ledger[1].pop(cell, 0)
    if spent:
        pending = getattr(session, "_pet_room_rewards", None)
        if pending is None or pending[0] != run[0]:
            pending = (run[0], [])
            session._pet_room_rewards = pending
        pending[1].append(spent)


def room_clear_packets(server, session, cell):
    queue_room_clear(session, cell)
    return _safe_settle(server, session, monotonic())


def reset_satiety_clock(session):
    session._pet_satiety_clock = None


def _settle(server, session, owner, now):
    fighting = _fight(session)
    clock = getattr(session, "_pet_satiety_clock", None)
    if clock is None or clock.owner != owner:
        clock = SatietyClock(owner, fighting, now)
        session._pet_satiety_clock = clock
    elapsed = max(0, now - clock.since)
    accrued = clock.remainder + elapsed * (-1 / 60 if clock.fighting else 1 / 360)
    steps = int(accrued)
    mode_changed = clock.fighting != fighting
    pending = getattr(session, "_pet_room_rewards", None)
    run = getattr(session, "_ordinary_fatigue_run", None)
    rewards = pending[1] if pending and run and pending[0] == run[0] else []
    revive = mode_changed and not fighting
    if not steps and not rewards and not revive:
        clock.fighting, clock.since, clock.remainder = fighting, now, accrued
        return ()
    result = _change(server._repo(), owner, exp=sum(rewards), satiety=steps, revive=revive)
    rewards.clear()
    clock.fighting, clock.since, clock.remainder = fighting, now, accrued - steps
    if result is None:
        clock.remainder = 0
        return ()
    level, food, changed = result
    if revive or food == 0 and clock.remainder < 0 or food == 100 and clock.remainder > 0:
        clock.remainder = 0
    return _project(server, session, owner, level) if changed else ()


def _safe_settle(server, session, now):
    if not _maximum_levels:
        return ()
    owner = _owner(session)
    if owner is None:
        reset_satiety_clock(session)
        return ()
    if now < getattr(session, "_pet_retry_after", 0):
        return ()
    try:
        return _settle(server, session, owner, now)
    except STORAGE_ERRORS as exc:
        session._pet_retry_after = now + 3
        server.log("[PetProgression] settlement deferred: " + type(exc).__name__)
        return ()


def pump(server, session, client, *, now=None):
    packets = _safe_settle(server, session, monotonic() if now is None else now)
    for packet in packets:
        client.sendall(packet)
