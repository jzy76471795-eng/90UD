"""Ordinary skill page switching. C1/0104 carries the page being left."""
from game.character import skill_styles
from game.character.pvp_skill_profile import is_duel_channel

OP = 0x0104


def handle(server, body, *, session):
    def finish(packet, reason):
        log = getattr(server, "log", None)
        note = "C1/0104 CHANGE_ANOTHER_SKILL_TREE " + reason
        if callable(log):
            log("[SkillPage] " + note)
        return [packet], note

    def fail(reason, code=1):
        return finish(server._codec_response(1, OP, bytes((0, code))), "reject=" + reason)

    if not body or body[0] not in (0, 1):
        return fail("invalid_page")
    source = int(body[0])  # Bytes after the page are transport padding/trailer.
    target = 1 - source
    cid = getattr(session, 'selected_character_id', None)
    aid = getattr(session, 'account_id', None)
    if not cid or not aid or aid != server.account_id:
        return fail("no_character")
    if (not getattr(session, 'enter_seria_settled', False)
            or getattr(session, 'in_dungeon_run', False)
            or getattr(session, 'in_dungeon_select', False)
            or getattr(session, 'another_arad_active', False)):
        return fail("not_in_town", 0x13)
    repo = server._repo()
    if repo.is_pvp_skill_profile or is_duel_channel(getattr(session, "selected_channel_id", None)):
        return fail("duel_channel", 0x13)
    try:
        with repo.inventory_transaction_scope() as conn:
            mysql = getattr(conn, "dialect", None) == "mysql"
            lock = " FOR UPDATE" if mysql else ""
            owner = conn.execute(
                "SELECT account_id FROM characters WHERE character_id=? AND delete_flag=0" + lock,
                (cid,)).fetchone()
            if owner is None or int(owner[0]) != aid:
                return fail("owner")
            row = conn.execute(
                "SELECT unlocked,active_page FROM character_skill_styles WHERE character_id=?" + lock,
                (cid,)).fetchone()
            if row is None:
                # Keep the same grandfathering rule as the login and purchase paths.
                if not skill_styles.state(repo, cid)[0]:
                    return fail("locked")
                conn.execute("INSERT INTO character_skill_styles(character_id,unlocked,active_page,origin) "
                             "VALUES(?,1,0,'legacy')", (cid,))
                current = 0
            else:
                if not row[0]:
                    return fail("locked")
                current = int(row[1])
            if current not in (0, 1):
                return fail("invalid_saved_page")
            if target == 1:
                skill_styles.ensure_second(repo, cid)
                if not repo.count_character_skills(cid, page=1):
                    raise ValueError("second_page_missing")
            # A repeated request still carries the old source byte. Acknowledge
            # the destination again without toggling the saved page a second time.
            if current == source:
                result = conn.execute("UPDATE character_skill_styles SET active_page=? "
                                      "WHERE character_id=? AND unlocked=1 AND active_page=?",
                                      (target, cid, source))
                if result.rowcount != 1:
                    raise RuntimeError("page_state_changed")
            ack = server._codec_response(1, OP, bytes((1, target)))
    except Exception as error:
        return fail("transaction_" + type(error).__name__)
    session.ordinary_skill_point_snapshot = None
    return finish(ack, "source=%d page=%d replay=%d" % (source, target, current == target))
