"""Town entry and weekly rotation for the Day of Dungeon activity."""

from datetime import datetime, timedelta, timezone

from game.town_cera_rooms import get_cera_room_for_town

TOWN_ID = 107
AREA_ID = 0
WORLDMAP_ID = 114
UNLOCK_QUEST = 8618
MINIMUM_LEVEL = 50
DUNGEON_IDS = frozenset(range(4906, 4911))
# The native worldmap reads these unregistered flags from the clear-quest
# snapshot. They are projected for the selector and never stored as quests.
SELECTOR_QUEST_IDS = {dungeon_id: 14402 + dungeon_id - 4906 for dungeon_id in sorted(DUNGEON_IDS)}
BEIJING = timezone(timedelta(hours=8))
DAY_CHANGE = timedelta(hours=6)

# Weekdays use datetime.weekday(): Monday is 0.
OPEN_BY_WEEKDAY = (
    (4906,),
    (4910,),
    (4908,),
    (4907,),
    (4909,),
    (4906, 4908, 4910),
    (4907, 4909),
)


def open_dungeon_ids(now: datetime | None = None) -> tuple[int, ...]:
    local_time = datetime.now(BEIJING) if now is None else now.astimezone(BEIJING)
    return OPEN_BY_WEEKDAY[(local_time - DAY_CHANGE).weekday()]


def selector_quest_snapshot(finished_quest_ids, visible_dungeon_ids) -> bytes:
    from game.quest.quest_common import build_clear_quest_list_0164

    flags = SELECTOR_QUEST_IDS
    finished = set(finished_quest_ids).difference(flags.values())
    finished.update(flags[dungeon_id] for dungeon_id in visible_dungeon_ids)
    return build_clear_quest_list_0164(finished, minimum_size=max(flags.values()) + 1)


def is_activity_area(town_id: int | None, area_id: int | None) -> bool:
    return (town_id, area_id) == (TOWN_ID, AREA_ID)


def unlock_denial(repo, character_id: int) -> str:
    level_job = repo.get_character_level_job(character_id)
    if not level_job or level_job[0] < MINIMUM_LEVEL:
        return "level"
    if not repo.is_quest_finished(character_id, UNLOCK_QUEST):
        return "quest"
    return ""


def town_denial(repo, character_id: int, session, target_area: int) -> str:
    if target_area != AREA_ID or getattr(session, "in_dungeon_run", False):
        return "area"
    source_town = getattr(session, "cur_town_id", None)
    source_area = getattr(session, "cur_area_id", None)
    if source_town != TOWN_ID:
        if source_town is None:
            return "source"
        room = get_cera_room_for_town(source_town)
        if room.source != "pvf-gate" or source_area != room.area_id:
            return "source"
    return unlock_denial(repo, character_id)


def entry_denial(dungeon_id: int, repo, character_id: int, session) -> str:
    if not getattr(session, "in_dungeon_select", False) or not is_activity_area(
        getattr(session, "pre_select_town_id", None), getattr(session, "pre_select_area_id", None)
    ):
        return "gate"
    if getattr(session, "in_dungeon_run", False):
        return "already_running"
    if dungeon_id not in open_dungeon_ids():
        return "closed"
    return unlock_denial(repo, character_id)
