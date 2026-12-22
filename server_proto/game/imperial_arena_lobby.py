"""90US arena lobby operations rendered through the existing Game system notices."""

from datetime import datetime, timezone
import re
import sqlite3

from game.chain_loader import load_chain
from game.dungeon.imperial_arena_day import build_schedule, config_sections
from game.imperial_arena_admission import (
    AdmissionDenied, ENTRY_FEE_GOLD, reserve_ticket, save_roster, service_day_id,
)
from game.imperial_arena_channel import TOWN_ID, is_arena_channel
from game.imperial_arena_rewards import ArenaRewardDenied, claim_weekly_reward, weekly_challenge, weekly_status
from game.normal_party import current as current_party
from game.quest.quest_common import env_bool


MINIMUM_LEVEL = 90
MODES = {"normal": (320, "普通"), "hard": (336, "困难")}
MODE_NAMES = {dungeon: name for dungeon, name in MODES.values()}
HELP = "竞技场指令  arena 今日状态  /  arena roster 角色列表  /  arena team 编号 登记  /  arena buy normal 或 hard 购券  /  arena weekly 领取困难周奖"
NAME_FIELD = re.compile(r"(?im)^\[name\]\s*`([^`\r\n]+)`")
ERRORS = {
    "arena_roster_not_registered": "请先查看角色列表并登记两名角色。",
    "arena_requires_two_distinct_characters": "必须登记当前角色和另一名角色。",
    "arena_roster_contains_ineligible_character": "两名角色必须属于当前账号，且均达到 90 级。",
    "arena_daily_mode_locked": "今天已报名另一难度。请选择已报名的难度。",
    "arena_wallet_gold_insufficient": "金币不足 150,000，购券未完成。",
    "arena_wallet_unavailable": "金币暂不可用，购券未完成。",
    "arena_daily_configuration_changed": "今日排程已变更，当前无法使用挑战券。",
    "arena_service_day_went_back": "服务日期暂不可用，请稍后重试。",
}


def enabled():
    return all(env_bool(flag, False) for flag in (
        "USDOF_IMPERIAL_ARENA_LOBBY",
        "USDOF_IMPERIAL_ARENA_ADMISSION",
        "USDOF_IMPERIAL_ARENA_DAILY_PLAN",
        "USDOF_GAME_DUNGEON_ENTER_HANDLE",
        "USDOF_GAME_DUNGEON_ENTER_GRANT",
    ))


def in_lobby(session):
    return (
        is_arena_channel(session) and getattr(session, "cur_town_id", None) == TOWN_ID
        and getattr(session, "cur_area_id", None) in (0, 1)
        and not getattr(session, "in_dungeon_run", False)
        and not getattr(session, "in_dungeon_select", False)
    )


def _current_rows(repo, account, day):
    with repo.open() as conn:
        if getattr(conn, "dialect", None) != "mysql":
            if not conn.in_transaction:
                conn.execute("BEGIN")
            available = conn.execute(
                "SELECT 1 FROM sqlite_master WHERE type='table' AND name='imperial_arena_rosters'"
            ).fetchone()
            if available is None:
                return None, None
        roster = conn.execute(
            "SELECT first_character_id,second_character_id FROM imperial_arena_rosters WHERE account_id=?",
            (account,),
        ).fetchone()
        paid = conn.execute(
            "SELECT dungeon_id,configuration_sha256 FROM imperial_arena_paid_days "
            "WHERE account_id=? AND service_day=?",
            (account, day),
        ).fetchone()
        return roster, paid


def _encounters(reader, schedule):
    paths = load_chain("helper-dungeon_map_monsters.py").resolve_monster_script_path
    for index, row in enumerate(schedule.rounds, 1):
        path = paths(row.monster_id)
        match = NAME_FIELD.search(reader.read_text(path)) if path else None
        name = match[1] if match else f"编号 {row.monster_id}"
        detail = "可选场" if row.optional else f"弱点 {row.weakness}"
        yield f"{index}. {name}（{detail}）"


def _status(repo, account, character, now, args):
    from pvf.pvf_runtime import get_or_open_shared_reader

    reader = get_or_open_shared_reader()
    roster, paid = _current_rows(repo, account, service_day_id(now))
    if args and args[0] not in MODES:
        return (HELP,)
    selected = roster is not None and character in roster
    roster_text = f"已登记（{roster[0]} / {roster[1]}）" if selected else "当前角色尚未加入登记队伍"
    sections, fingerprint = config_sections(reader)
    if paid is None:
        ticket_text = f"未报名，挑战券 {ENTRY_FEE_GOLD:,} 金币"
    elif paid[1] == fingerprint:
        ticket_text = f"已报名{MODE_NAMES[paid[0]]}，今日可重复入场"
    else:
        ticket_text = "已购券，排程发生变更"
    lines = [f"帝国竞技场  {roster_text}。{ticket_text}。"]
    for mode in (args or tuple(MODES)):
        dungeon, label = MODES[mode]
        plan = build_schedule(reader, now, dungeon)
        weakness = f"  共同弱点 {plan.common_weakness}" if plan.common_weakness else ""
        lines.append(f"今日{label}劲敌{weakness}")
        lines.extend(_encounters(reader, plan))
    target = sections.get("tag tournament hard mode time attack standard rank", ())
    if len(target) == 2 and type(target[1]) is int and target[1] > 0:
        minutes, seconds = divmod(target[1] // 1000, 60)
        best, claimed = weekly_status(repo, account, now)
        best_text = "暂无成绩" if best is None else f"最快 {best / 1000:.3f} 秒"
        if claimed:
            reward_text = "本周已领奖"
        elif best is not None and best <= target[1]:
            reward_text = "可输入 arena weekly 领取"
        else:
            reward_text = "尚未达到周奖条件"
        lines.append(f"本周困难目标 {minutes}分{seconds:02d}秒。{best_text}。{reward_text}。")
    return (*lines, HELP)


def _claim_weekly(server, account, character, now):
    from game.character.item_metadata import resolve_item_metadata
    from game.native_mailbox import store_for
    from pvf.pvf_runtime import get_or_open_shared_reader

    reader = get_or_open_shared_reader()
    sections, _ = config_sections(reader)
    challenge = weekly_challenge(sections, reader, lambda iid: resolve_item_metadata(iid).source_path)
    try:
        mail_id = claim_weekly_reward(store_for(server), challenge, account, character, now=now)
    except ArenaRewardDenied as exc:
        if str(exc) != "arena_weekly_time_not_met":
            raise
        return ("本周尚未在规定时间内通关困难模式。",)
    if mail_id is None:
        return ("本账号本周已领取困难挑战奖励。",)
    return (f"{challenge.item_name}已发送至当前角色的邮箱。",)


def _roster_choices(repo, account, character):
    with repo.open() as conn:
        eligible = conn.execute(
            "SELECT character_id, name, level FROM characters "
            "WHERE account_id=? AND delete_flag=0 AND level>=? ORDER BY character_id",
            (account, MINIMUM_LEVEL),
        ).fetchall()
    if not eligible:
        return ("本账号暂无符合条件的 90 级角色。",)
    return ("本账号可登记角色。输入 arena team 编号 选择一名同伴。", *(
        f"{cid}  {name}  Lv.{level}" + ("（当前角色）" if cid == character else "")
        for cid, name, level in eligible
    ))


def _buy(server, repo, session, account, character, mode):
    from pvf.pvf_runtime import get_or_open_shared_reader

    if current_party(server, session) is not None:
        return ("请先退出普通队伍，再报名竞技场。",), None
    dungeon, label = MODES[mode]
    reader = get_or_open_shared_reader()
    sections, _ = config_sections(reader)
    if sections["tag tournament enter gold"] != [ENTRY_FEE_GOLD]:
        raise ValueError("arena_fee_differs_from_verified_configuration")
    now = datetime.now(timezone.utc)
    plan = build_schedule(reader, now, dungeon)
    charged, balance = reserve_ticket(
        repo, account, character, dungeon, minimum_level=MINIMUM_LEVEL,
        configuration_sha256=plan.fingerprint, now=now,
    )
    if not charged:
        return (f"今天已报名{label}，可重复入场。",), None
    return (f"已支付 {charged:,} 金币，报名{label}成功。可从蓝门后的选图入口进入。",), balance


def dispatch(server, session, account, character, message):
    """Return private notice strings and an optional wallet update."""
    words = message.lower().split()
    if not words or words[0] != b"arena" or not enabled() or not in_lobby(session):
        return None
    if account != getattr(session, "account_id", None) or character != getattr(session, "selected_character_id", None):
        return None
    try:
        args = [part.decode("ascii") for part in words[1:]]
    except UnicodeDecodeError:
        return (HELP,), None
    repo = server._repo()
    try:
        if not args or len(args) == 1 and args[0] in MODES:
            return _status(repo, account, character, datetime.now(timezone.utc), args), None
        if args == ["roster"]:
            return _roster_choices(repo, account, character), None
        if args == ["weekly"]:
            return _claim_weekly(server, account, character, datetime.now(timezone.utc)), None
        if len(args) == 2 and args[0] == "team" and re.fullmatch(r"[1-9][0-9]{0,17}", args[1]):
            companion = int(args[1])
            save_roster(repo, account, character, (character, companion), minimum_level=MINIMUM_LEVEL)
            return ("双角色登记成功。输入 arena buy normal 或 arena buy hard 购买今天的挑战券。",), None
        if len(args) == 2 and args[0] == "buy" and args[1] in MODES:
            return _buy(server, repo, session, account, character, args[1])
    except AdmissionDenied as exc:
        return (ERRORS.get(str(exc), "当前角色无法完成竞技场操作。"),), None
    except (sqlite3.Error, KeyError, OSError, ValueError) as exc:
        server.log(f"[ArenaLobby] operation unavailable: {type(exc).__name__}")
        return ("竞技场信息暂不可用，请稍后重试。",), None
    return (HELP,), None
