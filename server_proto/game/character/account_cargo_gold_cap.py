"""Stage3 accountcargo gold limits from the existing shared memory PVF.

The native [upgrade info] row has six integers. Its first integer is the
selection key and second integer is the total cargo-gold capacity. The
current Stage3 profile requires all ten keys; no default for an unknown key.
"""
from __future__ import annotations

from dataclasses import dataclass
import re
import threading
from typing import Any

from config import PVF_PATH
from pvf import pvf_runtime

ACCOUNT_CARGO_SCRIPT_PATH = "etc/accountcargo.etc"
_EXPECTED_KEYS = frozenset(range(8, 81, 8))
_SUPPORTED_KEYS = _EXPECTED_KEYS | {1}
_LOCK = threading.RLock()
_READER: Any = None
_STAGES: dict[int, "AccountCargoStage"] | None = None


@dataclass(frozen=True)
class AccountCargoStage:
    selection_key: int
    gold_cap: int
    material_id: int
    material_count: int
    gold_cost: int
    cash_shop_id: int


def parse_account_cargo_stages(text: str) -> dict[int, AccountCargoStage]:
    sections = re.findall(
        r"\[upgrade info\]\s*(.*?)\s*\[/upgrade info\]", text,
        re.IGNORECASE | re.DOTALL,
    )
    if len(sections) != 1:
        raise ValueError("accountcargo requires exactly one [upgrade info] section")
    tokens = sections[0].split()
    if not tokens or len(tokens) % 6 or any(not re.fullmatch(r"-?\d+", token) for token in tokens):
        raise ValueError("accountcargo upgrade rows require six integer fields")
    values = [int(token) for token in tokens]
    stages: dict[int, AccountCargoStage] = {}
    for offset in range(0, len(values), 6):
        key, gold_cap, material_id, material_count, gold_cost, cash_id = values[offset:offset + 6]
        if key not in _SUPPORTED_KEYS or key in stages:
            raise ValueError("accountcargo duplicate or unknown selection key")
        if not 0 < gold_cap <= 0xFFFFFFFF:
            raise ValueError("accountcargo gold capacity outside u32 range")
        if material_count < 0 or (material_count and material_id <= 0) or gold_cost < 0 or cash_id < -1:
            raise ValueError("accountcargo invalid stage costs")
        stages[key] = AccountCargoStage(key, gold_cap, material_id, material_count, gold_cost, cash_id)
    if not _EXPECTED_KEYS <= set(stages):
        raise ValueError("accountcargo upgrade selection keys incomplete")
    return stages


def parse_account_cargo_gold_caps(text: str) -> dict[int, int]:
    return {key: stage.gold_cap for key, stage in parse_account_cargo_stages(text).items()}


def clear_account_cargo_gold_cap_cache() -> None:
    global _READER, _STAGES
    with _LOCK:
        _READER = None
        _STAGES = None


def _prepared_reader() -> Any:
    reader = pvf_runtime.get_shared_reader(PVF_PATH)
    if reader is None or not pvf_runtime.is_memory_prepared(PVF_PATH):
        raise RuntimeError("accountcargo limits require the prepared shared PVF reader")
    return reader


def _warm_stages() -> dict[int, AccountCargoStage]:
    global _READER, _STAGES
    reader = _prepared_reader()
    if reader is not _READER or _STAGES is None:
        # Read only the known script; do not open another reader or scan paths.
        stages = parse_account_cargo_stages(reader.read_text(ACCOUNT_CARGO_SCRIPT_PATH))
        _READER, _STAGES = reader, stages
    return _STAGES


def warmup_account_cargo_gold_caps() -> dict[str, int | str]:
    """Hard boot domain: call after shared PVF preparation, before listeners."""
    with _LOCK:
        stages = _warm_stages()
        return {
            "script": ACCOUNT_CARGO_SCRIPT_PATH,
            "selection_key_count": len(stages),
            "max_gold": max(row.gold_cap for row in stages.values()),
        }


def get_account_cargo_gold_cap(selection_key: int) -> int:
    """Return a validated key's total capacity; fail closed if unavailable."""
    if type(selection_key) is not int or selection_key not in _SUPPORTED_KEYS:
        raise ValueError("accountcargo selection key unknown or invalid")
    with _LOCK:
        reader = _prepared_reader()
        if reader is not _READER or _STAGES is None:
            raise RuntimeError("accountcargo limits require explicit warmup for this shared reader")
        stage = _STAGES.get(selection_key)
        if stage is None:
            raise ValueError("accountcargo selection key missing in PVF")
        return stage.gold_cap


def next_account_cargo_stage(selection_key: int) -> AccountCargoStage | None:
    with _LOCK:
        stages = _warm_stages()
        next_key = min((key for key in stages if key > selection_key), default=None)
        return stages[next_key] if next_key is not None else None
