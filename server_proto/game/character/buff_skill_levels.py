"""Read the skill-level options defined by the active equipment PVF."""
import re
from collections import Counter
from functools import lru_cache
from itertools import chain

from pvf import pvf_runtime
from game.chain_loader import load_chain
from game.character.enchant_by_bead import parse_enchant_state
from game.character.item_metadata import AURA_ATTRIBUTE_EQUIP_SLOT, resolve_item_metadata
from game.character.random_title_enchant import get_random_title_outcomes, random_title_keys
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
    r'\[skill apply condition\]\s+\[skill group\]\s+`\[(all|active)\]`\s+'
    r'\[lower bound level\]\s+(\d+)\s+\[upper bound level\]\s+(\d+)\s+\[value\]\s+(-?\d+)\s+'
    r'\[extra condition\]\s+(`\[except for ex skill\]`|`\[normal skill\]`\s+`\[ex skill\]`)'
    r'\s+\[/extra condition\]\s+\[/skill apply condition\]\s+\[skill phase\]\s+`\[all\]`',
    re.MULTILINE,
)
ENCHANT_TIER = re.compile(
    r'^\[enchant index\]\s+(\d+)\s+(.*?)^\[/enchant index\]',
    re.MULTILINE | re.DOTALL,
)


def _skill_ranges(text):
    return tuple(
        (job.lower(), int(grow), int(low), int(high), int(amount), group == 'active', 'except for ex skill' in extra)
        for job, grow, group, low, high, amount, extra in SKILL_RANGE.findall(text)
    )


_CONDITIONAL = re.compile(
    r'^\[(if|then|else|party aura|party buff|aura)\]\s*.*?^\[/\1\][ \t]*\r?$',
    re.MULTILINE | re.DOTALL | re.IGNORECASE)
_LEVEL_BLOCK = re.compile(
    r'^\[(skill levelup|all skill item container)\]\s*(.*?)^\[/\1\][ \t]*\r?$',
    re.MULTILINE | re.DOTALL | re.IGNORECASE)


def _skill_options(text):
    # Parse top-level blocks once. Some files nest the container inside
    # [skill levelup], while others place it next to the direct bonuses.
    direct, ranges = [], []
    for tag, block in _LEVEL_BLOCK.findall(_CONDITIONAL.sub('', text)):
        if tag.lower() == 'skill levelup':
            direct.extend((job.lower(), int(skill), int(amount))
                          for job, skill, amount in DIRECT_LEVEL.findall(block))
        ranges.extend(_skill_ranges(block))
    return tuple(direct), tuple(ranges)


def equipment_property_text(text, slot):
    if slot == AURA_ATTRIBUTE_EQUIP_SLOT:
        legacy_socket_count = LEGACY_AURA_SOCKET_COUNT.search(text)
        if legacy_socket_count:
            # The 90US client stops reading aura properties at this legacy tag.
            return text[:legacy_socket_count.start()]
    return text


@lru_cache(maxsize=8192)
def _item_levels(item_id):
    meta = resolve_item_metadata(item_id)
    if not meta.is_equipment or not meta.source_path:
        return (), (), frozenset()
    text = equipment_property_text(pvf_runtime.read_text(meta.source_path), meta.equipment_slot())
    direct, ranges = _skill_options(text)
    # This book describes its first line manually as EX/TP only. Do not
    # subtract it from a normal BUFF. Keep the 48-50 and 85 lines intact.
    if item_id == 100341668 and '[is skill explain by manual]' in text:
        ranges = tuple(rule[:-1] + ('tp_only',)
                       if rule == ('all', 0, 1, 80, 1, False, False) else rule
                       for rule in ranges)
    partsets = (set_id for set_id in parse_ints(extract_section(text, 'part set index')) if set_id > 0)
    return direct, ranges, frozenset(meta.set_item_ids).union(partsets)


@lru_cache(maxsize=2048)
def enchant_tier(card_id, upgrade_count):
    meta = resolve_item_metadata(card_id)
    if not meta.is_stackable or not meta.source_path:
        return ''
    table = extract_tagged_block(pvf_runtime.read_text(meta.source_path), 'enchant table')
    for index, tier in ENCHANT_TIER.findall(table):
        if int(index) == upgrade_count:
            return tier
    return ''


@lru_cache(maxsize=2048)
def _enchant_levels(card_id, upgrade_count):
    return _skill_options(enchant_tier(card_id, upgrade_count))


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
def avatar_select_ability_ids(path):
    """Ids explicitly advertised in this avatar's native checkout options."""
    body = extract_tagged_block(pvf_runtime.read_text(path), 'avatar select ability')
    return frozenset(int(value) for value in re.findall(r'(?m)^[ \t]*(\d+)\s+`\[[^\]\r\n]+\]`\s+`', body))


@lru_cache(maxsize=4096)
def _avatar_direct_skill_options(path):
    body = extract_tagged_block(pvf_runtime.read_text(path), 'avatar select ability')
    return {int(option): (job.lower(), int(skill), int(amount))
            for option, job, skill, amount in AVATAR_SKILL.findall(body)}


def shared_pants_skill_option_job_allowed(meta, option, job):
    """Check the declared skill's job for a multi-job lower avatar."""
    if (not meta.is_avatar or meta.equipment_slot() != 4
            or len(meta.usable_jobs) < 2 or not meta.source_path):
        return True
    choice = _avatar_direct_skill_options(meta.source_path).get(int(option))
    if choice is None or choice[0] in ('common', 'all'):
        return True
    return 0 <= job < len(JOB_TAGS) and choice[0] == JOB_TAGS[job]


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
    slot = meta.equipment_slot()
    if slot in (3, 4):
        choices = None
        if meta.source_path:
            group = _avatar_top_ability_case(meta.source_path) if slot == 3 else None
            if group is not None:
                choices = _avatar_ability_cases().get(group)
            if choices is None and avatar_select_ability_ids(meta.source_path):
                choices = _avatar_direct_skill_options(meta.source_path)
        if choices is not None:
            choice = choices.get(selected)
            if choice is not None:
                option_job, skill, amount = choice
                options.append((job_tag if option_job == 'common' else option_job, skill, amount))
        elif slot == 3 and selected > 0 and selected in skills:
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


DATA_BLOCK = re.compile(r'^\[skill data up\]\s*(.*?)^\[/skill data up\]', re.MULTILINE | re.DOTALL)
DATA_ROW = re.compile(
    r'`\[([^\]]+)\]`\s+(\d+)\s+`\[(?:dungeon type|all)\]`\s+'
    r'`\[([^\]]+)\]`\s+(-?\d+)\s+`([+%])`\s+(-?\d+(?:\.\d+)?)'
)

def skill_data_rows(text):
    """Read modifiers that apply in regular dungeons."""
    for block in DATA_BLOCK.findall(_CONDITIONAL.sub('', text)):
        for job, skill, field, index, operation, value in DATA_ROW.findall(block):
            yield job.lower(), int(skill), field, int(index), operation, value


@lru_cache(maxsize=8192)
def _item_skill_data(item_id):
    meta = resolve_item_metadata(item_id)
    if not meta.is_equipment or not meta.source_path:
        return ()
    text = equipment_property_text(pvf_runtime.read_text(meta.source_path), meta.equipment_slot())
    return tuple(skill_data_rows(text))


@lru_cache(maxsize=1024)
def _partset_skill_data(set_id):
    path = _partset_paths().get(set_id)
    if not path:
        return ()
    try:
        text = pvf_runtime.read_text(path)
    except KeyError:
        return ()
    return tuple(
        (int(count), job, skill, field, index, operation, float(value))
        for count, tier in SET_TIER.findall(text)
        for job, skill, field, index, operation, value in skill_data_rows(tier)
    )

def active_set_skill_data(items, job, skill):
    """List the dungeon parameter modifiers for a single skill in the effective loadout."""
    if skill is None or not 0 <= job < len(JOB_TAGS):
        return []
    pieces = Counter()
    for item in items.values():
        pieces.update(_item_levels(item.item_id)[2])
    result = []
    for set_id, count in sorted(pieces.items()):
        for threshold, source_job, target, field, index, operation, value in _partset_skill_data(set_id):
            if count >= threshold and source_job in (JOB_TAGS[job], 'all') and target == skill:
                result.append(dict(set_id=set_id, pieces=count, threshold=threshold, field=field,
                                   index=index, operation=operation, value=value))
    return result


def active_equipment_skill_data(items, job, skill, *, extra_items=()):
    """Return individual equipment and set modifiers for the selected skill."""
    if skill is None or not 0 <= job < len(JOB_TAGS):
        return []
    result = active_set_skill_data(items, job, skill)
    job_tag = JOB_TAGS[job]
    for item in chain(items.values(), extra_items):
        for source_job, target, field, index, operation, value in _item_skill_data(item.item_id):
            if target == skill and source_job in (job_tag, 'all'):
                result.append(dict(item_id=item.item_id, field=field, index=index,
                                   operation=operation, value=float(value)))
    return result


def equipment_skill_levels(items, job, grow, skills, *, extra_items=(), include_set_bonuses=True):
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
        card_id, upgrade_count = parse_enchant_state(item.extra_json)
        if card_id:
            enchant_options, enchant_ranges = _enchant_levels(card_id, upgrade_count)
            options.extend(enchant_options)
            ranges.extend(enchant_ranges)
        table_id, row_id = random_title_keys(item.extra_json)
        if table_id:
            result = next((entry for entry in get_random_title_outcomes(table_id) if entry.row_id == row_id), None)
            if result is not None:
                options.append((result.job.strip("[]").lower(), result.skill_id, result.skill_levels))
        if include_set_bonuses:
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
                totals[skill] += sum(
                    amount for _, _, low, high, amount, active_only, exclude_tp in matching
                    if low <= data.required_level <= high
                    and (not active_only or data.is_active)
                    and (data.is_tp_skill if exclude_tp == 'tp_only' else not (exclude_tp and data.is_tp_skill))
                )
    return dict(totals)
