"""Character-owned collection box and BUFF registration state."""
from collections import Counter
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from functools import lru_cache
import json
from pathlib import Path
from time import time
from uuid import uuid4

from config import BASE_DIR
from game.character.buff_skill_levels import equipment_skill_levels
from game.character.character_stats import decode_grow_type
from game.character.item_metadata import AURA_ATTRIBUTE_EQUIP_SLOT, resolve_item_metadata


CATALOG_PATH = Path(BASE_DIR) / 'data/resources/collectbox_buff.json'
INVENTORY_LISTS = (0, 1, 7)
WORN_LIST = 3
BUFF_SLOTS = frozenset((*range(11), *range(12, 24), 25, 26))
BUFF_MIN_LEVEL = 70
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
        boxes[row['id']] = CollectionBox(row['id'], row['title'], expires, items, maximum, days)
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
            conn.execute('INSERT INTO character_collectbox_expiry VALUES (?, ?, ?) '
                         'ON CONFLICT(character_id, box_id) DO UPDATE SET expires_at=excluded.expires_at',
                         (character_id, box.box_id, updated))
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
            conn.execute('INSERT INTO character_collectbox_selection (character_id, box_id) VALUES (?, ?) '
                         'ON CONFLICT(character_id) DO UPDATE SET box_id=excluded.box_id', (character_id, box_id))

    def register(self, character_id, account_id, box_id, slot_index, item_id, *, now=None):
        with self.repo.inventory_transaction_scope() as conn:
            require_actor(conn, character_id, account_id)
            if box_id != self._selected(conn, character_id):
                raise FeatureError('请先选中对应的收集箱。')
            box = self.catalog.boxes[box_id]
            if self._expires(conn, character_id, box) <= int(time() if now is None else now):
                raise FeatureError('收集箱已到期。')
            if item_id not in box.items:
                raise FeatureError('此道具无法登记到该收集箱。')
            if item_id in self._items(conn, character_id, box):
                raise FeatureError('该道具已经登记。')
            row = conn.execute("SELECT * FROM character_items WHERE owner_scope='character' AND owner_id=? "
                               'AND character_id=? AND list_type=0 AND slot_index=? AND item_template_id=?',
                               (character_id, character_id, slot_index, item_id)).fetchone()
            if not row or row['item_kind'] != 'stackable' or row['stack_count'] < 1:
                raise FeatureError('背包格内没有对应道具。')
            if row['expire_time'] or row['sort_lock_flag'] or row['equipment_lock_id']:
                raise FeatureError('锁定或限时道具无法登记。')
            if row['stack_count'] > 1:
                conn.execute('UPDATE character_items SET stack_count=stack_count-1, instance_value=stack_count-1, '
                             'updated_at=CURRENT_TIMESTAMP WHERE item_uid=?', (row['item_uid'],))
            else:
                conn.execute('DELETE FROM character_items WHERE item_uid=?', (row['item_uid'],))
            snapshot = dict(row) | {'stack_count': 1, 'instance_value': 1}
            conn.execute('INSERT INTO character_collectbox_items VALUES (?, ?, ?, ?)',
                         (character_id, box_id, item_id, json.dumps(snapshot, ensure_ascii=False)))
            return row['stack_count'] - 1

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


@dataclass(frozen=True)
class BuffItem:
    item_id: int
    list_type: int
    source_slot: int
    target_slot: int
    option_value: int = 0
    extra_json: str | None = None


class BuffRegistration:
    def __init__(self, repo, catalog: Catalog):
        self.repo = repo
        self.catalog = catalog

    def _eligible(self, conn, character_id, role):
        if role['level'] < BUFF_MIN_LEVEL:
            return {}
        job = role['job']
        grow, _ = decode_grow_type(role['grow_type'])
        allowed = self.catalog.skills.get((job, grow), {})
        learned = conn.execute('SELECT DISTINCT skill_id FROM character_skills WHERE character_id=? AND level>0',
                               (character_id,))
        return {row[0]: allowed[row[0]] for row in learned if row[0] in allowed}

    def _skill_for_page(self, conn, character_id, page):
        row = conn.execute('SELECT skill FROM character_buff_registration_pages WHERE character_id=? AND page=?',
                           (character_id, page)).fetchone()
        return row[0] if row else None

    def select(self, character_id, account_id, page, skill):
        if page not in (1, 2):
            raise FeatureError('BUFF 页号只接受 1 或 2。')
        with self.repo.inventory_transaction_scope() as conn:
            role = require_actor(conn, character_id, account_id)
            if skill == 0:
                conn.execute('DELETE FROM character_buff_registration_pages WHERE character_id=? AND page=?',
                             (character_id, page))
                return
            if skill not in self._eligible(conn, character_id, role):
                raise FeatureError('角色没有已学习且可登记的对应技能。')
            conn.execute('INSERT INTO character_buff_registration_pages VALUES (?, ?, ?) '
                         'ON CONFLICT(character_id, page) DO UPDATE SET skill=excluded.skill', (character_id, page, skill))

    def register(self, character_id, account_id, page, list_type, slot_index, item_id, *, expected_uid=None):
        if list_type not in (*INVENTORY_LISTS, WORN_LIST):
            raise FeatureError('该物品栏不能用于登记。')
        with self.repo.inventory_transaction_scope() as conn:
            role = require_actor(conn, character_id, account_id)
            skill = self._skill_for_page(conn, character_id, page)
            if skill not in self._eligible(conn, character_id, role):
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
                    job=role['job'], level=role['level'], equip_slot=target)[0]:
                raise FeatureError('该角色或装备部位无法登记此装备。')
            extra = _extra(row)
            if extra is None:
                raise FeatureError('装备实例数据需要先修复。')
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
            conn.execute('INSERT INTO character_buff_registration_slots VALUES (?, ?, ?, ?, ?) '
                         'ON CONFLICT(character_id, skill, slot) DO UPDATE SET '
                         'item_token=excluded.item_token, item_id=excluded.item_id',
                         (character_id, skill, target, token, item_id))
            return target

    def clear(self, character_id, account_id, page, target):
        if target not in BUFF_SLOTS:
            raise FeatureError('登记部位无效。')
        with self.repo.inventory_transaction_scope() as conn:
            require_actor(conn, character_id, account_id)
            skill = self._skill_for_page(conn, character_id, page)
            conn.execute('DELETE FROM character_buff_registration_slots WHERE character_id=? AND skill=? AND slot=?',
                         (character_id, skill, target))

    def _resolve(self, conn, character_id, skill):
        rows = conn.execute('SELECT slot, item_token, item_id FROM character_buff_registration_slots '
                            'WHERE character_id=? AND skill=? ORDER BY slot', (character_id, skill)).fetchall()
        if not rows:
            return {}
        items = conn.execute('SELECT list_type, slot_index, item_template_id AS item_id, expire_time, extra_json, option_value '
                             "FROM character_items WHERE owner_scope='character' AND owner_id=? "
                             'AND character_id=? AND list_type IN (0, 1, 7) AND stack_count=1 '
                             'UNION ALL SELECT 3, slot, item_id, expire_time, extra_json, option_value '
                             'FROM character_equipped_entries WHERE character_id=?',
                             (character_id, character_id, character_id))
        sources, collisions = {}, set()
        now = int(time())
        for item in items:
            token = (_extra(item) or {}).get(ITEM_TOKEN)
            if isinstance(token, str) and token and (not item['expire_time'] or item['expire_time'] > now):
                if token in sources:
                    collisions.add(token)
                sources[token] = item
        found = {}
        for binding in rows:
            token = binding['item_token']
            source = sources.get(token)
            if source and token not in collisions and binding['item_id'] == source['item_id']:
                found[binding['slot']] = BuffItem(source['item_id'], source['list_type'],
                                                  source['slot_index'], binding['slot'],
                                                  source['option_value'], source['extra_json'])
        return found

    def state(self, character_id, account_id):
        self.repo._ensure_schema()
        with self.repo.open() as conn:
            role = require_actor(conn, character_id, account_id)
            allowed = self._eligible(conn, character_id, role)
            pages = {page: self._skill_for_page(conn, character_id, page) for page in (1, 2)}
            return allowed, {page: (skill, self._resolve(conn, character_id, skill)) if skill in allowed else (None, {})
                             for page, skill in pages.items()}

    def casting_items(self, character_id, account_id, skill):
        self.repo._ensure_schema()
        with self.repo.open() as conn:
            role = require_actor(conn, character_id, account_id)
            if skill not in self._eligible(conn, character_id, role) or skill not in (
                    self._skill_for_page(conn, character_id, 1), self._skill_for_page(conn, character_id, 2)):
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
        job = role['job']
        grow, _ = decode_grow_type(role['grow_type'])
        worn_levels = equipment_skill_levels(worn, job, grow, allowed)
        equipped_levels = dict(worn_levels)
        for skill, registered in pages.values():
            if skill is None or not registered:
                continue
            loadout = worn | registered
            registered_aura = registered.get(AURA_ATTRIBUTE_EQUIP_SLOT)
            worn_aura = worn.get(AURA_ATTRIBUTE_EQUIP_SLOT)
            extra_items = ()
            if registered_aura and worn_aura and registered_aura.list_type != WORN_LIST:
                # A separately owned registered aura stacks with the worn aura.
                # A registration resolving to the worn slot is the same instance.
                loadout[AURA_ATTRIBUTE_EQUIP_SLOT] = worn_aura
                extra_items = (registered_aura,)
            equipped_levels[skill] = equipment_skill_levels(
                loadout, job, grow, (skill,), extra_items=extra_items).get(skill, 0)
        return equipped_levels, worn_levels
