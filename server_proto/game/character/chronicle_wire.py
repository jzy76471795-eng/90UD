"""90US Chronicle refinement response bodies."""

from dataclasses import dataclass
from struct import Struct
from typing import Sequence


_ACCEPTED_RESULT = Struct("<BHHBBHB")
_RECOVERY_ROW = Struct("<HII")


@dataclass(frozen=True)
class ChronicleRecovery:
    inventory_slot: int
    item_template_id: int
    item_value: int


def build_0172_result(
    *,
    essence_slot: int,
    essence_remaining: int,
    target_container: int,
    target_slot: int,
    succeeded: bool,
    recoveries: Sequence[ChronicleRecovery] = (),
) -> bytes:
    """Encode an accepted backpack attempt and its gameplay outcome."""
    if target_container != 0:
        raise ValueError("0172 equipped-target response is outside the verified layout")
    if type(succeeded) is not bool:
        raise ValueError("0172 result must be success or equipment break")
    if succeeded and recoveries:
        raise ValueError("0172 success cannot contain break recovery rows")
    header = _ACCEPTED_RESULT.pack(
        1, essence_slot, essence_remaining, int(succeeded), target_container, target_slot, len(recoveries),
    )
    return header + b"".join(
        _RECOVERY_ROW.pack(row.inventory_slot, row.item_template_id, row.item_value)
        for row in recoveries
    )
