"""Read the random title-enchant choices from the equipped server PVF."""
from dataclasses import dataclass
from functools import lru_cache
import json
from random import SystemRandom
import re
import struct

from pvf import pvf_runtime


# Items directly granted by the Albion title-bead selection box (490700981).
ALBION_TITLE_BEAD_IDS = frozenset((490700960, *range(490700964, 490700977)))
RANDOM_TITLE_BEAD_IDS = ALBION_TITLE_BEAD_IDS | frozenset(range(490702028, 490702043))
# The Albion title box (490700980) offers two additional title templates in RC9.
# These are distinct from the older same-name templates in the bead PVF.
ALBION_PACKAGE_TITLE_IDS = frozenset((400330101, 400330994, 400330995))
_RANDOM = SystemRandom()
_TABLE_PATH = "etc/randomtitleenchant.etc"
_BLOCK = re.compile(r"\[index\]\s*(\d+)\s+(.*?)\[/index\]", re.DOTALL)
_ROW = re.compile(r"(\d+)\s+(\d+)\s+(\d+)\s+`(\[[^]]+\])`\s+(\d+)\s+(\d+)")
_TITLE_RULE = re.compile(r"\[random title enchant\]\s*(\d+)\b")
_TARGETS = re.compile(r"\[bead limited usable item\]\s*([\d\s]+)\[/bead limited usable item\]")
RANDOM_TITLE_ENTRY108_OFFSET = 0x56


@dataclass(frozen=True)
class RandomTitleOutcome:
    row_id: int
    weight: int
    job: str
    skill_id: int
    skill_levels: int


@dataclass(frozen=True)
class RandomTitleRule:
    table_id: int
    targets: frozenset[int]


def read_random_title_rule(bead_metadata):
    reader = pvf_runtime.get_shared_reader()
    if reader is None or not bead_metadata.source_path:
        return None
    source = reader.read_text(bead_metadata.source_path)
    table = _TITLE_RULE.search(source)
    targets = _TARGETS.search(source)
    if table is None or targets is None:
        return None
    table_id = int(table[1])
    if not 1 <= table_id <= 0xFFFF:
        return None
    target_ids = frozenset(map(int, targets[1].split()))
    if bead_metadata.item_id in ALBION_TITLE_BEAD_IDS and 400330101 in target_ids:
        target_ids |= ALBION_PACKAGE_TITLE_IDS
    return RandomTitleRule(table_id, target_ids)


@lru_cache(maxsize=4)
def _tables(source):
    return {int(index): body for index, body in _BLOCK.findall(source)}


@lru_cache(maxsize=64)
def _choices(body):
    outcomes = []
    cursor = 0
    while cursor < len(body):
        match = _ROW.match(body, cursor)
        if match is None:
            raise ValueError("Unexpected row in PVF random title enchant table")
        row, count, weight, job, skill, levels = match.groups()
        if int(count) != 1 or not 1 <= int(row) <= 0xFFFF:
            raise ValueError("Unsupported random title enchant row")
        outcomes.append(RandomTitleOutcome(int(row), int(weight), job, int(skill), int(levels)))
        cursor = match.end()
        while cursor < len(body) and body[cursor].isspace():
            cursor += 1
    return tuple(outcomes)


def get_random_title_outcomes(table_id):
    reader = pvf_runtime.get_shared_reader()
    if reader is None:
        return ()
    source = _tables(reader.read_text(_TABLE_PATH)).get(table_id)
    return _choices(source.strip()) if source else ()


def roll_random_title_outcome(table_id, *, randrange=_RANDOM.randrange):
    outcomes = get_random_title_outcomes(table_id)
    total = sum(outcome.weight for outcome in outcomes)
    if not total:
        return None
    position = randrange(total)
    for outcome in outcomes:
        position -= outcome.weight
        if position < 0:
            return outcome
    raise RuntimeError("Invalid random title enchant result")


def resolve_random_title_enchant(rule, target_item_id):
    if target_item_id not in rule.targets:
        return None
    result = roll_random_title_outcome(rule.table_id)
    if result is None:
        raise ValueError("Random title PVF table contains no eligible result")
    return dict(table_id=rule.table_id, row_id=result.row_id, job=result.job,
                skill_id=result.skill_id, skill_levels=result.skill_levels)


def random_title_keys(raw_extra_json):
    try:
        data = raw_extra_json if isinstance(raw_extra_json, dict) else json.loads(raw_extra_json or "{}")
        random_title = data["enchant"]["random_title"]
        table_id, row_id = int(random_title["table_id"]), int(random_title["row_id"])
        if 1 <= table_id <= 0xFFFF and 1 <= row_id <= 0xFFFF:
            return table_id, row_id
    except (KeyError, TypeError, ValueError, OverflowError):
        pass
    return 0, 0


def apply_random_title_to_entry108(entry, raw_extra_json):
    table_id, row_id = random_title_keys(raw_extra_json)
    if table_id and row_id:
        # The native item constructor copies this pair into the title effect object.
        struct.pack_into("<HH", entry, RANDOM_TITLE_ENTRY108_OFFSET, table_id, row_id)
