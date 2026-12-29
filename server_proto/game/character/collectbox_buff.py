"""Character-owned collection box and BUFF registration state."""
from collections import Counter
from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone
from functools import lru_cache
import json
from pathlib import Path
from time import time
from uuid import uuid4

from config import BASE_DIR
from game.character.avatar_closet_repository import (
    AVATAR_CLOSET_LIST_TYPE, AVATAR_CLOSET_SOURCE_UID_EXTRA_KEY, _avatar_closet_source_uid,
)
from game.character.buff_skill_levels import equipment_skill_levels
from game.character.character_stats import decode_grow_type
from game.character.item_metadata import AURA_ATTRIBUTE_EQUIP_SLOT, resolve_item_metadata
from game.shop.premium_contract_index import get_active_premium_effects


CATALOG_PATH = Path(BASE_DIR) / 'data/resources/collectbox_buff.json'
INVENTORY_LISTS = (0, 1, 7)
WORN_LIST = 3
AVATAR_TOP_SLOT = 3
BUFF_SLOTS = frozenset((*range(11), *range(12, 24), 25, 26))
BUFF_MIN_LEVEL = 70
BUFF_PAGE = 1
COLLECTION_EXTENSION_TICKET = 10007344
ITEM_TOKEN = 'buff_registration_instance'
CHINA = timezone(timedelta(hours=8))


class FeatureError(ValueError):
    pass


@dataclass(frozen=True)
class CollectionItem:
    item_id: int
    name: str
    bonus: int
    row: int
    column: int


@dataclass(frozen=True)
class CollectionBox:
    box_id: int
    title: str
    expires: int
    items: dict[int, CollectionItem]
    max_expires: int = 0
    extension_days: int = 0
    item_aliases: dict[int, int] = field(default_factory=dict)

    def canonical_item_id(self, item_id: int) -> int:
        return self.item_aliases.get(item_id, item_id)


@dataclass(frozen=True)
class Catalog:
    boxes: dict[int, CollectionBox]
    bonuses: dict[int, dict[str, int]]
    skills: dict[tuple[int, int], dict[int, str]]


@lru_cache(maxsize=1)
def load_catalog() -> Catalog:
    source = json.loads(CATALOG_PATH.read_text('utf-8'))
    boxes, skills = {}, {}
    bonuses = {row['bonus_code']: {tag: values[0] for tag, values in row['values'].items()}
               for row in source['bonuses']}
    for row in source['boxes']:
        items = {slot['item_id']: CollectionItem(slot['item_id'], slot['name'], slot['bonus_code'], slot['row'], slot['column'])
                 for slot in row['slots'] if not slot['empty']}
        expires = int(datetime.fromisoformat(row['base_expiration']).replace(tzinfo=CHINA).timestamp())
        maximum = int(datetime.fromisoformat(row.get('max_expiration', row['base_expiration']))
                      .replace(tzinfo=CHINA).timestamp())
        days = next((int(item['raw_value']) for item in row.get('extension_items', ())
                     if item['item_id'] == COLLECTION_EXTENSION_TICKET), 0)
        item_aliases: dict[int, int] = {}
        for slot in row['slots']:
            if slot['empty']:
                continue
            for alias in slot.get('item_aliases', ()):
                if not isinstance(alias, int) or alias <= 0 or alias in items or alias in item_aliases:
                    raise ValueError(f"无效的收集箱道具别名 {alias}，收集箱 {row['id']}")
                item_aliases[alias] = slot['item_id']
        boxes[row['id']] = CollectionBox(row['id'], row['title'], expires, items, maximum, days, item_aliases)
    for row in source['buff_skills']:
        skills.setdefault((row['job'], row['grow']), {})[row['skill']] = row['name']
    return Catalog(boxes, bonuses, skills)


def require_actor(conn, character_id: int, account_id: int):
    role = conn.execute('SELECT job, grow_type, level FROM characters '
                        'WHERE character_id=? AND account_id=? AND delete_flag=0',
                        (character_id, account_id)).fetchone()
    if role is None:
        raise FeatureError('角色与当前登录账号不匹配。')
    return role


class CollectionBoxes:
    def __init__(self, repo, catalog: Catalog):
        self.repo = repo
        self.catalog = catalog

    def _selected(self, conn, character_id):
        row = conn.execute('SELECT box_id FROM character_collectbox_selection WHERE character_id=?',
                           (character_id,)).fetchone()
        return row[0] if row and row[0] in self.catalog.boxes else min(self.catalog.boxes)

    def _items(self, conn, character_id, box):
        rows = conn.execute('SELECT item_id FROM character_collectbox_items WHERE character_id=? AND box_id=?',
                            (character_id, box.box_id))
        return frozenset(row[0] for row in rows if row[0] in box.items)

    def _expires(self, conn, character_id, box):
        row = conn.execute('SELECT expires_at FROM character_collectbox_expiry '
                           'WHERE character_id=? AND box_id=?', (character_id, box.box_id)).fetchone()
        return min(box.max_expires or box.expires, max(box.expires, row[0] if row else 0))

    def expirations(self, character_id, account_id):
        with self.repo.open() as conn:
            require_actor(conn, character_id, account_id)
            return {box_id: self._expires(conn, character_id, box) for box_id, box in self.catalog.boxes.items()}

    def extend(self, character_id, account_id, slot, *, now=None):
        box = next((box for box in self.catalog.boxes.values() if box.extension_days > 0), None)
        if box is None:
            raise FeatureError('collectbox_extension_unavailable')
        now = int(time() if now is None else now)
        with self.repo.inventory_transaction_scope() as conn:
            require_actor(conn, character_id, account_id)
            current = self._expires(conn, character_id, box)
            maximum = box.max_expires or box.expires
            if current >= maximum or now >= maximum:
                raise FeatureError('collectbox_extension_at_limit')
            row = conn.execute('SELECT expire_time, sort_lock_flag, equipment_lock_id FROM character_items '
                               'WHERE character_id=? AND list_type=0 AND slot_index=? AND item_template_id=?',
                               (character_id, slot, COLLECTION_EXTENSION_TICKET)).fetchone()
            if not row or (0 < row['expire_time'] <= now) or row['sort_lock_flag'] or row['equipment_lock_id']:
                raise FeatureError('collectbox_extension_ticket_unavailable')
            ok, reason, detail = self.repo.consume_stackable_at(
                character_id, list_type=0, slot_index=slot, expected_item_id=COLLECTION_EXTENSION_TICKET)
            if not ok:
                raise FeatureError(reason)
            updated = min(maximum, max(current, now) + box.extension_days * 86400)
            mysql = getattr(conn, 'dialect', None) == 'mysql'
            conflict = ('ON DUPLICATE KEY UPDATE expires_at=?' if mysql else
                        'ON CONFLICT(character_id, box_id) DO UPDATE SET expires_at=excluded.expires_at')
            values = (character_id, box.box_id, updated)
            conn.execute('INSERT INTO character_collectbox_expiry (character_id, box_id, expires_at) VALUES (?, ?, ?) '
                         + conflict, (*values, updated) if mysql else values)
            return detail | {'collectbox_expires': updated}

    def state(self, character_id, account_id):
        self.repo._ensure_schema()
        with self.repo.open() as conn:
            require_actor(conn, character_id, account_id)
            selected = self._selected(conn, character_id)
            return selected, {number: self._items(conn, character_id, box) for number, box in self.catalog.boxes.items()}

    def select(self, character_id, account_id, box_id):
        if box_id not in self.catalog.boxes:
            raise FeatureError('收集箱编号无效。')
        with self.repo.inventory_transaction_scope() as conn:
            require_actor(conn, character_id, account_id)
            mysql = getattr(conn, 'dialect', None) == 'mysql'
            conflict = ('ON DUPLICATE KEY UPDATE box_id=?' if mysql else
                        'ON CONFLICT(character_id) DO UPDATE SET box_id=excluded.box_id')
            conn.execute('INSERT INTO character_collectbox_selection (character_id, box_id) VALUES (?, ?) '
                         + conflict, (character_id, box_id, box_id) if mysql else (character_id, box_id))

    def register(self, character_id, account_id, box_id, slot_index, item_id, *, now=None):
        with self.repo.inventory_transaction_scope() as conn:
            require_actor(conn, character_id, account_id)
            if box_id != self._selected(conn, character_id):
                raise FeatureError('请先选中对应的收集箱。')
            box = self.catalog.boxes[box_id]
            if self._expires(conn, character_id, box) <= int(time() if now is None else now):
                raise FeatureError('收集箱已到期。')
            item_id = box.canonical_item_id(item_id)
            if item_id not in box.items:
                raise FeatureError('此道具无法登记到该收集箱。')
            if item_id in self._items(conn, character_id, box):
                raise FeatureError('该道具已经登记。')
            row = conn.execute("SELECT * FROM character_items WHERE owner_scope='character' AND owner_id=? "
                               'AND character_id=? AND list_type=0 AND slot_index=?',
                               (character_id, character_id, slot_index)).fetchone()
            if (not row or row['item_kind'] != 'stackable' or row['stack_count'] < 1
                    or box.canonical_item_id(row['item_template_id']) != item_id):
                raise FeatureError('背包格内没有对应道具。')
            if row['expire_time'] or row['sort_lock_flag'] or row['equipment_lock_id']:
                raise FeatureError('锁定或限时道具无法登记。')
            remaining = int(row['stack_count']) - 1
            if remaining:
                conn.execute('UPDATE character_items SET stack_count=?, instance_value=?, '
                             'updated_at=CURRENT_TIMESTAMP WHERE item_uid=?', (remaining, remaining, row['item_uid']))
            else:
                conn.execute('DELETE FROM character_items WHERE item_uid=?', (row['item_uid'],))
            snapshot = {key: value.isoformat(sep=' ') if isinstance(value, datetime) else value
                        for key, value in dict(row).items()}
            snapshot.update(stack_count=1, instance_value=1)
            conn.execute('INSERT INTO character_collectbox_items VALUES (?, ?, ?, ?)',
                         (character_id, box_id, item_id, json.dumps(snapshot, ensure_ascii=False)))
            return remaining

    def withdraw(self, character_id, account_id, box_id, item_id):
        with self.repo.inventory_transaction_scope() as conn:
            require_actor(conn, character_id, account_id)
            box = self.catalog.boxes.get(box_id)
            if box is None or box_id != self._selected(conn, character_id):
                raise FeatureError('请先选中对应的收集箱。')
            item_id = box.canonical_item_id(item_id)
            saved = conn.execute(
                'SELECT item_snapshot FROM character_collectbox_items '
                'WHERE character_id=? AND box_id=? AND item_id=?', (character_id, box_id, item_id),
            ).fetchone()
            if saved is None:
                raise FeatureError('收集箱内没有该道具。')
            try:
                snapshot = json.loads(saved['item_snapshot'])
            except (TypeError, ValueError) as exc:
                raise FeatureError('收集箱道具记录无法读取。') from exc
            original_id = snapshot.get('item_template_id') if isinstance(snapshot, dict) else None
            if (type(original_id) is not int or box.canonical_item_id(original_id) != item_id
                    or snapshot.get('item_kind') != 'stackable'):
                raise FeatureError('收集箱道具记录与登记格不一致。')
            metadata = resolve_item_metadata(original_id)
            if not metadata.is_stackable:
                raise FeatureError('当前版本无法识别该收集箱道具。')

            start, end = sorted(metadata.slot_range())
            limit = metadata.effective_stack_limit or 0xFFFFFFFF
            extra = self.repo._normalize_item_extra_json(snapshot.get('extra_json'))
            stack = conn.execute(
                """SELECT item_uid,slot_index,stack_count FROM character_items
                   WHERE owner_scope='character' AND owner_id=? AND character_id=? AND list_type=0
                   AND (slot_index BETWEEN ? AND ? OR slot_index BETWEEN 3 AND 8)
                   AND item_template_id=? AND item_kind='stackable'
                   AND stack_count>0 AND stack_count<? AND instance_value=stack_count
                   AND sort_lock_flag=0 AND equipment_lock_id=0 AND pet_serial_or_handle=0
                   AND durability=? AND seal_flag=? AND option_value=? AND expire_time=? AND marker_16=?
                   AND COALESCE(extra_json,'{}')=?
                   ORDER BY slot_index LIMIT 1""",
                (character_id, character_id, start, end, original_id, limit,
                 snapshot.get('durability', 0), snapshot.get('seal_flag', 0),
                 snapshot.get('option_value', 0), snapshot.get('expire_time', 0),
                 snapshot.get('marker_16', 0), extra),
            ).fetchone()
            if stack is None:
                slot = self.repo._find_free_main_slot_for_item(
                    conn, character_id, original_id, prefer_slot=snapshot.get('slot_index'),
                )
                if slot is None:
                    raise FeatureError('背包空间不足，道具仍在收集箱内。')
                self.repo._insert_character_item_from_row_tx(
                    conn, character_id, 0, slot, snapshot, stack_count=1, instance_value=1,
                )
            else:
                slot = stack['slot_index']
                count = stack['stack_count'] + 1
                conn.execute(
                    'UPDATE character_items SET stack_count=?, instance_value=?, updated_at=CURRENT_TIMESTAMP '
                    'WHERE item_uid=?', (count, count, stack['item_uid']),
                )
            conn.execute('DELETE FROM character_collectbox_items WHERE character_id=? AND box_id=? AND item_id=?',
                         (character_id, box_id, item_id))
            return slot

    def bonuses(self, character_id, account_id, *, now=None):
        self.repo._ensure_schema()
        with self.repo.open() as conn:
            require_actor(conn, character_id, account_id)
            box = self.catalog.boxes[self._selected(conn, character_id)]
            result = Counter()
            if self._expires(conn, character_id, box) > int(time() if now is None else now):
                for item_id in self._items(conn, character_id, box):
                    result.update(self.catalog.bonuses[box.items[item_id].bonus])
        return dict(result)

    def selected_bonus_deadline(self, character_id, account_id):
        """Return the selected box's deadline when it has registered bonuses."""
        self.repo._ensure_schema()
        with self.repo.open() as conn:
            require_actor(conn, character_id, account_id)
            box = self.catalog.boxes[self._selected(conn, character_id)]
            return self._expires(conn, character_id, box) if self._items(conn, character_id, box) else 0


def _extra(row):
    try:
        value = json.loads(row['extra_json'] or '{}')
    except (TypeError, ValueError):
        return None
    return value if isinstance(value, dict) else None


def preserve_closet_registration(conn, character_id, slot, item_id, extra, *, register=False):
    """Keep the registration on the actual avatar when a worn closet projection is removed."""
    closet_uid = extra.get(AVATAR_CLOSET_SOURCE_UID_EXTRA_KEY)
    previous_token = extra.get(ITEM_TOKEN)
    if not closet_uid or not (previous_token or register):
        return None
    owned = conn.execute(
        "SELECT extra_json, expire_time FROM character_items WHERE owner_scope='character' "
        "AND owner_id=? AND character_id=? AND item_uid=? AND item_template_id=? "
        "AND item_kind='avatar' AND list_type IN (1, ?) AND stack_count=1",
        (character_id, character_id, closet_uid, item_id, AVATAR_CLOSET_LIST_TYPE),
    ).fetchone()
    owned_extra = _extra(owned) if owned else None
    if owned_extra is None or 0 < owned['expire_time'] <= int(time()):
        return None
    token = owned_extra.get(ITEM_TOKEN) or previous_token or uuid4().hex
    if owned_extra.get(ITEM_TOKEN) != token:
        owned_extra[ITEM_TOKEN] = token
        conn.execute('UPDATE character_items SET extra_json=? WHERE item_uid=?',
                     (json.dumps(owned_extra, ensure_ascii=False), closet_uid))
    if previous_token and previous_token != token:
        conn.execute('UPDATE character_buff_registration_slots SET item_token=? '
                     'WHERE character_id=? AND slot=? AND item_id=? AND item_token=?',
                     (token, character_id, slot, item_id, previous_token))
    return token


@dataclass(frozen=True)
class BuffItem:
    item_id: int
    list_type: int
    source_slot: int
    target_slot: int
    option_value: int = 0
    extra_json: str | None = None
    source_uid: int = 0


def _same_buff_instance(left, right):
    if left.item_id != right.item_id:
        return False
    if left.list_type == right.list_type == WORN_LIST:
        return left.source_slot == right.source_slot
    a = left.source_uid or _avatar_closet_source_uid(left.extra_json)
    b = right.source_uid or _avatar_closet_source_uid(right.extra_json)
    return bool(a and a == b)


def registered_buff_loadout(worn, registered):
    loadout = worn | registered
    registered_aura = registered.get(AURA_ATTRIBUTE_EQUIP_SLOT)
    worn_aura = worn.get(AURA_ATTRIBUTE_EQUIP_SLOT)
    if registered_aura and worn_aura and not _same_buff_instance(registered_aura, worn_aura):
        # A second aura stacks. One registered at the worn slot is the same instance.
        loadout[AURA_ATTRIBUTE_EQUIP_SLOT] = worn_aura
        return loadout, (registered_aura,)
    return loadout, ()


def buff_equipment_gate_level(repo, account_id, level, *, session=None):
    """Use the same authenticated account premium gate as regular equipment."""
    effects = get_active_premium_effects(repo, int(account_id), session=session)
    return min(255, max(1, int(level)) + max(0, int(effects.equipment_level_reduction)))


@dataclass(frozen=True)
class BuffSnapshot:
    role: dict
    levels: dict[int, int]
    allowed: dict[int, str]
    skill: int | None
    items: dict[int, BuffItem]
    worn: dict[int, BuffItem]
    choices: list


class BuffRegistration:
    def __init__(self, repo, catalog: Catalog):
        self.repo = repo
        self.catalog = catalog

    def learned_levels(self, conn, character_id):
        # Use the same transaction as the inventory snapshot and never merge
        # two builds by taking the highest skill from either.
        page = 0
        if callable(getattr(self.repo, 'skill_page_state', None)):
            row = conn.execute(
                'SELECT unlocked, active_page FROM character_skill_styles WHERE character_id=?',
                (character_id,)).fetchone()
            page = int(bool(row and row[0] and int(row[1]) == 1))
        return dict(conn.execute(
            'SELECT skill_id, MAX(level) FROM character_skills WHERE character_id=? '
            'AND page_index=? AND level>0 GROUP BY skill_id', (character_id, page)))

    def _eligible(self, conn, character_id, role, *, levels=None):
        if role['level'] < BUFF_MIN_LEVEL:
            return {}
        job = role['job']
        grow, _ = decode_grow_type(role['grow_type'])
        allowed = self.catalog.skills.get((job, grow), {})
        if levels is None:
            levels = self.learned_levels(conn, character_id)
        return {skill: allowed[skill] for skill in levels if skill in allowed}

    def selected_skill(self, conn, character_id, allowed):
        # Older characters may have two selections. The first saved page takes priority.
        row = conn.execute('SELECT skill FROM character_buff_registration_pages WHERE character_id=? ORDER BY page LIMIT 1',
                           (character_id,)).fetchone()
        return row[0] if row is not None and row[0] in allowed else None

    def select(self, character_id, account_id, page, skill):
        if page != BUFF_PAGE:
            raise FeatureError('BUFF 登记只接受技能页。')
        with self.repo.inventory_transaction_scope() as conn:
            role = require_actor(conn, character_id, account_id)
            if skill and skill not in self._eligible(conn, character_id, role):
                raise FeatureError('角色没有已学习且可登记的对应技能。')
            conn.execute('DELETE FROM character_buff_registration_pages WHERE character_id=?', (character_id,))
            if skill:
                conn.execute('INSERT INTO character_buff_registration_pages VALUES (?, ?, ?)',
                             (character_id, BUFF_PAGE, skill))

    def register(self, character_id, account_id, page, list_type, slot_index, item_id, *, expected_uid=None, session=None):
        if page != BUFF_PAGE:
            raise FeatureError('BUFF 登记只接受技能页。')
        if list_type not in (*INVENTORY_LISTS, WORN_LIST):
            raise FeatureError('该物品栏不能用于登记。')
        with self.repo.inventory_transaction_scope() as conn:
            role = require_actor(conn, character_id, account_id)
            skill = self.selected_skill(conn, character_id, self._eligible(conn, character_id, role))
            if skill is None:
                raise FeatureError('请先选一个角色已学习的 BUFF 技能。')
            if list_type == WORN_LIST:
                row = conn.execute('SELECT item_id, extra_json, expire_time FROM character_equipped_entries '
                                   'WHERE character_id=? AND slot=?', (character_id, slot_index)).fetchone()
            else:
                row = conn.execute("SELECT item_template_id AS item_id, extra_json, item_uid, expire_time FROM character_items "
                                   "WHERE owner_scope='character' AND owner_id=? AND character_id=? "
                                   'AND list_type=? AND slot_index=? AND stack_count=1',
                                   (character_id, character_id, list_type, slot_index)).fetchone()
            if not row or row['item_id'] != item_id or 0 < row['expire_time'] <= int(time()):
                raise FeatureError('物品已移动、过期或不存在。')
            source_uid = 0 if list_type == WORN_LIST else int(row['item_uid'])
            if expected_uid is not None and source_uid != expected_uid:
                raise FeatureError('装备实例已变化，请重新选择。')
            metadata = resolve_item_metadata(item_id)
            target = slot_index if list_type == WORN_LIST else metadata.equipment_slot()
            if not metadata.is_equipment or target not in BUFF_SLOTS or not metadata.can_equip(
                    job=role['job'],
                    level=buff_equipment_gate_level(self.repo, account_id, role['level'], session=session),
                    equip_slot=target)[0]:
                raise FeatureError('该角色或装备部位无法登记此装备。')
            extra = _extra(row)
            if extra is None:
                raise FeatureError('装备实例数据需要先修复。')
            closet_uid = extra.get(AVATAR_CLOSET_SOURCE_UID_EXTRA_KEY) if list_type == WORN_LIST else None
            if closet_uid:
                token = preserve_closet_registration(conn, character_id, target, item_id, extra, register=True)
                if token is None:
                    raise FeatureError('衣柜装扮的原物品已移动、过期或不存在。')
                extra[ITEM_TOKEN] = token
                conn.execute('UPDATE character_equipped_entries SET extra_json=? WHERE character_id=? AND slot=?',
                             (json.dumps(extra, ensure_ascii=False), character_id, slot_index))
            token = extra.get(ITEM_TOKEN)
            if not token:
                token = uuid4().hex
                extra[ITEM_TOKEN] = token
                data = json.dumps(extra, ensure_ascii=False)
                if list_type == WORN_LIST:
                    conn.execute('UPDATE character_equipped_entries SET extra_json=? WHERE character_id=? AND slot=?',
                                 (data, character_id, slot_index))
                else:
                    conn.execute('UPDATE character_items SET extra_json=? WHERE item_uid=?', (data, row['item_uid']))
            mysql = getattr(conn, 'dialect', None) == 'mysql'
            conflict = ('ON DUPLICATE KEY UPDATE item_token=?, item_id=?' if mysql else
                        'ON CONFLICT(character_id, skill, slot) DO UPDATE SET '
                        'item_token=excluded.item_token, item_id=excluded.item_id')
            values = (character_id, skill, target, token, item_id)
            conn.execute('INSERT INTO character_buff_registration_slots (character_id, skill, slot, item_token, item_id) '
                         'VALUES (?, ?, ?, ?, ?) ' + conflict, (*values, token, item_id) if mysql else values)
            return target

    def clear(self, character_id, account_id, page, target):
        if page != BUFF_PAGE or target not in BUFF_SLOTS:
            raise FeatureError('BUFF 页或登记部位无效。')
        with self.repo.inventory_transaction_scope() as conn:
            role = require_actor(conn, character_id, account_id)
            skill = self.selected_skill(conn, character_id, self._eligible(conn, character_id, role))
            conn.execute('DELETE FROM character_buff_registration_slots WHERE character_id=? AND skill=? AND slot=?',
                         (character_id, skill, target))

    def _bindings(self, conn, character_id, skill):
        if skill is None:
            return []
        return conn.execute('SELECT slot, item_token, item_id FROM character_buff_registration_slots '
                            'WHERE character_id=? AND skill=? ORDER BY slot', (character_id, skill)).fetchall()

    def _sources(self, conn, character_id, *, with_choices=False):
        # Keep all token sources (including the closet) for collision detection.
        # Only the physical inventory and equipment can appear in the picker.
        selectable = ("list_type IN (0, 1, 7) AND item_kind IN ('equipment', 'avatar', 'pet')"
                      if with_choices else '0')
        return conn.execute(
            'SELECT list_type, slot_index, item_template_id AS item_id, expire_time, extra_json, '
            f'option_value, item_uid, {selectable} AS selectable '
            "FROM character_items WHERE owner_scope='character' AND owner_id=? "
            'AND character_id=? AND list_type IN (0, 1, 7, ?) AND stack_count=1 '
            'UNION ALL SELECT 3, slot, item_id, expire_time, extra_json, option_value, NULL, 1 '
            'FROM character_equipped_entries WHERE character_id=?',
            (character_id, character_id, AVATAR_CLOSET_LIST_TYPE, character_id))

    def _resolve(self, conn, character_id, skill):
        rows = self._bindings(conn, character_id, skill)
        if not rows:
            return {}
        return self._match_items(rows, self._sources(conn, character_id), int(time()))

    @staticmethod
    def _match_items(rows, items, now):
        sources, collisions = {}, set()
        for item in items:
            extra = _extra(item) or {}
            token = extra.get(ITEM_TOKEN)
            if isinstance(token, str) and token and (not item['expire_time'] or item['expire_time'] > now):
                previous = sources.get(token)
                if previous is not None:
                    worn, owned = (item, previous) if item['list_type'] == WORN_LIST else (previous, item)
                    if (worn['list_type'] == WORN_LIST and owned['item_uid'] is not None
                            and worn['item_id'] == owned['item_id']
                            and (_extra(worn) or {}).get(AVATAR_CLOSET_SOURCE_UID_EXTRA_KEY) == owned['item_uid']):
                        sources[token] = worn
                        continue
                    collisions.add(token)
                sources[token] = item
        found = {}
        for binding in rows:
            token = binding['item_token']
            source = sources.get(token)
            if source and token not in collisions and binding['item_id'] == source['item_id']:
                found[binding['slot']] = BuffItem(source['item_id'], source['list_type'],
                                                  source['slot_index'], binding['slot'],
                                                  source['option_value'], source['extra_json'],
                                                  int(source['item_uid'] or 0))
        return found

    def snapshot(self, character_id, account_id, *, with_choices=False, for_projection=False):
        """Materialize one consistent view, releasing the connection before PVF and premium lookups."""
        self.repo._ensure_schema()
        with self.repo.open(read_snapshot=True) as conn:
            if not conn.in_transaction:
                conn.execute('BEGIN')
            role = dict(require_actor(conn, character_id, account_id))
            levels = self.learned_levels(conn, character_id) if role['level'] >= BUFF_MIN_LEVEL else {}
            allowed = self._eligible(conn, character_id, role, levels=levels)
            skill = self.selected_skill(conn, character_id, allowed)
            if with_choices and skill is None:
                raise FeatureError('请先选一个角色已学习的 BUFF 技能。')
            bindings = self._bindings(conn, character_id, skill)
            if not bindings and not with_choices:
                worn = self.worn_items(conn, character_id) if allowed and not for_projection else {}
                return BuffSnapshot(role, levels, allowed, skill, {}, worn, [])

            now = int(time())
            rows = self._sources(conn, character_id, with_choices=with_choices).fetchall()
            items = self._match_items(bindings, rows, now) if bindings else {}
            worn, choices = {}, []
            for row in rows:
                if 0 < row['expire_time'] <= now:
                    continue
                slot = row['slot_index']
                if row['list_type'] == WORN_LIST and slot in BUFF_SLOTS and row['expire_time'] >= 0:
                    worn[slot] = BuffItem(row['item_id'], WORN_LIST, slot, slot,
                                          row['option_value'], row['extra_json'])
                if with_choices and row['selectable']:
                    choices.append(row)
            choices.sort(key=lambda row: (row['list_type'], row['slot_index']))
            return BuffSnapshot(role, levels, allowed, skill, items, worn, choices)

    def state(self, character_id, account_id):
        self.repo._ensure_schema()
        with self.repo.open() as conn:
            role = require_actor(conn, character_id, account_id)
            allowed = self._eligible(conn, character_id, role)
            skill = self.selected_skill(conn, character_id, allowed)
            items = self._resolve(conn, character_id, skill) if skill is not None else {}
            return allowed, {BUFF_PAGE: (skill, items)}

    def casting_items(self, character_id, account_id, skill):
        self.repo._ensure_schema()
        with self.repo.open() as conn:
            role = require_actor(conn, character_id, account_id)
            selected_skill = self.selected_skill(conn, character_id, self._eligible(conn, character_id, role))
            if selected_skill is None or skill != selected_skill:
                return {}
            selected = self._resolve(conn, character_id, skill)
            return self.worn_items(conn, character_id) | selected

    def worn_items(self, conn, character_id):
        worn = conn.execute('SELECT slot, item_id, option_value, extra_json FROM character_equipped_entries WHERE character_id=? '
                            'AND (expire_time=0 OR expire_time>?)', (character_id, int(time())))
        return {row['slot']: BuffItem(row['item_id'], WORN_LIST, row['slot'], row['slot'], row['option_value'], row['extra_json'])
                for row in worn if row['slot'] in BUFF_SLOTS}

    def level_options(self, conn, character_id, role, allowed, pages):
        if not allowed:
            return {}, {}
        worn = self.worn_items(conn, character_id)
        return self.loadout_levels(role, allowed, *pages[BUFF_PAGE], worn)

    @staticmethod
    def loadout_levels(role, allowed, skill, registered, worn):
        if not allowed:
            return {}, {}
        job = role['job']
        grow, _ = decode_grow_type(role['grow_type'])
        worn_levels = equipment_skill_levels(worn, job, grow, allowed)
        equipped_levels = dict(worn_levels)
        if not registered:
            return equipped_levels, worn_levels
        loadout, extra_items = registered_buff_loadout(worn, registered)
        level = equipment_skill_levels(
            loadout, job, grow, (skill,), extra_items=extra_items).get(skill, 0)
        registered_top = registered.get(AVATAR_TOP_SLOT)
        worn_top = worn.get(AVATAR_TOP_SLOT)
        if (registered_top and worn_top and registered_top.source_uid
                and not _same_buff_instance(registered_top, worn_top)):
            # Independent tops can both raise the selected BUFF. The worn
            # top contributes its own skill options, never a second set piece.
            registered_bonus = equipment_skill_levels(
                {AVATAR_TOP_SLOT: registered_top}, job, grow, (skill,), include_set_bonuses=False,
            ).get(skill, 0)
            if registered_bonus > 0:
                worn_bonus = equipment_skill_levels(
                    {AVATAR_TOP_SLOT: worn_top}, job, grow, (skill,), include_set_bonuses=False,
                ).get(skill, 0)
                level += max(0, worn_bonus)
        equipped_levels[skill] = level
        return equipped_levels, worn_levels
