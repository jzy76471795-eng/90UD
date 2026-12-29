"""Public details for one registration. Never expose inventory tokens or raw extras."""
import re

from game.chain_loader import load_chain
from game.character.buff_skill_levels import (
    JOB_TAGS, _avatar_levels, _item_levels, _skill_options, enchant_tier,
)
from game.character.enchant_by_bead import parse_enchant_state
from game.character.item_metadata import resolve_item_metadata
from game.character.random_title_enchant import get_random_title_outcomes, random_title_keys


_ATTRIBUTES = {
    'equipment physical attack': '物理攻击力', 'equipment magical attack': '魔法攻击力',
    'separate attack': '独立攻击力', 'all elemental attack': '所有属性强化',
    'physical attack': '力量', 'magical attack': '智力',
    'physical defense': '体力', 'magical defense': '精神',
    'physical critical hit': '物理暴击率', 'magical critical hit': '魔法暴击率',
}


def _name(job, skill):
    data = load_chain('helper-skill_data.py').get_skill_static(job, skill)
    return data.name if data and data.name else '技能 ' + str(skill)


def _skill_lines(options, job, grow, skill):
    direct, ranges = options
    for source, target, bonus in direct:
        if source in (JOB_TAGS[job], 'all') and target == skill:
            yield f'{_name(job, target)} Lv.{bonus:+d}'
    for source, branch, lo, hi, amount, active, exclude_tp in ranges:
        if source in (JOB_TAGS[job], 'all') and branch in (0, grow):
            if exclude_tp == 'tp_only':
                yield f'{lo}–{hi}级特性技能 {amount:+d}'
                continue
            kind = '主动技能' if active else '技能'
            suffix = '（不含TP）' if exclude_tp else ''
            yield f'{lo}–{hi}级{kind} {amount:+d}{suffix}'


def _attributes(tier, creature):
    for key, label in _ATTRIBUTES.items():
        match = re.search(r'(?m)^\[' + re.escape(key) + r'\]\s+(-?\d+)(?=\s|$)', tier)
        if not match:
            continue
        if creature and key in ('physical attack', 'magical attack'):
            label = _ATTRIBUTES['equipment ' + key]
        unit = '%' if key.endswith('critical hit') else ''
        yield f'{label} {int(match[1]):+d}{unit}'


def describe(item, job, grow, skill):
    meta = resolve_item_metadata(item.item_id)
    result = {}
    lines = []
    card_id, upgrade = parse_enchant_state(item.extra_json)
    if card_id:
        card = resolve_item_metadata(card_id)
        tier = enchant_tier(card_id, upgrade)
        label = card.name or f'附魔卡片 {card_id}'
        level = f' +{upgrade}' if upgrade else ''
        effects = list(_skill_lines(_skill_options(tier), job, grow, skill))
        stats = list(_attributes(tier, meta.is_creature))
        result['enchant'] = dict(card_id=card_id, upgrade=upgrade, name=label,
                                 effects=effects + stats)
        lines.append('附魔  ' + label + level)
        lines.extend(effects)
        lines.extend('  '.join(stats[i:i + 2]) for i in range(0, len(stats), 2))
    table_id, row_id = random_title_keys(item.extra_json)
    if table_id:
        row = next((entry for entry in get_random_title_outcomes(table_id)
                    if entry.row_id == row_id), None)
        if row and row.job.strip('[]').lower() in JOB_TAGS:
            target = JOB_TAGS.index(row.job.strip('[]').lower())
            lines.append(f'称号附魔  {_name(target, row.skill_id)} Lv.{row.skill_levels:+d}')
    base = list(_skill_lines(_item_levels(item.item_id)[:2], job, grow, skill))
    lines.extend('装备  ' + text for text in base)
    if meta.is_avatar:
        from dataclasses import replace
        selected = int(item.option_value or 0)
        ability = None
        if meta.equipment_slot() in (3, 4):
            choices = _avatar_levels(replace(item, extra_json=None), JOB_TAGS[job], (skill,))
            if choices:
                tag, target, amount = choices[0]
                job_index = JOB_TAGS.index(tag) if tag in JOB_TAGS else job
                name = _name(job_index, target)
                ability = dict(job=job_index, skill_id=target, name=name, level_bonus=amount)
                lines.append(f'技能选项  {name} Lv.{amount:+d}')
            elif selected:
                lines.append(f'装扮选项  {selected}')
        socket = load_chain('helper-avatar_socket.py')
        blobs = socket.resolve_avatar_blobs(item.item_id, item.extra_json, metadata=meta)
        sockets = []
        for pos, (kind, emblem) in enumerate(socket.decode_socket_blob(blobs[0]) if blobs else ()):
            if not kind:
                continue
            name = resolve_item_metadata(emblem).name if emblem else ''
            sockets.append(dict(position=pos, type=kind, item_id=emblem, name=name))
            kind_label = '白金徽章孔' if kind == 0x10 else '徽章孔'
            info = (name or str(emblem)) if emblem else '空'
            lines.append(f'{kind_label}{pos + 1}  {info}')
        if not sockets and meta.equipment_slot() == 3:
            lines.append('无徽章孔')
        result.update(ability_no=selected, ability=ability, sockets=sockets)
    if lines:
        result['lines'] = [line[:100] for line in lines[:6]]
    return result
