"""Read the skill-level options defined by the active equipment PVF."""
import re
from collections import Counter
from functools import lru_cache
from itertools import chain

from pvf import pvf_runtime
from game.chain_loader import load_chain
from game.character.item_metadata import AURA_ATTRIBUTE_EQUIP_SLOT, resolve_item_metadata
from game.drop.pvf_section import extract_section, extract_tagged_block, parse_ints


JOB_TAGS = (
    'swordman', 'fighter', 'gunner', 'mage', 'priest', 'at gunner', 'thief',
    'at fighter', 'at mage', 'demonic swordman', 'creator mage', 'at swordman',
    'knight', 'demonic lancer', 'at priest',
)
DIRECT_LEVEL = re.compile(r'\x60\[([^\]]+)\]\x60\s+(-?\d+)\s+(-?\d+)(?=\s|$)')
AVATAR_CASE = re.compile(r'^\[ability case\]\s*\n\s*(\d+)\s+(.*?)^\[/ability case\]', re.MULTILINE | re.DOTALL)
AVATAR_SKILL = re.compile(r'^\s*(\d+)\s+`\[SKILL_LEVEL\]`\s+`\[([^\]]+)\]`\s+(-?\d+)\s+(-?\d+)\s*$', re.MULTILINE)
SET_ENTRY = re.compile(r'^\[equipment part set\]\s*\n\s*(\d+)\s+\x60([^\x60]+)\x60', re.MULTILINE)
SET_TIER = re.compile(r'^\[piece set ability\]\s*\n\s*(\d+)\s+(.*?)^\[/piece set ability\]', re.MULTILINE | re.DOTALL)
LEGACY_AURA_SOCKET_COUNT = re.compile(r'^\[avatar emblem socket num\][ \t]*\r?$', re.MULTILINE)
SKILL_RANGE = re.compile(
    r'^\[all skill item\]\s+\[item growtype\]\s+`\[([^\]]+)\]`\s+(\d+)\s+'
    r'\[skill apply condition\]\s+\[skill group\]\s+`\[all\]`\s+'
    r'\[lower bound level\]\s+(\d+)\s+\[upper bound level\]\s+(\d+)\s+\[value\]\s+(-?\d+)\s+'
    r'\[extra condition\]\s+(`\[except for ex skill\]`|`\[normal skill\]`\s+`\[ex skill\]`)'
    r'\s+\[/extra condition\]\s+\[/skill apply condition\]\s+\[skill phase\]\s+`\[all\]`',
    re.MULTILINE,
)


def _skill_options(text):
    options = extract_tagged_block(text, 'skill levelup')
    direct = tuple((job.lower(), int(skill), int(amount)) for job, skill, amount in DIRECT_LEVEL.findall(options))
    ranges = tuple((job.lower(), int(grow), int(low), int(high), int(amount), 'except for ex skill' in extra)
                   for job, grow, low, high, amount, extra in SKILL_RANGE.findall(text))
    return direct, ranges


@lru_cache(maxsize=8192)
def _item_levels(item_id):
    meta = resolve_item_metadata(item_id)
    if not meta.is_equipment or not meta.source_path:
        return (), (), frozenset()
    text = pvf_runtime.read_text(meta.source_path)
    if meta.equipment_slot() == AURA_ATTRIBUTE_EQUIP_SLOT:
        legacy_socket_count = LEGACY_AURA_SOCKET_COUNT.search(text)
        if legacy_socket_count:
            # The 90US client stops reading aura properties at this legacy tag.
            text = text[:legacy_socket_count.start()]
    direct, ranges = _skill_options(text)
    partsets = (set_id for set_id in parse_ints(extract_section(text, 'part set index')) if set_id > 0)
    return direct, ranges, frozenset(meta.set_item_ids).union(partsets)


@lru_cache(maxsize=2048)
def _emblem_levels(emblem_id):
    meta = resolve_item_metadata(emblem_id)
    if not meta.is_stackable or not meta.source_path or not (meta.stackable_type or "").startswith("[avatar emblem]"):
        return ()
    return _skill_options(pvf_runtime.read_text(meta.source_path))[0]


@lru_cache(maxsize=1)
def _avatar_ability_cases():
    cases = {}
    for group, block in AVATAR_CASE.findall(pvf_runtime.read_text('skill/abilitydatas.dat')):
        cases[int(group)] = {
            int(option): (job.lower(), int(skill), int(amount))
            for option, job, skill, amount in AVATAR_SKILL.findall(block)
        }
    return cases


@lru_cache(maxsize=4096)
def _avatar_top_ability_case(path):
    values = parse_ints(extract_section(pvf_runtime.read_text(path), 'ability case index'))
    return values[0] if values else None


def _avatar_levels(item, job_tag, skills):
    meta = resolve_item_metadata(item.item_id)
    if not meta.is_avatar:
        return ()
    options = []
    selected = int(item.option_value or 0)
    if meta.equipment_slot() == 3:
        group = _avatar_top_ability_case(meta.source_path) if meta.source_path else None
        choices = _avatar_ability_cases().get(group) if group is not None else None
        if choices is not None:
            choice = choices.get(selected)
            if choice is not None:
                options.append(choice)
        elif selected > 0 and selected in skills:
            options.append((job_tag, selected, 1))
    if item.extra_json:
        socket = load_chain('helper-avatar_socket.py')
        blobs = socket.resolve_avatar_blobs(item.item_id, item.extra_json, metadata=meta)
        if blobs is not None:
            for socket_type, emblem_id in socket.decode_socket_blob(blobs[0]):
                if socket_type and emblem_id:
                    options.extend(_emblem_levels(emblem_id))
    return tuple(options)


@lru_cache(maxsize=1)
def _partset_paths():
    text = pvf_runtime.read_text('etc/equipmentpartset.etc')
    return {int(set_id): 'equipment/' + path.lower() for set_id, path in SET_ENTRY.findall(text)}


@lru_cache(maxsize=1024)
def _partset_levels(set_id):
    path = _partset_paths().get(set_id)
    if path is None:
        return ()
    try:
        text = pvf_runtime.read_text(path)
    except KeyError:
        return ()
    return tuple((int(count), direct, ranges) for count, tier in SET_TIER.findall(text)
                 for direct, ranges in (_skill_options(tier),) if direct or ranges)


def equipment_skill_levels(items, job, grow, skills, *, extra_items=()):
    """Total item and active piece-set skill levels for the selected loadout."""
    if not skills or not 0 <= job < len(JOB_TAGS):
        return {}
    job_tag = JOB_TAGS[job]
    totals = Counter()
    set_parts = Counter()
    options = []
    ranges = []
    for item in chain(items.values(), extra_items):
        direct, item_ranges, partsets = _item_levels(item.item_id)
        options.extend(direct)
        options.extend(_avatar_levels(item, job_tag, skills))
        ranges.extend(item_ranges)
        set_parts.update(partsets)
    for set_id, pieces in set_parts.items():
        for threshold, tier, tier_ranges in _partset_levels(set_id):
            if pieces >= threshold:
                options.extend(tier)
                ranges.extend(tier_ranges)
    for option_job, skill, amount in options:
        if option_job in (job_tag, 'all') and skill in skills:
            totals[skill] += amount
    matching = [rule for rule in ranges if rule[0] in (job_tag, 'all') and rule[1] in (0, grow)]
    if matching:
        definitions = load_chain('helper-skill_data.py')
        for skill in skills:
            data = definitions.get_skill_static(job, skill)
            if data is not None:
                totals[skill] += sum(amount for _, _, low, high, amount, exclude_tp in matching
                                     if low <= data.required_level <= high and not (exclude_tp and data.is_tp_skill))
    return dict(totals)
