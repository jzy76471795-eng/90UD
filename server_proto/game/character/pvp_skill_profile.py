"""Role-owned skill profiles for native 90US duel channels."""
from contextlib import contextmanager
from contextvars import ContextVar
from copy import copy
from functools import lru_cache, wraps
import re


DUEL_INTRO_FIRST_QUEST_ID = 2670
DUEL_INTRO_QUEST_IDS = range(DUEL_INTRO_FIRST_QUEST_ID, 2675)


_connection = ContextVar("pvp_skill_connection", default=None)
_TABLES = {
    "character_skills": "character_pvp_skills",
    "character_skill_commands": "character_pvp_skill_commands",
    "character_dark_knight_combo_skill_pages": "character_pvp_dark_knight_combo_skill_pages",
    "character_skill_points": "character_pvp_skill_points",
}


@lru_cache(maxsize=1)
def _channel_modes():
    from channel.channel_info import extract_server_channels_from_channel_service_text
    from pvf.pvf_runtime import read_text

    rows = extract_server_channels_from_channel_service_text(read_text("etc/channel_info.etc"))
    return {row.channel_id: row.kind in (4, 5) and row.name.endswith("Arena") for row in rows}


@lru_cache(maxsize=1)
def duel_channels():
    from pvf.pvf_runtime import read_text

    result = {channel for channel, is_duel in _channel_modes().items() if is_duel}
    # Cain's own duel selector has separate channel numbers from the normal list.
    data = read_text("etc/(r)pvpchannellist.etc").split("[PVP CHANNEL INFO]", 1)[1]
    tokens = re.findall(r"\x60[^\x60]*\x60|[^\s]+", data)
    count = int(tokens[1])
    if tokens[0] != "1" or len(tokens) < 2 + count * 11:
        raise ValueError("invalid Cain duel-channel catalog")
    for index in range(count):
        offset = 2 + index * 11
        if not tokens[offset].startswith(chr(96)) or not tokens[offset + 10].startswith(chr(96)):
            raise ValueError("invalid duel-channel row")
        result.add(int(tokens[offset + 1]))
    return frozenset(result)


def is_duel_channel(channel):
    if channel is None:
        return False
    declared = _channel_modes().get(channel)
    return declared if declared is not None else channel in duel_channels()


def duel_roster_quest_finished_ids(repo, characters):
    """Return native PvP entry flags for owned rows when ch51 is published."""
    from channel.channel_info import DUEL_CHANNEL_ID, _env_int_set, unique_channel_ports_enabled

    connection = _connection.get()
    if connection is None or not getattr(connection[0], "login_session_id", None):
        return None
    if (not unique_channel_ports_enabled()
            or DUEL_CHANNEL_ID not in (_env_int_set("USDOF_CHANNELINFO_PINNED_IDS") or ())):
        return None
    # The native destination LOGIN can auto-select from the previous channel's
    # cached roster before the destination S0/0002 arrives. Seed it at login on
    # both sides of the transition from the same persisted quest completion.
    return frozenset(
        character.character_id
        for character in characters
        if repo.is_quest_finished(character.character_id, DUEL_INTRO_FIRST_QUEST_ID)
    )


@contextmanager
def skill_connection(session):
    token = _connection.set([session, None, None])
    try:
        yield
    finally:
        _connection.reset(token)


def connection_repository(repo):
    state = _connection.get()
    if state is None:
        return repo
    session, previous, view = state
    channel = getattr(session, "selected_channel_id", None)
    cid = getattr(session, "selected_character_id", None)
    if not cid or channel is None:
        return repo
    key = (repo.db_path, getattr(repo, "mysql_backend", None), session.account_id, cid, channel)
    if previous != key:
        view = prepare_profile(repo, session.account_id, cid) if is_duel_channel(channel) else repo
        state[1:] = [key, view]
    return view


def prepare_profile(repo, account_id, character_id):
    """Clone both ordinary pages once, under the same write lock as the ownership check."""
    from game.chain_loader import load_chain

    view = copy(repo)
    view.skill_owner_id = int(character_id)
    view.is_pvp_skill_profile = True
    view.skill_rows = _TABLES["character_skills"]
    view.skill_commands = _TABLES["character_skill_commands"]
    view.skill_combos = _TABLES["character_dark_knight_combo_skill_pages"]
    cid = view.skill_owner_id
    with repo.inventory_transaction_scope() as conn:
        role = conn.execute("SELECT job,grow_type,level FROM characters WHERE character_id=? AND account_id=? AND delete_flag=0",
                            (cid, account_id)).fetchone()
        if role is None:
            raise ValueError("duel skill owner unavailable")
        if getattr(conn, "dialect", None) != "mysql":
            conn.execute("CREATE TABLE IF NOT EXISTS character_pvp_skill_profiles (character_id INTEGER PRIMARY KEY REFERENCES characters(character_id) ON DELETE CASCADE, job INTEGER NOT NULL)")
            for source, target in [*_TABLES.items(), ("character_skill_points", "character_pvp_skill_points_second")]:
                if conn.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", (target,)).fetchone():
                    continue
                definition = conn.execute("SELECT sql FROM sqlite_master WHERE type='table' AND name=?", (source,)).fetchone()[0]
                conn.execute(definition.replace(source, target, 1))
        previous = conn.execute("SELECT job FROM character_pvp_skill_profiles WHERE character_id=?", (cid,)).fetchone()
        if previous is None or previous[0] != role["job"]:
            for source, target in _TABLES.items():
                conn.execute(f"DELETE FROM {target} WHERE character_id=?", (cid,))
                conn.execute(f"INSERT INTO {target} SELECT * FROM {source} WHERE character_id=?", (cid,))
            conn.execute("DELETE FROM character_pvp_skill_points_second WHERE character_id=?", (cid,))
            load_chain("helper-character_skills.py").resolve_skills_for_character(view, cid, role["job"],
                    grow_type=role["grow_type"], level=role["level"])
            points = load_chain("helper-skill_points.py")
            points.ensure_skill_points_ledger(view, character_id=cid, job=role["job"], level=role["level"])
            if not conn.execute("SELECT 1 FROM character_pvp_skills WHERE character_id=? AND page_index=1 LIMIT 1", (cid,)).fetchone():
                conn.execute("""INSERT INTO character_pvp_skills(character_id,page_index,page_header,slot,skill_id,level,extra_values)
                    SELECT character_id,1,page_header,slot,skill_id,level,extra_values FROM character_pvp_skills
                    WHERE character_id=? AND page_index=0""", (cid,))
                conn.execute("INSERT INTO character_pvp_skill_points_second SELECT * FROM character_pvp_skill_points WHERE character_id=?", (cid,))
            if previous is None:
                conn.execute("INSERT INTO character_pvp_skill_profiles VALUES(?,?)", (cid, role["job"]))
            else:
                conn.execute("UPDATE character_pvp_skill_profiles SET job=? WHERE character_id=?", (role["job"], cid))
    return view


def atomic_skill_change(function):
    """A failed skill batch restores all learned levels and balances."""
    class Rejected(Exception):
        pass

    @wraps(function)
    def run(repo, *args, **kwargs):
        if repo is None:
            return function(repo, *args, **kwargs)
        try:
            with repo.inventory_transaction_scope():
                result = function(repo, *args, **kwargs)
                if result.success and not repo.is_pvp_skill_profile:
                    from game.character.skill_styles import select
                    select(repo, int(kwargs["character_id"]), int(result.skill_tree))
                if not result.success:
                    raise Rejected()
        except Rejected:
            return result
        return result
    return run


def build_profile_skillinfo(repo, cid, job, level, skills, *, reload_first=False, second_skills=None, **fields):
    from game.chain_loader import load_chain
    from game.character.payloads import build_skillinfo_from_pvf

    if getattr(repo, "is_pvp_skill_profile", False) is True:
        helper = load_chain("helper-character_skills.py")
        points = load_chain("helper-skill_points.py").resolve_skill_point_protocol_state(
            level=level, character_id=cid, job=job, repo=repo)
        if reload_first:
            skills = helper.rows_to_initial_skills(repo.load_character_skills(cid, page=0, expected_job=job))
        if second_skills is None:
            second_skills = helper.rows_to_initial_skills(repo.load_character_skills(cid, page=1, expected_job=job))
        fields = dict(page0_sp=points.page0_sp, page1_sp=points.page1_sp,
                      page0_tp=points.page0_tp, page1_tp=points.page1_tp,
                      page1_skills=second_skills)
    elif repo is not None and cid:
        from game.character.skill_styles import second_skills as read_second
        helper = load_chain("helper-character_skills.py")
        points = load_chain("helper-skill_points.py").resolve_skill_point_protocol_state(
            level=level, character_id=cid, job=job, repo=repo, strict=True)
        if reload_first:
            skills = helper.rows_to_initial_skills(repo.load_character_skills(cid, page=0, expected_job=job))
        if not repo.skill_page_state(cid)[0]:
            second_skills = ()
        elif second_skills is None:
            second_skills = read_second(repo, cid, job)
        fields = dict(page0_sp=points.page0_sp, page1_sp=points.page1_sp,
                      page0_tp=points.page0_tp, page1_tp=points.page1_tp,
                      page1_skills=second_skills)
    return build_skillinfo_from_pvf(skills, **fields)
