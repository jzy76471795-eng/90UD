"""Native availability response for the published PvP channel."""
from struct import pack

from channel.channel_info import (
    DUEL_CHANNEL_ID,
    _env_int_set,
    game_port_for_channel_id,
    unique_channel_ports_enabled,
)

OPCODE = 0x00C3
UNAVAILABLE = bytes((0, 0x15))


def handle(server, body, *, session):
    if not getattr(session, "account_id", None):
        return [], "PVP_CHANNEL_INFO ignored before session authentication"

    pinned = _env_int_set("USDOF_CHANNELINFO_PINNED_IDS") or set()
    listen_ports = server.listen_ports
    available = (
        unique_channel_ports_enabled()
        and DUEL_CHANNEL_ID in pinned
        and game_port_for_channel_id(DUEL_CHANNEL_ID) in listen_ports
    )
    if body or not available:
        return [server._codec_response(1, OPCODE, UNAVAILABLE)], "PVP_CHANNEL_INFO unavailable"

    # US handler 01609de0 reads u32, u8 and three u32 per entry.
    # The paired CN fixture uses 0 for the reserved header and (0,1)
    # for each advertised endpoint. Keep the current endpoint in the reply.
    channel_ids = [DUEL_CHANNEL_ID]
    current = getattr(session, "selected_channel_id", None)
    if type(current) is int and current in pinned and current != DUEL_CHANNEL_ID:
        if game_port_for_channel_id(current) in listen_ports:
            channel_ids.insert(0, current)
    payload = pack("<BIB", 1, 0, len(channel_ids)) + b"".join(
        pack("<III", channel_id, 0, 1) for channel_id in channel_ids
    )
    return [server._codec_response(1, OPCODE, payload)], "PVP_CHANNEL_INFO published"
