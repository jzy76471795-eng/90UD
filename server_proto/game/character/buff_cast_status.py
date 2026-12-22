"""Resolve independently registered skill modifiers to this PVF's existing status IDs."""
from collections import Counter, defaultdict
from decimal import Decimal
from functools import lru_cache

from game.character.buff_skill_levels import active_equipment_skill_data
from game.character.collectbox_buff import BuffRegistration, load_catalog, registered_buff_loadout, require_actor
from pvf import pvf_runtime

CATALOG_PATH = 'etc/90us/buff_cast_status.etc'
SUPPORTED_FIELDS = frozenset(('level', 'static', 'cooltime', 'mp'))
# The local PVF editor can append integer tokens without adding new strings.
# Integer IDs are explicit opt-ins. Baseline archives do not advertise them.
_CARRIER_SOURCES = {
    973: (428, 441),
    974: (428, 441, 768),
    975: (428, 441, 777),
}


@lru_cache(maxsize=1)
def _catalog(reader):
    try:
        text = reader.read_text(CATALOG_PATH)
    except KeyError:
        return {}, frozenset(), ()
    rules = defaultdict(list)
    managed = set()
    combinations = {}
    owners = {}
    for line in text.splitlines():
        if not line.strip():
            continue
        fields = line.strip().strip(chr(96)).split('|')
        if len(fields) == 1 and fields[0].isdigit():
            sources = _CARRIER_SOURCES.get(int(fields[0]))
            if sources is None:
                raise ValueError('Unknown BUFF combination identifier')
            fields = [','.join(map(str, sources)), fields[0]]
        if len(fields) == 2 and ',' in fields[0]:
            sources = tuple(int(value) for value in fields[0].split(','))
            group = frozenset(sources)
            target = int(fields[1])
            if (len(group) != len(sources) or group in combinations or
                    not 0 < target <= 0xFFFFFFFF or target in combinations.values()):
                raise ValueError('Invalid BUFF combination')
            combinations[group] = target
            continue
        if len(fields) != 11:
            raise ValueError('Invalid BUFF equipment status mapping')
        status, job, skill, field, index, operator, amount, sign, copy, item, appendage = fields
        status, sign, copy = int(status), int(sign), int(copy)
        key = (int(job), int(skill), field, int(index), operator, Decimal(amount), sign)
        if (status in managed or copy != len(rules[key]) + 1 or operator not in ('+', '%')
                or sign not in (-1,1) or (sign < 0 and operator != '+')
                or int(item) <= 0 or int(appendage) <= 0):
            raise ValueError('Conflicting BUFF equipment status mapping')
        rules[key].append(status)
        managed.add(status)
        owners[status] = key[:2]
    if combinations:
        from game.guild.guild_benefits import GUILD_MEMBERSHIP_STATUS
        from game.shop.name_decoration_stats import NAME_DECORATION_STATUS_ID
        reserved = {GUILD_MEMBERSHIP_STATUS.status_id, NAME_DECORATION_STATUS_ID}
        for group, target in combinations.items():
            if (not group <= managed or target in managed or target in reserved
                    or len({owners[value] for value in group}) != 1):
                raise ValueError('Conflicting BUFF combination')
    # Longest match first so a complete set + weapon carrier takes precedence.
    ordered = tuple(sorted(combinations.items(), key=lambda entry: (-len(entry[0]), entry[1])))
    return dict(rules), frozenset(managed.union(combinations.values())), ordered


def _combine(projected, combinations):
    remaining = set(projected)
    result = set()
    for group, target in combinations:
        if group <= remaining:
            remaining.difference_update(group)
            result.add(target)
    return frozenset(remaining | result)


def managed_ids():
    return _catalog(pvf_runtime.ensure_shared_reader())[1]


def _counts(loadout, job, skill, *, extra_items=()):
    return Counter((job, skill, row['field'], row['index'], row['operation'], Decimal(str(row['value'])))
                   for row in active_equipment_skill_data(loadout, job, skill, extra_items=extra_items)
                   if row['field'] in SUPPORTED_FIELDS)


def _project(rules, worn, selected):
    extra = selected - worn
    removed = worn - selected
    # An additive adjustment can reverse the native contribution exactly. A percentage
    # cannot be inverted without the native stacking order, so do not compound a
    # conflicting factor or point adjustment on that field. Equal modifiers cancel.
    blocked_fields = {key[:4] for key in removed if key[4] == '%'}
    adjustments = defaultdict(set)
    for amounts, sign in ((extra,1), (removed,-1)):
        for key, count in amounts.items():
            field = key[:4]
            if key[2] not in SUPPORTED_FIELDS or field in blocked_fields:
                continue
            entries = rules.get((*key,sign), ())
            if len(entries) < count:
                # Applying only one side of this parameter's adjustment can
                # leave the worn and registered effects stacked incorrectly.
                blocked_fields.add(field)
                continue
            adjustments[field].update(entries[:count])
    return {status for field, statuses in adjustments.items() if field not in blocked_fields for status in statuses}


def desired_ids(repo, actor):
    rules, available, combinations = _catalog(pvf_runtime.ensure_shared_reader())
    if not available:
        return frozenset()
    character_id, account_id = actor
    buffs = BuffRegistration(repo,load_catalog())
    with repo.open(read_snapshot=True) as conn:
        # Guild refresh, inventory moves and page changes can race. Read this character's
        # learned skills, physical slots and registered instances in one snapshot.
        if not conn.in_transaction:
            conn.execute('BEGIN')
        role = require_actor(conn,character_id,account_id)
        eligible = buffs._eligible(conn, character_id, role)
        skill = buffs.selected_skill(conn, character_id, eligible)
        if skill is None:
            return frozenset()
        registered = buffs._resolve(conn, character_id, skill)
        if not registered:
            return frozenset()
        worn = buffs.worn_items(conn, character_id)
        loadout, extra_items = registered_buff_loadout(worn, registered)
        job = role['job']
        projected = _project(rules, _counts(worn, job, skill),
                             _counts(loadout, job, skill, extra_items=extra_items))
        return _combine(projected, combinations)
