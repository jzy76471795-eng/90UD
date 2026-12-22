"""Per-run arena schedule and room-map overlay, with the reference day policy."""
from dataclasses import dataclass
from datetime import datetime
from hashlib import sha256
from math import isfinite
from struct import Struct, pack, unpack


CONFIG = "etc/tagtournament/tagtournament.etc"
POLICY = "local-tag-daily-v1"
TOKEN = Struct("<Bi")
MODES = {320: 1, 336: 2}
ELEMENTS = ("火", "冰", "光", "暗")


class ArenaRoundUncommitted(ValueError):
    """The previous encounter finished but its durable result is pending."""


@dataclass(frozen=True)
class ArenaRound:
    map_id: int
    monster_id: int
    weakness: str
    multiplier: float
    optional: bool


@dataclass(frozen=True)
class ArenaDay:
    dungeon_id: int
    day: int
    fingerprint: str
    rounds: tuple[ArenaRound, ...]
    common_weakness: str = ""


@dataclass(frozen=True)
class ArenaRoomBinding:
    schedule: ArenaDay
    channel_id: int
    character_id: int
    run_started: float
    start_map_id: int


def service_day(moment: datetime) -> int:
    if moment.utcoffset() is None:
        raise ValueError("Arena service day requires a timezone-aware time")
    return (int(moment.timestamp()) + 7200) // 86400


def config_sections(reader):
    """Match the pinned Go ARC decoder's text hash, including spaces/float formatting."""
    content = reader.read_raw(CONFIG)
    sections = {}
    current = None
    fragments = []
    for token_type, value in TOKEN.iter_unpack(content):
        if token_type == 3:
            label = reader.resolve_name(value)
            current = label.removeprefix("[").removesuffix("]").strip().lower()
            if not current or current in sections:
                raise ValueError(f"Duplicate or empty arena config section: {label}")
            sections[current] = []
            fragments.append(f"\n{label}\n")
        elif current is None:
            raise ValueError("Arena token comes before its section")
        elif token_type == 0:
            sections[current].append(value)
            fragments.append(f"{value} ")
        elif token_type == 2:
            decoded, = unpack("<f", pack("<i", value))
            if not isfinite(decoded):
                raise ValueError("Unexpected non-finite arena number")
            decimal = f"{decoded:.2f}"
            sections[current].append(float(decimal))
            fragments.append(f"{decimal} ")
        else:
            raise ValueError(f"Unexpected arena config token kind: {token_type}")
    digest = sha256("".join(fragments).encode("utf-8")).hexdigest()
    return sections, digest


def choose(sections, label, day, fingerprint):
    name = {
        "normal": "tag tournament random map",
        "special": "tag tournament special map",
        "hard": "tag tournament hard map",
    }[label]
    values = sections[name]
    if not values or len(values) % 2 != 1 or any(type(value) is not int or not 0 < value <= 0xFFFFFFFF for value in values):
        raise ValueError(f"Invalid arena map pool {name}")
    if sections["/" + name]:
        raise ValueError(f"Invalid closing tag for {name}")
    take = values[0]
    rows = list(zip(values[1::2], values[2::2]))
    if take > len(rows) or len({row[0] for row in rows}) != len(rows) or len({row[1] for row in rows}) != len(rows):
        raise ValueError(f"Duplicate or incomplete arena map pool {name}")
    prefix = f"{POLICY}/{fingerprint}/{day}/{label}/".encode("utf-8")
    return tuple(sorted(rows, key=lambda row: sha256(prefix + pack("<II", *row)).digest())[:take])


def weakness_byte(day, fingerprint, mode, label, monster_id):
    key = f"{POLICY}/{fingerprint}/{day}/{mode}/{label}/{monster_id}".encode("utf-8")
    return sha256(key).digest()[0]


def build_schedule(reader, moment: datetime, dungeon_id: int) -> ArenaDay:
    sections, fingerprint = config_sections(reader)
    if tuple(sections["tag tournament dungeon list"]) != tuple(MODES):
        raise ValueError("Arena dungeon list differs from the reserved routes")
    mode = MODES[dungeon_id]
    day = service_day(moment)
    common = ""
    if mode == 1:
        planned = choose(sections, "normal", day, fingerprint)
        special = choose(sections, "special", day, fingerprint)
        if len(planned) != 4 or len(special) != 1:
            raise ValueError("Normal arena requires four rounds and one optional round")
        rows = tuple((row, 1.0, False) for row in planned) + tuple((row, 1.0, True) for row in special)
    else:
        planned = choose(sections, "hard", day, fingerprint)
        count, *balance = sections["tag tournament hard mode balance"]
        if count != 7 or len(planned) != count or len(balance) != count or any(multiplier <= 0 for multiplier in balance):
            raise ValueError("Hard arena requires its seven configured round multipliers")
        rows = tuple((row, multiplier, False) for row, multiplier in zip(planned, balance))
        common = "物理" if weakness_byte(day, fingerprint, mode, "common-weakness", 0) % 2 == 0 else "魔法"
    return ArenaDay(dungeon_id, day, fingerprint, tuple(
        ArenaRound(
            map_id, monster_id,
            "" if optional else ELEMENTS[weakness_byte(day, fingerprint, mode, "element-weakness", monster_id) % 4],
            multiplier, optional,
        )
        for (map_id, monster_id), multiplier, optional in rows
    ), common)


def validate_round_room(schedule, maze, resolve_map, load_monsters, basis_level):
    """Confirm that every daily map is usable without changing the shared maze."""
    if basis_level != (100 if schedule.dungeon_id == 320 else 120):
        raise ValueError("Unexpected arena map basis level")
    count = len(schedule.rounds)
    if list(maze.start_maps) != [(0, 0)] or list(maze.boss_maps) != [(count, 0)]:
        raise ValueError("Unexpected arena start or endpoint topology")
    if { (int(spec["x"]), int(spec["y"])) for spec in maze.map_specs } != {(x, 0) for x in range(count + 1)}:
        raise ValueError("Arena layout is no longer the expected horizontal path")
    initial = resolve_map(maze, 0, 0, exact_only=True)
    expected_start = 44901 if schedule.dungeon_id == 320 else 44911
    if initial != expected_start:
        raise ValueError("Arena initial map does not match its normal entry route")
    for encounter in schedule.rounds:
        actors = load_monsters(encounter.map_id, dungeon_basic_lv=basis_level, dungeon_id=schedule.dungeon_id, difficulty=0)
        matches = sum(int(actor.get("code") or actor.get("script_id") or 0) == encounter.monster_id for actor in actors)
        if matches != 1:
            raise ValueError(f"Arena round {encounter.map_id} lacks one exact configured actor")
    return initial


def apply_day_map(session, room, next_x, next_y):
    binding = getattr(session, "imperial_arena_room_binding", None)
    if binding is None:
        return room
    plan = binding.schedule
    if (
        plan.dungeon_id not in MODES or room.get("dungeon_id") != plan.dungeon_id
        or getattr(session, "selected_dungeon_id", None) != plan.dungeon_id
        or getattr(session, "selected_channel_id", None) != binding.channel_id
        or getattr(session, "selected_character_id", None) != binding.character_id
        or getattr(session, "dungeon_run_started_monotonic", None) != binding.run_started
    ):
        return room
    x = getattr(session, "dungeon_cell_x", None)
    y = getattr(session, "dungeon_cell_y", None)
    if type(x) is not int or y != 0 or next_y != 0 or not 0 <= x < len(plan.rounds) or next_x != x + 1:
        raise ValueError("arena_daily_round_step")
    previous = binding.start_map_id if x == 0 else plan.rounds[x - 1].map_id
    if getattr(session, "dungeon_map_index", None) != previous or not room.get("map_index"):
        raise ValueError("arena_daily_previous_map")
    if not getattr(session, "dungeon_finish_loading", False):
        raise ValueError("arena_daily_pending_loading")
    if x:
        target_id = plan.rounds[x - 1].monster_id
        actors = getattr(session, "dungeon_room_mons", ())
        defeated = any(
            int(actor.get("code") or actor.get("script_id") or 0) == target_id and bool(actor.get("killed"))
            for actor in actors
        )
        if not defeated:
            raise ValueError("arena_daily_previous_boss_alive")
        if any(actor.get("is_blocking", True) and not actor.get("killed") for actor in actors):
            raise ValueError("arena_daily_previous_room_not_cleared")
        cursor = getattr(session, "imperial_arena_settlement_cursor", None)
        if cursor is not None and len(cursor.confirmed_rooms) != x:
            raise ArenaRoundUncommitted("arena_daily_previous_round_uncommitted")
    encounter = plan.rounds[next_x - 1]
    return {**room, "map_index": encounter.map_id, "map_source": "imperial_arena_daily_plan"}
