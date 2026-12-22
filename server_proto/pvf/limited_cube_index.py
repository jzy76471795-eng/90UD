"""Read limited-cube rules from the active server PVF."""
from __future__ import annotations

from collections.abc import Callable
from dataclasses import dataclass
from functools import lru_cache

from game.character.item_metadata import resolve_item_metadata
from pvf import pvf_runtime


@dataclass(frozen=True)
class LimitedCubeRule:
    targets: frozenset[int]
    materials: tuple[tuple[int, int], ...]
    results: tuple[tuple[int, int], ...]
    places: frozenset[str]
    accepts_expired_target: bool

    @property
    def total_weight(self) -> int:
        return sum(weight for _, weight in self.results)

    def draw(self, randbelow: Callable[[int], int]) -> int:
        roll = randbelow(self.total_weight)
        if not 0 <= roll < self.total_weight:
            raise ValueError("invalid limited-cube roll")
        for item_id, weight in self.results:
            if roll < weight:
                return item_id
            roll -= weight
        raise ValueError("limited-cube result missing")


def _sections(text: str) -> dict[str, tuple[str, ...]]:
    sections: dict[str, list[str]] = {}
    current = ""
    for line in map(str.strip, text.splitlines()):
        if line.startswith("[") and line.endswith("]"):
            if line.startswith("[/"):
                current = ""
            else:
                current = line
                sections.setdefault(current, [])
        elif current and line:
            if line.startswith("`") and line.endswith("`"):
                sections[current].append(line[1:-1])
            else:
                sections[current].extend(line.split())
    return {tag: tuple(values) for tag, values in sections.items()}


def parse_limited_cube(text: str) -> LimitedCubeRule:
    sections = _sections(text)
    if (
        sections.get("[stackable type]", ())[:1] != ("[upgrade limit cube]",)
        or sections.get("[action type]") != ("[limited cube]",)
        or "[upgrade limit cube info]" not in sections
    ):
        raise ValueError("not a limited cube")

    def rows(tag: str, width: int) -> tuple[tuple[int, ...], ...]:
        values = tuple(map(int, sections.get(tag, ())))
        if not values or len(values) % width or any(not 0 < value <= 0xFFFFFFFF for value in values):
            raise ValueError(f"invalid limited-cube section {tag}")
        return tuple(values[i : i + width] for i in range(0, len(values), width))

    targets = rows("[A condition item]", 2)
    materials = rows("[B condition item]", 2)
    results = rows("[result item]", 3)
    target_ids = frozenset(item_id for item_id, _ in targets)
    result_ids = frozenset(item_id for item_id, _, _ in results)
    places = frozenset(sections.get("[action usable place]", ()))
    if (
        any(count != 1 for _, count in targets)
        or any(count != 1 for _, count, _ in results)
        or len(target_ids) != len(targets)
        or len(result_ids) != len(results)
        or not result_ids <= target_ids
        or materials != ((3037, 10),)
        or not places
        or not places <= {"[village]", "[seria room]"}
    ):
        raise ValueError("unsupported limited-cube rules")
    return LimitedCubeRule(
        target_ids,
        materials,
        tuple((item_id, weight) for item_id, _, weight in results),
        places,
        "[usable expired item]" in sections,
    )


@lru_cache(maxsize=128)
def resolve_limited_cube(item_id: int) -> LimitedCubeRule | None:
    metadata = resolve_item_metadata(item_id)
    if not metadata.is_stackable or metadata.action_type != "[limited cube]" or not metadata.source_path:
        return None
    try:
        return parse_limited_cube(pvf_runtime.read_text(metadata.source_path))
    except (KeyError, ValueError):
        return None
