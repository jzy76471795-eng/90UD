"""Project the verified PvP gate without changing the character's saved town."""
from channel.channel_info import DUEL_CHANNEL_ID
from game.town_cera_rooms import TownCeraRoom, get_cera_room_for_town

DUEL_TOWN_ID = 10


def is_duel_landing_session(session):
    return getattr(session, "selected_channel_id", None) == DUEL_CHANNEL_ID


def resolve_duel_spawn() -> TownCeraRoom:
    room = get_cera_room_for_town(DUEL_TOWN_ID)
    if (
        room.town_id != DUEL_TOWN_ID
        or room.area_id != 0
        or room.file_name.lower() != "fair_pvp.twn"
        or room.map_path.replace("\\", "/").lower() != "fair_pvp/gate_hendon.map"
        or room.source != "pvf-gate"
    ):
        raise ValueError("duel channel requires a verified PvP town gate")
    return room
