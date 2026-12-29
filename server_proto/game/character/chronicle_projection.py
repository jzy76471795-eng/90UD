"""Project persisted Chronicle options into the verified 90US equipment layouts."""

from __future__ import annotations

import json
from collections.abc import Mapping, Sequence
from dataclasses import dataclass
from struct import Struct


CHRONICLE_OPTIONS_KEY = "chronicle_options_v1"
ITEM_CHRONICLE_OFFSET = 0x27
ITEM_EXPIRATION_OFFSET = 0x38

_EQUIPMENT_TYPES = frozenset((12, *range(14, 24)))
_FIELDS = frozenset(("aura_id", "job", "first_grow_type", "equipment_type", "option_no"))
_OPTION = Struct("<IBBBB")
_PARALLEL_OPTIONS = Struct("<BII8B")


@dataclass(frozen=True, slots=True)
class ChronicleOption:
    aura_id: int
    job: int
    first_grow_type: int
    equipment_type: int
    option_no: int

    def wire_values(self) -> tuple[int, int, int, int, int]:
        return self.aura_id, self.job, self.first_grow_type, self.equipment_type, self.option_no


def _validated(options: Sequence[ChronicleOption]) -> tuple[ChronicleOption, ...]:
    if len(options) > 2:
        return ()
    keys = set()
    for option in options:
        if not isinstance(option, ChronicleOption):
            return ()
        values = option.wire_values()
        if any(type(value) is not int for value in values):
            return ()
        aura_id, job, first_grow_type, equipment_type, option_no = values
        if (not 1254 <= aura_id <= 1256 or not 0 <= job <= 255 or not 0 <= first_grow_type <= 15
                or equipment_type not in _EQUIPMENT_TYPES or not 0 <= option_no <= 31):
            return ()
        key = (aura_id, option_no)
        if key in keys:
            return ()
        keys.add(key)
    return tuple(options)


def read_chronicle_options(extra_json: Mapping | str | None) -> tuple[ChronicleOption, ...]:
    """Read the versioned list. Legacy or malformed data projects no options."""
    if isinstance(extra_json, str):
        try:
            extra_json = json.loads(extra_json)
        except (ValueError, RecursionError):
            return ()
    if not isinstance(extra_json, Mapping):
        return ()
    entries = extra_json.get(CHRONICLE_OPTIONS_KEY)
    if not isinstance(entries, list) or not 1 <= len(entries) <= 2:
        return ()
    if any(not isinstance(entry, Mapping) or entry.keys() != _FIELDS for entry in entries):
        return ()
    return _validated(tuple(ChronicleOption(**entry) for entry in entries))


def encode_chronicle_options(options: Sequence[ChronicleOption]) -> bytes:
    """Encode an ordinary USERINFO1 equipment record's option list."""
    checked = _validated(options)
    return bytes((len(checked),)) + b"".join(_OPTION.pack(*option.wire_values()) for option in checked)


def encode_chronicle_list(extra_json: Mapping | str | None) -> bytes:
    return encode_chronicle_options(read_chronicle_options(extra_json))


def apply_chronicle_to_entry108(row: bytearray, extra_json: Mapping | str | None) -> bool:
    """Write the parallel 17-byte option arrays only for a valid stored list."""
    checked = read_chronicle_options(extra_json)
    if len(row) != 108 or not checked:
        return False
    first = checked[0].wire_values()
    second = checked[1].wire_values() if len(checked) == 2 else (0, 0, 0, 0, 0)
    _PARALLEL_OPTIONS.pack_into(
        row, ITEM_CHRONICLE_OFFSET, len(checked),
        first[0], second[0], first[1], second[1], first[2], second[2],
        first[3], second[3], first[4], second[4],
    )
    return True
