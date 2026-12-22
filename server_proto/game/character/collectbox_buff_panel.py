"""Collection box and Buff register operations on the authenticated Game session."""
from dataclasses import replace
from time import time

from game.chain_loader import load_chain
from game.character.buff_skill_levels import active_set_skill_data
from game.character.collectbox_buff import (
    BUFF_PAGE, BUFF_SLOTS, WORN_LIST, BuffRegistration, CollectionBoxes,
    FeatureError, load_catalog, require_actor, registered_buff_loadout,
)
from game.character.character_stats import decode_grow_type
from game.character.inventory_item_view import InventoryItemView
from game.character.item_metadata import resolve_item_metadata
from game.character.payloads import build_item_list_update_000e
from game.quest.quest_common import env_bool

VIEW_ACTIONS = frozenset(('collectbox-status', 'buff-register-status'))
TARGET_ACTIONS = {
    'collectbox-select': 1,
    'collectbox-insert': 3,
    'collectbox-withdraw': 2,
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
            item_id = box.canonical_item_id(row['item_template_id'])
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


def _registered_item(value, job, grow, skill):
    from game.character.buff_item_details import describe
    result = {
        'item_id': value.item_id, 'list_type': value.list_type,
        'source_slot': value.source_slot, 'target_slot': value.target_slot,
        'name': resolve_item_metadata(value.item_id).name,
    }
    details = describe(value, job, grow, skill)
    if details:
        result['instance'] = details
    return result


def _effective_cap(job, grow, skill):
    definition = load_chain('helper-skill_data.py').get_skill_static(job, skill)
    return min(255, (definition.maximum_level_for_grow(grow) if definition is not None else 0) or 255)


def _buff_state(repo, actor, catalog):
    buffs = BuffRegistration(repo, catalog)
    allowed, pages = buffs.state(*actor)
    with repo.open() as conn:
        role = require_actor(conn, *actor)
        grow, _ = decode_grow_type(role['grow_type'])
        levels = buffs.learned_levels(conn, actor[0])
        options, worn = buffs.level_options(conn, actor[0], role, allowed, pages)
        worn_items = buffs.worn_items(conn, actor[0])
    skill, items = pages[BUFF_PAGE]
    skills = []
    for sid, name in sorted(allowed.items()):
        if sid not in levels:
            continue
        cap = _effective_cap(role['job'], grow, sid)
        base = levels[sid]
        current = max(1, min(cap, base + worn.get(sid, 0)))
        target = max(1, min(cap, base + options.get(sid, 0)))
        # The launcher reconstructs the label from the learned level + bonus.
        # Cap both deltas as well as the fallback display level.
        skills.append(dict(id=sid, name=name, level=target, level_bonus=target - base,
                           level_delta=target - current))
    return {
        'job': role['job'], 'grow': grow, 'role_level': role['level'],
        'skills': skills,
        'slots': sorted(BUFF_SLOTS),
        'pages': [
            {'page': BUFF_PAGE, 'skill': skill,
             'set_skill_data': active_set_skill_data(registered_buff_loadout(worn_items, items)[0], role['job'], skill),
             'items': [_registered_item(item, role['job'], grow, skill)
                       for _, item in sorted(items.items())]},
            # The launcher bridge's existing snapshot format reserves two page records.
            {'page': 2, 'skill': None, 'set_skill_data': [], 'items': []},
        ],
    }


def _dungeon_skill_deltas(repo, actor):
    if getattr(repo, 'is_pvp_skill_profile', False) is True:
        return {}
    buffs = BuffRegistration(repo, load_catalog())
    allowed, pages = buffs.state(*actor)
    if not pages[BUFF_PAGE][1]:
        return {}
    with repo.open() as conn:
        role = require_actor(conn, *actor)
        projected, worn = buffs.level_options(conn, actor[0], role, allowed, pages)
        grow, _ = decode_grow_type(role['grow_type'])
        return {skill: (level, worn.get(skill, 0), _effective_cap(role['job'], grow, skill))
                for skill, level in projected.items() if level != worn.get(skill, 0)}


def _apply_skill_deltas(skills, delta):
    if not delta:
        return skills
    result = []
    for skill in skills:
        if skill.skill_id not in delta:
            result.append(skill)
            continue
        registered, worn, cap = delta[skill.skill_id]
        target = max(1, min(cap, skill.level + registered))
        current = max(1, min(cap, skill.level + worn))
        # The client adds worn equipment after this snapshot. Keep the learned
        # row if both loadouts already reach the same effective level.
        level = min(cap, skill.level) if target == current else max(1, min(cap, target - worn))
        result.append(replace(skill, level=level))
    return result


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
    from game.character.pvp_skill_profile import build_profile_skillinfo
    second = None
    page_state = getattr(repo, 'skill_page_state', None)
    if (getattr(repo, "is_pvp_skill_profile", False) is True
            or callable(page_state) and page_state(actor[0])[0]):
        second = _apply_skill_deltas(helper.rows_to_initial_skills(
            repo.load_character_skills(actor[0], page=1, expected_job=role["job"])), delta)
    return build_profile_skillinfo(
        repo, actor[0], role["job"], role["level"], skills, second_skills=second, page0_sp=remaining_sp, page1_sp=remaining_sp,
        page0_tp=remaining_tp, page1_tp=remaining_tp)


def refresh_dungeon_skills(server, session, character_id):
    """Rebuild from learned rows, including the last-item removal case."""
    if (not character_id or not getattr(session, 'in_dungeon_run', False)
            or getattr(session, 'dungeon_tournament_active', False)
            or int(getattr(session, 'selected_character_id', 0) or 0) != int(character_id)
            or not getattr(session, 'account_id', None)):
        return []
    from game.character.pvp_skill_profile import is_duel_channel
    if is_duel_channel(getattr(session, 'selected_channel_id', None)):
        return []
    actor = (int(character_id), int(session.account_id))
    previous = getattr(session, 'buff_projected_character_id', None) == actor[0]
    try:
        repo = server._repo()
        if getattr(repo, 'is_pvp_skill_profile', False) is True:
            return []
        body = dungeon_skill_projection(repo, actor) if enabled() else None
        changed = body is not None
        if not changed and previous:
            body = dungeon_skill_projection(repo, actor, restore=True)
        if not body:
            return []
        packet = server._codec_response(0, 0x0013, body)
        session.buff_projected_character_id = actor[0] if changed else None
        return [packet]
    except (FeatureError, OSError, ValueError, KeyError, RuntimeError) as exc:
        log = getattr(server, 'log', None)
        if callable(log):
            log('[BuffRegistration] skill projection deferred: ' + type(exc).__name__)
        return []


def _buff_choices(repo, actor, catalog, page, slot):
    if page != BUFF_PAGE or (slot != ALL_BUFF_SLOTS and slot not in BUFF_SLOTS):
        raise FeatureError('BUFF 页或装备部位无效。')
    buffs = BuffRegistration(repo, catalog)
    now = int(time())
    choices = []
    with repo.open() as conn:
        role = require_actor(conn, *actor)
        if buffs.selected_skill(conn, actor[0], buffs._eligible(conn, actor[0], role)) is None:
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


def _registered_orb_notices(game, session, state, page, slot):
    # Only explicit equipment selection, never the panel's automatic status refresh.
    from time import monotonic
    from game.native_chat import system_notice
    messages = []
    for entry in state['pages']:
        if entry['page'] != page:
            continue
        for item in entry['items']:
            if slot != ALL_BUFF_SLOTS and item['target_slot'] != slot:
                continue
            enchant = item.get('instance', {}).get('enchant')
            if not enchant:
                continue
            level = enchant['upgrade']
            upgrade = f' +{level}' if level else ''
            details = '、'.join(enchant['effects'])
            desc = f"【登记宝珠】{item['name']}  {enchant['name']}{upgrade}"
            if details:
                desc += '  ' + details
            desc = ' '.join(desc.split())
            while len(desc.encode()) > 180:
                cut = len(desc.encode()[:174].decode('utf-8', 'ignore'))
                sep = desc.rfind('、', 0, cut)
                if sep > 0:
                    cut = sep + 1
                messages.append(desc[:cut].rstrip('、'))
                desc = '…' + desc[cut:]
            messages.append(desc)
    if not messages:
        return []
    key = (session.selected_character_id, page, slot, tuple(messages))
    last_key, last_time = getattr(session, 'buff_orb_last_notice', (None, 0))
    now = monotonic()
    if last_key == key and now - last_time < 3:
        return []
    packets = [system_notice(game, msg) for msg in messages]
    session.buff_orb_last_notice = key, now
    return packets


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
            _, slot, _ = args
            boxes.register(*actor, *args)
            session.collectbox_expiry_watch = None
            payloads = load_chain('helper-dungeon_payloads.py')
            remaining = repo.get_inventory_item_at(actor[0], list_type=0, slot_index=slot)
            if remaining is None:
                body = payloads.build_item_list_clear_slot_000e(slot, list_type=0)
            else:
                body = payloads.build_item_list_update_000e(
                    [(slot, remaining["item_template_id"], remaining["stack_count"], 0)], list_type=0
                )
            packets.append(game._codec_response(0, 0x000E, body))
        elif action == 'collectbox-withdraw':
            slot = boxes.withdraw(*actor, *args)
            session.collectbox_expiry_watch = None
            item = repo.get_inventory_item_at(actor[0], list_type=0, slot_index=slot)
            body = build_item_list_update_000e([InventoryItemView(item)], list_type=0)
            packets.append(game._codec_response(0, 0x000E, body))
        state = _collection_state(repo, actor, catalog)
        if action != 'collectbox-status':
            refresh = load_chain('helper-enter_seria_equip_refresh.py')
            applied, _ = refresh.build_post_settle_equip_refresh_packets(
                game, character_id=actor[0], account_id=actor[1], reason='collectbox', session=session)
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
        if action in ('buff-register-select', 'buff-register-insert', 'buff-register-clear'):
            from game.character.buff_cast_sync import sync as sync_registered_cast_status
            packets.extend(refresh_dungeon_skills(game, session, actor[0]))
            packets.extend(sync_registered_cast_status(game, session, in_dungeon=bool(getattr(session, 'in_dungeon_run', False))))
        if action == 'buff-register-items':
            page, slot = args
            state['choices'] = {'page': page, 'slot': slot, 'items': _buff_choices(repo, actor, catalog, page, slot)}
            packets.extend(_registered_orb_notices(game, session, state, page, slot))
    return packets, state
