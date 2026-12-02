"""Collection box and Buff register operations on the authenticated Game session."""
from dataclasses import replace
from time import time

from game.chain_loader import load_chain
from game.character.collectbox_buff import (
    BUFF_SLOTS, WORN_LIST, BuffRegistration, CollectionBoxes,
    FeatureError, load_catalog, require_actor,
)
from game.character.character_stats import decode_grow_type
from game.character.item_metadata import resolve_item_metadata
from game.quest.quest_common import env_bool

VIEW_ACTIONS = frozenset(('collectbox-status', 'buff-register-status'))
TARGET_ACTIONS = {
    'collectbox-select': 1,
    'collectbox-insert': 3,
    'buff-register-select': 2,
    'buff-register-items': 2,
    'buff-register-insert': 5,
    'buff-register-clear': 2,
}
ACTIONS = VIEW_ACTIONS | frozenset(TARGET_ACTIONS)
ALL_BUFF_SLOTS = 0xFFFFFFFF


def enabled():
    return env_bool('USDOF_COLLECTBOX_BUFF', True)


def collection_bonuses_for_character(repo, character):
    account_id = int(getattr(character, 'account_id', 0) or 0)
    if repo is not None and account_id and enabled():
        return CollectionBoxes(repo, load_catalog()).bonuses(int(character.character_id), account_id)
    return None


def _collection_state(repo, actor, catalog):
    boxes = CollectionBoxes(repo, catalog)
    selected, registered = boxes.state(*actor)
    expiration = boxes.expirations(*actor)
    box = catalog.boxes[selected]
    available = {}
    now = int(time())
    if expiration[selected] > now:
        for row in repo.list_inventory_items(actor[0], list_type=0):
            item_id = row['item_template_id']
            if (item_id in box.items and row['item_kind'] == 'stackable' and row['stack_count'] > 0
                    and not (row['expire_time'] or row['sort_lock_flag'] or row['equipment_lock_id'])):
                available.setdefault(item_id, row['slot_index'])
    return {
        'selected': selected,
        'boxes': [
            {'id': key, 'title': value.title, 'expires': expiration[key],
             'registered': len(registered[key]), 'total': len(value.items)}
            for key, value in catalog.boxes.items()
        ],
        'items': [
            {'item_id': item.item_id, 'name': item.name, 'row': item.row, 'column': item.column,
             'bonus': catalog.bonuses[item.bonus], 'registered': item.item_id in registered[selected],
             'inventory_slot': available.get(item.item_id)}
            for item in box.items.values()
        ],
        'bonuses': boxes.bonuses(*actor, now=now),
    }


def _buff_state(repo, actor, catalog):
    buffs = BuffRegistration(repo, catalog)
    allowed, pages = buffs.state(*actor)
    with repo.open() as conn:
        role = require_actor(conn, *actor)
        grow, _ = decode_grow_type(role['grow_type'])
        levels = dict(conn.execute(
            'SELECT skill_id, MAX(level) FROM character_skills WHERE character_id=? GROUP BY skill_id',
            (actor[0],),
        ))
        options, worn = buffs.level_options(conn, actor[0], role, allowed, pages)
    return {
        'job': role['job'], 'grow': grow, 'role_level': role['level'],
        'skills': [{'id': skill, 'name': name,
                    'level': max(1, min(255, levels[skill] + options.get(skill, 0))),
                    'level_bonus': options.get(skill, 0),
                    'level_delta': options.get(skill, 0) - worn.get(skill, 0)}
                   for skill, name in sorted(allowed.items()) if skill in levels],
        'slots': sorted(BUFF_SLOTS),
        'pages': [
            {'page': page, 'skill': skill, 'items': [
                {'item_id': value.item_id, 'list_type': value.list_type,
                 'source_slot': value.source_slot, 'target_slot': value.target_slot,
                 'name': resolve_item_metadata(value.item_id).name}
                for _, value in sorted(items.items())
            ]}
            for page, (skill, items) in pages.items()
        ],
    }


def _dungeon_skill_deltas(repo, actor):
    buffs = BuffRegistration(repo, load_catalog())
    allowed, pages = buffs.state(*actor)
    if not any(items for _, items in pages.values()):
        return {}
    with repo.open() as conn:
        role = require_actor(conn, *actor)
        projected, worn = buffs.level_options(conn, actor[0], role, allowed, pages)
    return {skill: level - worn.get(skill, 0) for skill, level in projected.items()
            if level != worn.get(skill, 0)}


def _apply_skill_deltas(skills, delta):
    if not delta:
        return skills
    return [replace(skill, level=max(1, min(255, skill.level + delta[skill.skill_id])))
            if skill.skill_id in delta else skill for skill in skills]


def project_dungeon_peer_skills(repo, actor, skills):
    """Share the same registered skill levels with peers entering combat."""
    if not skills or not enabled():
        return skills
    try:
        return _apply_skill_deltas(skills, _dungeon_skill_deltas(repo, actor))
    except FeatureError:
        return skills


def preserve_dungeon_skill_projection(repo, session, character_id, skills):
    """Reapply the registered levels when a running dungeon refreshes its skill list."""
    account_id = int(getattr(session, 'account_id', 0) or 0)
    if (not account_id or not getattr(session, 'in_dungeon_run', False)
            or getattr(session, 'buff_projected_character_id', None) != character_id or not enabled()):
        return skills
    return _apply_skill_deltas(skills, _dungeon_skill_deltas(repo, (character_id, account_id)))


def dungeon_skill_projection(repo, actor, *, restore=False):
    """Build the enter/leave skill snapshot without changing the learned levels."""
    delta = {} if restore else _dungeon_skill_deltas(repo, actor)
    if not restore and not delta:
        return None
    with repo.open() as conn:
        role = require_actor(conn, *actor)
    rows = repo.load_character_skills(actor[0], page=0, expected_job=role['job'])
    if not rows:
        return None
    points = repo.get_character_skill_points(actor[0])
    if points is None:
        skill_points = load_chain('helper-skill_points.py')
        state = skill_points.resolve_skill_point_protocol_state(
            level=role['level'], character_id=actor[0], repo=repo, job=role['job'])
        remaining_sp, remaining_tp = state.page0_sp, state.page0_tp
    else:
        remaining_sp, remaining_tp = points['remaining_sp'], points['remaining_tp']
    helper = load_chain('helper-character_skills.py')
    skills = _apply_skill_deltas(helper.rows_to_initial_skills(rows), delta)
    from game.character.payloads import build_skillinfo_from_pvf
    return build_skillinfo_from_pvf(
        skills, page0_sp=remaining_sp, page1_sp=remaining_sp,
        page0_tp=remaining_tp, page1_tp=remaining_tp)


def _buff_choices(repo, actor, catalog, page, slot):
    if page not in (1, 2) or (slot != ALL_BUFF_SLOTS and slot not in BUFF_SLOTS):
        raise FeatureError('BUFF 页或装备部位无效。')
    buffs = BuffRegistration(repo, catalog)
    now = int(time())
    choices = []
    with repo.open() as conn:
        role = require_actor(conn, *actor)
        if buffs._skill_for_page(conn, actor[0], page) not in buffs._eligible(conn, actor[0], role):
            raise FeatureError('请先选一个角色已学习的 BUFF 技能。')
        rows = conn.execute(
            "SELECT list_type, slot_index, item_template_id AS item_id, expire_time, item_uid "
            "FROM character_items WHERE owner_scope='character' AND owner_id=? AND character_id=? "
            "AND list_type IN (0, 1, 7) AND item_kind IN ('equipment', 'avatar', 'pet') AND stack_count=1 "
            "UNION ALL SELECT 3, slot, item_id, expire_time, 0 "
            "FROM character_equipped_entries WHERE character_id=? AND (? OR slot=?) ORDER BY 1, 2",
            (actor[0], actor[0], actor[0], slot == ALL_BUFF_SLOTS, slot),
        )
        for row in rows:
            if 0 < row['expire_time'] <= now:
                continue
            candidate = resolve_item_metadata(row['item_id'])
            actual_slot = row['slot_index'] if row['list_type'] == WORN_LIST else candidate.equipment_slot()
            if (candidate.is_equipment and actual_slot in BUFF_SLOTS
                    and (slot == ALL_BUFF_SLOTS or actual_slot == slot)
                    and candidate.can_equip(job=role['job'], level=role['level'], equip_slot=actual_slot)[0]):
                choices.append({
                    'name': candidate.name, 'item_id': candidate.item_id, 'source_slot': row['slot_index'],
                    'list_type': row['list_type'], 'source_uid': row['item_uid'],
                })
    return choices


def execute(game, session, action, args):
    if not enabled():
        raise FeatureError('收集箱与 BUFF 登记尚未启用。')
    actor = (int(session.selected_character_id), int(session.account_id))
    repo, catalog = game._repo(), load_catalog()
    packets = []
    if action.startswith('collectbox-'):
        boxes = CollectionBoxes(repo, catalog)
        if action == 'collectbox-select':
            boxes.select(*actor, *args)
            session.collectbox_expiry_watch = None
        elif action == 'collectbox-insert':
            _, slot, item_id = args
            count = boxes.register(*actor, *args)
            session.collectbox_expiry_watch = None
            payloads = load_chain('helper-dungeon_payloads.py')
            body = (payloads.build_item_list_update_000e([(slot, item_id, count, 0)], list_type=0)
                    if count else payloads.build_item_list_clear_slot_000e(slot, list_type=0))
            packets.append(game._codec_response(0, 0x000E, body))
        state = _collection_state(repo, actor, catalog)
        if action != 'collectbox-status':
            refresh = load_chain('helper-enter_seria_equip_refresh.py')
            applied, _ = refresh.build_post_settle_equip_refresh_packets(
                game, character_id=actor[0], account_id=actor[1], reason='collectbox')
            packets.extend(packet for packet, _ in applied)
    else:
        buffs = BuffRegistration(repo, catalog)
        if action == 'buff-register-select':
            buffs.select(*actor, *args)
        elif action == 'buff-register-insert':
            page, list_type, slot, item, source_uid = args
            buffs.register(*actor, page, list_type, slot, item, expected_uid=source_uid)
        elif action == 'buff-register-clear':
            buffs.clear(*actor, *args)
        state = _buff_state(repo, actor, catalog)
        if action == 'buff-register-items':
            page, slot = args
            state['choices'] = {'page': page, 'slot': slot, 'items': _buff_choices(repo, actor, catalog, page, slot)}
    return packets, state
