"""Apply a verified Chronicle essence to an ordinary backpack slot."""

from dataclasses import asdict, dataclass
import json
from pathlib import Path
import re
from time import time
from types import MappingProxyType

from game.character.amplify_option import AMPLIFY_TYPE_UNIDENTIFIED, parse_amplify_state
from game.character.chronicle_projection import (
    CHRONICLE_OPTIONS_KEY,
    ChronicleOption,
    read_chronicle_options,
)
from game.character.enchant_by_bead import _parse_lst_id_path_map
from game.character.item_metadata import EQUIPMENT_TYPE_TO_SLOT, job_label_for_id
from pvf.nkpi_reader import PvfReader


BACKPACK = 0
STATE_KEY = CHRONICLE_OPTIONS_KEY
_ESSENCE_COLORS = {1299: 0, 1300: 1, 1301: 2, 10090758: 0, 10090759: 1, 10090760: 2}
_TYPE_WITH_DURABILITY = frozenset(("weapon", "coat", "shoulder", "pants", "shoes", "waist"))
_TYPE_WITHOUT_DURABILITY = frozenset(("amulet", "wrist", "ring", "support", "magic stone"))
_ENCHANT = re.compile(r"(?ms)^\[3choro enchant\]\s*\n(.*?)^\[/3choro enchant\]\s*$")
_CHECK = re.compile(r"(?m)^\[check\][^\S\n]*\n")
_SKILL = re.compile(r"(?ms)^\[skill\]\s*\n(\d+)\s*\n(.*?)^\[/skill\]")
_TARGET_CHECK = re.compile(r"(?ms)^\[character item check\][^\S\n]*\n(.*?)^\[/character item check\][^\S\n]*$")
_USABLE_JOB = re.compile(r"(?ms)^\[usable job\][^\S\n]*\n(.*?)^\[/usable job\][^\S\n]*$")


class ChronicleRejected(ValueError):
    """This application attempt made no durable inventory changes."""


@dataclass(frozen=True)
class ChronicleApplyRequest:
    account_id: int
    character_id: int
    essence_slot: int
    essence_uid: int
    essence_template: int
    target_list: int
    target_slot: int
    target_uid: int
    target_template: int
    option_no: int


@dataclass(frozen=True)
class ChronicleApplyResult:
    essence_remaining: int
    target_slot: int
    target_uid: int
    option: ChronicleOption
    target_extra_json: str


def _tag_values(text: str, tag: str, count: int) -> tuple[str, ...]:
    lines = [line.strip() for line in text.splitlines()]
    indexes = [index for index, line in enumerate(lines) if line == f"[{tag}]"]
    if len(indexes) != 1:
        raise ChronicleRejected("unverified_recipe")
    found = tuple(lines[indexes[0] + 1:indexes[0] + 1 + count])
    if len(found) != count or not all(found):
        raise ChronicleRejected("unverified_recipe")
    return found


def _label(token: str) -> str:
    return token.strip().strip("`").strip("[]").lower()


def _class_part(tokens: tuple[str, ...]) -> tuple[int, int, str]:
    job, grow = map(int, tokens[:2])
    part = _label(tokens[2])
    if not 0 <= job <= 255 or not 0 <= grow <= 15 or not part:
        raise ChronicleRejected("unverified_recipe")
    return job, grow, part


@dataclass(frozen=True)
class _Equipment:
    part: str
    equipment_type: int
    maximum_durability: int
    checks: frozenset[tuple[int, int, str]]
    usable_jobs: frozenset[str]


@dataclass(frozen=True)
class _Essence:
    aura_id: int
    probabilities: tuple[int, int]
    checks: dict[tuple[int, int, str], list[tuple[tuple[int, tuple[str, ...]], ...]]]


def _parse_essence(text: str, expected_color: int) -> _Essence:
    if (_tag_values(text, "action type", 1) != ("`[3rd chronicle ability enchant]`",)
            or _tag_values(text, "type", 1) != (str(expected_color),)):
        raise ChronicleRejected("unverified_recipe")
    blocks = _ENCHANT.findall(text)
    if len(blocks) != 1 or "[import script]" in text:
        raise ChronicleRejected("unverified_recipe")
    first, second = map(int, _tag_values(blocks[0], "probability", 2))
    if not all(0 <= threshold <= 100 for threshold in (first, second)):
        raise ChronicleRejected("unverified_recipe")

    checks = {}
    for block in _CHECK.split(blocks[0])[1:]:
        label = _class_part(tuple(block.splitlines()[:3]))
        skills = tuple((int(index), tuple(line.strip() for line in raw.splitlines() if line.strip()))
                       for index, raw in _SKILL.findall(block))
        # Preserve a malformed block in the index so it cannot make an otherwise
        # duplicated group look unique.
        lines = [line.strip() for line in block.splitlines()]
        if (lines.count("[skill]") != len(skills) or lines.count("[/skill]") != len(skills)
                or lines.count("[/check]") != 1):
            skills = ()
        checks.setdefault(label, []).append(skills)
    if not checks:
        raise ChronicleRejected("unverified_recipe")
    return _Essence(1254 + expected_color, (first, second), checks)


def _parse_equipment(text: str) -> _Equipment:
    if _tag_values(text, "rarity", 1) != ("5",):
        raise ChronicleRejected("unsupported_target_equipment")
    part = _label(_tag_values(text, "equipment type", 1)[0])
    equipment_type = EQUIPMENT_TYPE_TO_SLOT.get(f"[{part}]")
    declares_durability = any(line.strip() == "[durability]" for line in text.splitlines())
    if part in _TYPE_WITH_DURABILITY:
        maximum = int(_tag_values(text, "durability", 1)[0])
        if not 1 <= maximum <= 0xFFFF:
            raise ChronicleRejected("unsupported_target_equipment")
    elif part in _TYPE_WITHOUT_DURABILITY:
        if declares_durability and _tag_values(text, "durability", 1) != ("0",):
            raise ChronicleRejected("unsupported_target_equipment")
        maximum = 0
    else:
        raise ChronicleRejected("unsupported_target_equipment")

    tagged = _TARGET_CHECK.findall(text)
    if not tagged or len(tagged) != sum(line.strip() == "[character item check]" for line in text.splitlines()):
        raise ChronicleRejected("unsupported_target_equipment")
    checks = set()
    for block in tagged:
        values = [line.strip() for line in block.splitlines() if line.strip()]
        if not values or len(values) % 3:
            raise ChronicleRejected("unsupported_target_equipment")
        for offset in range(0, len(values), 3):
            entry = _class_part(tuple(values[offset:offset + 3]))
            if entry[2] != part:
                raise ChronicleRejected("unsupported_target_equipment")
            checks.add(entry)
    job_sections = _USABLE_JOB.findall(text)
    if len(job_sections) != 1:
        raise ChronicleRejected("unsupported_target_equipment")
    jobs = frozenset(_label(line) for line in job_sections[0].splitlines() if line.strip())
    if not jobs or equipment_type is None:
        raise ChronicleRejected("unsupported_target_equipment")
    return _Equipment(part, equipment_type, maximum, frozenset(checks), jobs)


def _select(essence: _Essence, key: tuple[int, int, str], option_no: int) -> None:
    groups = essence.checks.get(key, ())
    if len(groups) > 1:
        raise ChronicleRejected("ambiguous_chronicle_recipe")
    if not groups:
        raise ChronicleRejected("unsupported_essence_option")
    chosen = [fields for index, fields in groups[0] if index == option_no]
    if len(chosen) > 1:
        raise ChronicleRejected("ambiguous_chronicle_recipe")
    if not chosen:
        raise ChronicleRejected("unsupported_essence_option")
    fields = chosen[0]
    allowed_jobs = {job_label_for_id(key[0]), "all"}
    if (not fields or len(fields) % 7
            or any(_label(fields[index]) not in allowed_jobs or not fields[index + 1].isdigit()
                   for index in range(0, len(fields), 7))):
        raise ChronicleRejected("unverified_recipe")


class VerifiedChronicleCatalog:
    """Index the six essence definitions and lazily read requested gear from the pinned PVF."""

    def __init__(self, path: Path, expected_sha256: str):
        path = Path(path)
        try:
            self._reader = PvfReader.open(path, memory=True, source_sha256=expected_sha256)
        except (OSError, ValueError) as exc:
            raise ChronicleRejected("unverified_pvf_version") from exc
        self.pvf_sha256 = self._reader.source_sha256
        try:
            self._equipment_paths = _parse_lst_id_path_map(self._reader.read_text("equipment/equipment.lst"))
            stack_paths = _parse_lst_id_path_map(self._reader.read_text("stackable/stackable.lst"))
            rules = {item: _parse_essence(self._reader.read_text("stackable/" + stack_paths[item]), color)
                     for item, color in _ESSENCE_COLORS.items()}
        except (IndexError, KeyError, ValueError) as exc:
            raise ChronicleRejected("unverified_recipe") from exc
        self._rules = MappingProxyType(rules)
        self.probabilities = MappingProxyType({item: rule.probabilities for item, rule in rules.items()})
        self._equipment = {}

    def equipment_for(self, item: int) -> _Equipment:
        if item not in self._equipment:
            try:
                data = self._reader.read_text("equipment/" + self._equipment_paths[item])
                self._equipment[item] = _parse_equipment(data)
            except (IndexError, KeyError, ValueError) as exc:
                raise ChronicleRejected("unsupported_target_equipment") from exc
        return self._equipment[item]

    def option_for(self, request: ChronicleApplyRequest, job: int, grow: int, target: _Equipment) -> ChronicleOption:
        rule = self._rules.get(request.essence_template)
        if rule is None:
            raise ChronicleRejected("unsupported_essence_option")
        check = (job, grow, target.part)
        if check not in target.checks or not target.usable_jobs.intersection((job_label_for_id(job), "all")):
            raise ChronicleRejected("character_does_not_match_equipment")
        _select(rule, check, request.option_no)
        return ChronicleOption(rule.aura_id, job, grow, target.equipment_type, request.option_no)

    def stored_option_matches(self, option: ChronicleOption, target: _Equipment) -> bool:
        if option.equipment_type != target.equipment_type:
            return False
        key = (option.job, option.first_grow_type, target.part)
        for rule in self._rules.values():
            if rule.aura_id == option.aura_id:
                try:
                    _select(rule, key, option.option_no)
                except ChronicleRejected:
                    continue
                return True
        return False

    def require_certain_stage(self, request: ChronicleApplyRequest, applied: int) -> None:
        if self.probabilities[request.essence_template][applied] != 100:
            raise ChronicleRejected("unverified_stage_probability")


@dataclass(frozen=True)
class _Slot:
    uid: int
    template: int
    kind: str
    count: int
    lock: int
    seal: int
    expires: int
    durability: int | None
    extra: str | None


def _verify_request(request: ChronicleApplyRequest) -> None:
    identities = (request.account_id, request.character_id, request.essence_uid, request.essence_template,
                  request.target_uid, request.target_template)
    if (any(type(value) is not int or value <= 0 for value in identities)
            or type(request.target_list) is not int or request.target_list != BACKPACK
            or any(type(slot) is not int or not 3 <= slot <= 0xFFFF
                   for slot in (request.essence_slot, request.target_slot))
            or request.essence_slot == request.target_slot or request.essence_uid == request.target_uid
            or type(request.option_no) is not int or not 0 <= request.option_no <= 31):
        raise ChronicleRejected("invalid_backpack_request")


def _locked_slots(connection, character_id: int, slots: tuple[int, int], lock: str) -> dict[int, _Slot]:
    rows = connection.execute(
        "SELECT slot_index,item_uid,item_template_id,item_kind,stack_count,equipment_lock_id,"
        "seal_flag,expire_time,durability,extra_json FROM character_items "
        "WHERE character_id=? AND list_type=0 AND slot_index IN (?,?) ORDER BY slot_index" + lock,
        (character_id, *sorted(slots)),
    ).fetchall()
    return {row[0]: _Slot(*tuple(row)[1:]) for row in rows}


def _target_extra(raw: str | None) -> tuple[dict, tuple[ChronicleOption, ...]]:
    def unique_object(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ChronicleRejected("target_extra_invalid")
            result[key] = value
        return result

    try:
        value = json.loads(raw or "{}", object_pairs_hook=unique_object)
    except (TypeError, UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise ChronicleRejected("target_extra_invalid") from exc
    if not isinstance(value, dict):
        raise ChronicleRejected("target_extra_invalid")
    if any(name != STATE_KEY and ("chronicle" in name.lower() or "choro" in name.lower()) for name in value):
        raise ChronicleRejected("target_extra_invalid")
    options = read_chronicle_options(value)
    if STATE_KEY in value and not options:
        raise ChronicleRejected("target_extra_invalid")
    return value, options


def apply_chronicle_first(repo, catalog: VerifiedChronicleCatalog, request: ChronicleApplyRequest,
                          *, now_unix: int | None = None) -> ChronicleApplyResult:
    """Lock, validate, consume one essence, and persist one or two options."""
    _verify_request(request)
    equipment = catalog.equipment_for(request.target_template)
    now = int(time()) if now_unix is None else int(now_unix)
    with repo.inventory_transaction_scope() as connection:
        lock = " FOR UPDATE" if getattr(connection, "dialect", None) == "mysql" else ""
        owner = connection.execute(
            "SELECT account_id,job,grow_type FROM characters WHERE character_id=? AND delete_flag=0" + lock,
            (request.character_id,),
        ).fetchone()
        if owner is None or int(owner[0]) != request.account_id:
            raise ChronicleRejected("account_does_not_own_character")
        option = catalog.option_for(request, int(owner[1]), int(owner[2]) & 0x0F, equipment)

        slots = _locked_slots(connection, request.character_id, (request.essence_slot, request.target_slot), lock)
        target = slots.get(request.target_slot)
        if (target is None or (target.uid, target.template) != (request.target_uid, request.target_template)
                or target.kind != "equipment" or target.count != 1
                or target.lock or target.seal or (target.expires and target.expires <= now)):
            raise ChronicleRejected("target_slot_unavailable")
        if target.durability not in (None, equipment.maximum_durability):
            raise ChronicleRejected("target_needs_repair")
        extra, existing = _target_extra(target.extra)
        if parse_amplify_state(target.extra)[0] & AMPLIFY_TYPE_UNIDENTIFIED:
            raise ChronicleRejected("target_unidentified")

        target_class = (option.job, option.first_grow_type, option.equipment_type)
        if any((entry.job, entry.first_grow_type, entry.equipment_type) != target_class
               or not catalog.stored_option_matches(entry, equipment) for entry in existing):
            raise ChronicleRejected("target_option_incompatible")
        if any((entry.aura_id, entry.option_no) == (option.aura_id, option.option_no) for entry in existing):
            raise ChronicleRejected("duplicate_chronicle_option")
        if len(existing) == 2:
            raise ChronicleRejected("chronicle_option_limit")
        catalog.require_certain_stage(request, len(existing))

        essence = slots.get(request.essence_slot)
        if (essence is None or (essence.uid, essence.template) != (request.essence_uid, request.essence_template)
                or essence.kind != "stackable" or not 1 <= essence.count <= 0xFFFF
                or essence.lock or essence.seal or (essence.expires and essence.expires <= now)):
            raise ChronicleRejected("essence_slot_unavailable")

        extra[STATE_KEY] = [asdict(entry) for entry in (*existing, option)]
        value = json.dumps(extra, ensure_ascii=False, sort_keys=True, separators=(",", ":"))
        consumed, _, detail = repo.consume_inventory_item(
            request.character_id, list_type=BACKPACK, slot_index=request.essence_slot, count=1,
            reject_locked=True, expected_item_uid=request.essence_uid,
        )
        if not consumed or detail["removed"] != 1 or detail["item_template_id"] != request.essence_template:
            raise ChronicleRejected("consume_essence_failed")
        updated = connection.execute(
            "UPDATE character_items SET extra_json=?,updated_at=CURRENT_TIMESTAMP "
            "WHERE character_id=? AND list_type=0 AND slot_index=? AND item_uid=?",
            (value, request.character_id, request.target_slot, request.target_uid),
        )
        if updated.rowcount != 1:
            raise ChronicleRejected("target_update_failed")
        return ChronicleApplyResult(detail["remaining"], request.target_slot, request.target_uid, option, value)
