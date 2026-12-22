"""Refresh an online character when the selected collection box expires."""
from time import time

from game.chain_loader import load_chain
from game.character.collectbox_buff import CollectionBoxes, FeatureError, load_catalog
from game.character.collectbox_buff_panel import enabled


def pump(server, session, client):
    cid = getattr(session, 'selected_character_id', None)
    aid = int(getattr(session, 'account_id', 0) or 0)
    in_dungeon = bool(getattr(session, 'in_dungeon_run', False))
    if (type(cid) is not int or cid <= 0 or aid <= 0 or not enabled()
            or not (in_dungeon or getattr(session, 'enter_seria_settled', False))):
        return
    identity = (cid, aid, getattr(session, 'chat_selection_generation', 0))
    watch = getattr(session, 'collectbox_expiry_watch', None)
    now = int(time())
    if watch is None or watch[0] != identity:
        try:
            deadline = CollectionBoxes(server._repo(), load_catalog()).selected_bonus_deadline(cid, aid)
        except FeatureError:
            deadline = 0
        session.collectbox_expiry_watch = (identity, deadline if deadline > now else 0)
        session.collectbox_expiry_retry_at = 0
        return
    deadline = watch[1]
    if not deadline or now < deadline or now < getattr(session, 'collectbox_expiry_retry_at', 0):
        return
    if not in_dungeon and getattr(session, 'in_dungeon_select', False):
        return
    if in_dungeon:
        if not getattr(session, 'dungeon_finish_loading', False):
            return
        actor = server._repo().get_character_level_job(cid)
        if actor is None:
            return
        refresh = load_chain('helper-dungeon_levelup_userinfo1.py')
        packets, _ = refresh.pack_dungeon_levelup_userinfo1_refresh(
            server, session=session, character_id=cid, expected_level=actor[0])
    else:
        refresh = load_chain('helper-enter_seria_equip_refresh.py')
        tagged, _ = refresh.build_post_settle_equip_refresh_packets(
            server, character_id=cid, account_id=aid, reason='collectbox', session=session)
        packets = [packet for packet, _ in tagged]
    if not packets:
        session.collectbox_expiry_retry_at = now + 2
        return
    for packet in packets:
        client.sendall(packet)
    session.collectbox_expiry_watch = (identity, 0)
    server.log('[CollectBox] online expiry refreshed cid=%d deadline=%d' % (cid, deadline))
