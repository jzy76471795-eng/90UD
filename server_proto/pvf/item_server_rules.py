from __future__ import annotations

import json
from dataclasses import dataclass
from datetime import datetime

from pvf.nkpi_reader import PvfReader


ITEM_SERVER_RULES_PATH = "etc/90us/item_server_rules.json"
_RULE_FIELDS = {"avatar_option_change_grade", "expiration_date", "quest_exp_only"}


@dataclass(frozen=True, slots=True)
class ItemServerRule:
    avatar_option_change_grade: int = 0
    expiration_timestamp: int = 0
    quest_exp_only: bool = False


def read_item_server_rules(reader: PvfReader) -> dict[int, ItemServerRule]:
    try:
        text = reader.read_text(ITEM_SERVER_RULES_PATH)
    except KeyError:
        return {}
    try:
        rows = json.loads(text)
        if not isinstance(rows, dict):
            raise ValueError("expected an object keyed by item ID")
        rules = {}
        for item, values in rows.items():
            item_id = int(item)
            if str(item_id) != item or not 0 < item_id <= 0xFFFFFFFF:
                raise ValueError(f"invalid item ID {item!r}")
            if not isinstance(values, dict) or not values or values.keys() - _RULE_FIELDS:
                raise ValueError(f"invalid rule fields for item {item_id}")
            grade = values.get("avatar_option_change_grade", 0)
            quest_exp_only = values.get("quest_exp_only", False)
            if type(grade) is not int or not 0 <= grade <= 255 or type(quest_exp_only) is not bool:
                raise ValueError(f"invalid grade or experience scope for item {item_id}")
            expiry = 0
            if "expiration_date" in values:
                deadline = datetime.fromisoformat(values["expiration_date"])
                if deadline.utcoffset() is None:
                    raise ValueError(f"expiration_date must include a timezone for item {item_id}")
                expiry = int(deadline.timestamp())
                if not 0 < expiry <= 0xFFFFFFFF:
                    raise ValueError(f"invalid expiration_date for item {item_id}")
            rules[item_id] = ItemServerRule(grade, expiry, quest_exp_only)
        return rules
    except (ValueError, TypeError, OverflowError, OSError) as exc:
        raise ValueError(f"invalid PVF item rules ({ITEM_SERVER_RULES_PATH}): {exc}") from exc
