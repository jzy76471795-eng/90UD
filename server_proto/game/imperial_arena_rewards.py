"""Account-day credit for confirmed arena rounds and native system mail."""

from collections import defaultdict
from collections.abc import Mapping
from dataclasses import dataclass
from datetime import datetime
from types import MappingProxyType
import re
import secrets

from game.dungeon.imperial_arena_day import ArenaDay, choose, config_sections, service_day
from game.mail_store import ITEM_ID_BASE, MailStore

NORMAL = 320
HARD = 336


class ArenaRewardDenied(ValueError):
    """The confirmed settlement differs from its admission or day schedule."""


@dataclass(frozen=True)
class ConfirmedArenaSettlement:
    # These fields are assembled by the server-owned battle run, never a request decoder.
    account_id: int
    recipient_id: int
    roster: tuple[int, int]
    run_id: str
    schedule: ArenaDay
    cleared_rounds: int
    closing: bool = False
    elapsed_ms: int | None = None


@dataclass(frozen=True)
class ArenaRewardDelivery:
    mail_id: int
    reward_key: int
    items: tuple[tuple[int, int], ...]


@dataclass(frozen=True)
class ArenaRewardRules:
    fingerprint: str
    sections: Mapping[str, tuple[int | float, ...]]
    normal_rewards: tuple[tuple[tuple[int, int, int], ...], ...]
    special_rewards: tuple[tuple[tuple[int, int, int], ...], ...]
    hard_totals: tuple[Mapping[int, int], ...]
    item_names: Mapping[int, str]


@dataclass(frozen=True)
class ArenaWeeklyChallenge:
    target_ms: int
    item_id: int
    item_name: str


def weekly_challenge(sections, reader, stackable_path):
    """Read the target and the single weekly reward from the active PVF."""
    target = sections["tag tournament hard mode time attack standard rank"]
    reward = sections["tag tournament hard mode time attack reward"]
    if (len(target) != 2 or len(reward) != 4
            or any(type(value) is not int or value <= 0 for value in (*target, *reward))
            or target[1] > 0x7FFFFFFF or reward[0] > 0xFFFFFFFF):
        raise ArenaRewardDenied("arena_weekly_bad_config")
    item_id = reward[0]
    path = stackable_path(item_id)
    if not path or not path.casefold().startswith("stackable/"):
        raise ArenaRewardDenied("arena_weekly_not_stackable")
    text = reader.read_text(path)
    name = re.search(r"(?m)^\[name\]\s*`([^\x60\r\n]+)`", text)
    from game.character.damage_font_index import parse_damage_font_rule
    if (not name or not re.search(r"(?m)^\[attach type\]\s*`\[account\]`", text)
            or parse_damage_font_rule(item_id, text, source_path=path) is None):
        raise ArenaRewardDenied("arena_weekly_not_account_bound_font")
    return ArenaWeeklyChallenge(target[1], item_id, name[1])


def _reward_rows(sections, label, width):
    values = sections[label]
    if not values or len(values) % width or any(type(value) is not int for value in values):
        raise ArenaRewardDenied("arena_reward_table_shape")
    for pos in range(0, len(values), width):
        index, item_id, count, *weight = values[pos:pos + width]
        if not (0 <= index <= 255 and 0 < item_id <= 0xFFFFFFFF and 0 < count <= 0xFFFF):
            raise ArenaRewardDenied("arena_reward_row_range")
        if weight and not 0 < weight[0] <= 100:
            raise ArenaRewardDenied("arena_reward_weight_range")
        yield index, item_id, count, weight


def _weighted_groups(sections, label):
    groups = defaultdict(list)
    for index, item_id, count, weight in _reward_rows(sections, label, 4):
        groups[index].append((item_id, count, weight[0]))
    if any(sum(roll for _, _, roll in group) != 100 for group in groups.values()):
        raise ArenaRewardDenied("arena_reward_weight_total")
    return tuple(tuple(group) for group in groups.values())


def _cumulative_stages(sections, stage_count):
    stages = [dict() for _ in range(stage_count)]
    for index, item_id, count, _ in _reward_rows(sections, "tag tournament hard reward", 3):
        if index >= len(stages) or item_id in stages[index]:
            raise ArenaRewardDenied("arena_reward_duplicate_or_unknown_stage")
        stages[index][item_id] = count
    previous = {}
    for stage in stages:
        if not stage or any(stage.get(item, 0) < count for item, count in previous.items()):
            raise ArenaRewardDenied("arena_reward_stage_total_decreased")
        previous = stage
    return tuple(MappingProxyType(stage) for stage in stages)


def load_reward_rules(reader, stackable_path):
    """Build immutable reward tables from the same PVF fingerprint as ArenaDay.

    stackable_path is the server's PVF item lookup, returning a full PVF path.
    Only account-bound stackables verified against the selected PVF are accepted.
    """
    sections, fingerprint = config_sections(reader)
    if (sections["tag tournament dungeon list"], sections["daily default reward count"],
            sections["daily default extra reward count"]) != ([NORMAL, HARD], [1], [0]):
        raise ArenaRewardDenied("arena_reward_day_rules_changed")
    normal = _weighted_groups(sections, "tag tournament reward")
    special = _weighted_groups(sections, "tag tournament special reward")
    counts = tuple(len(choose(sections, label, 0, fingerprint)) for label in ("normal", "special", "hard"))
    if counts != (4, 1, 7):
        raise ArenaRewardDenied("arena_reward_round_counts")
    hard = _cumulative_stages(sections, counts[2])
    items = {item for groups in (normal, special) for group in groups for item, _, _ in group}
    items.update(item for stage in hard for item in stage)
    item_names = {}
    for item in items:
        path = stackable_path(item)
        if not path or not path.casefold().startswith("stackable/"):
            raise ArenaRewardDenied("arena_reward_item_not_stackable")
        text = reader.read_text(path)
        name = re.search(r"(?m)^\[name\]\s*`([^\x60\r\n]+)`", text)
        if (not name or "[stackable type]" not in text
                or not re.search(r"(?m)^\[attach type\]\s*`\[account\]`", text)):
            raise ArenaRewardDenied("arena_reward_item_not_account_bound")
        item_names[item] = name.group(1)
    return ArenaRewardRules(
        fingerprint, MappingProxyType({key: tuple(values) for key, values in sections.items()}),
        normal, special, hard, MappingProxyType(item_names),
    )


def _validate_event(event, rules, now):
    if type(event) is not ConfirmedArenaSettlement or not isinstance(event.schedule, ArenaDay):
        raise ArenaRewardDenied("arena_reward_requires_confirmed_event")
    plan = event.schedule
    if type(event.run_id) is not str or len(event.run_id) != 32:
        raise ArenaRewardDenied("arena_reward_requires_run_id")
    if (type(event.account_id) is not int or event.account_id <= 0
            or type(event.recipient_id) is not int or event.recipient_id <= 0
            or type(event.roster) is not tuple or len(event.roster) != 2
            or any(type(cid) is not int or cid <= 0 for cid in event.roster)
            or event.roster[0] == event.roster[1] or event.recipient_id not in event.roster):
        raise ArenaRewardDenied("arena_reward_bad_recipient")
    if plan.fingerprint != rules.fingerprint or plan.dungeon_id not in (NORMAL, HARD):
        raise ArenaRewardDenied("arena_reward_plan_changed")
    if (type(event.cleared_rounds) is not int or not 0 < event.cleared_rounds <= len(plan.rounds)
            or type(event.closing) is not bool):
        raise ArenaRewardDenied("arena_reward_progress_unconfirmed")
    if event.elapsed_ms is not None and (
        plan.dungeon_id != HARD or event.cleared_rounds != len(plan.rounds)
        or type(event.elapsed_ms) is not int or not 0 < event.elapsed_ms <= 0x7FFFFFFF
    ):
        raise ArenaRewardDenied("arena_weekly_timing_not_authoritative")
    today = service_day(now)
    if plan.day != today and not (event.closing and plan.day == today - 1):
        raise ArenaRewardDenied("arena_reward_day_expired")
    pools = (("normal", False), ("special", True)) if plan.dungeon_id == NORMAL else (("hard", False),)
    expected = tuple((map_id, mob_id, optional) for label, optional in pools
                     for map_id, mob_id in choose(rules.sections, label, plan.day, rules.fingerprint))
    actual = tuple((scene.map_id, scene.monster_id, scene.optional) for scene in plan.rounds)
    if actual != expected:
        raise ArenaRewardDenied("arena_reward_not_daily_schedule")


def _check_admission(conn, event):
    plan = event.schedule
    paid = conn.execute(
        "SELECT service_day,dungeon_id,configuration_sha256 FROM imperial_arena_paid_days "
        "WHERE account_id=? ORDER BY service_day DESC LIMIT 1", (event.account_id,),
    ).fetchone()
    if paid is None or tuple(paid) != (plan.day, plan.dungeon_id, plan.fingerprint):
        raise ArenaRewardDenied("arena_reward_admission_replaced_or_missing")
    roster = conn.execute(
        "SELECT first_character_id,second_character_id FROM imperial_arena_rosters WHERE account_id=?",
        (event.account_id,),
    ).fetchone()
    if roster is None or tuple(roster) != event.roster:
        raise ArenaRewardDenied("arena_reward_roster_changed")
    active = conn.execute(
        "SELECT service_day,dungeon_id,run_id,recipient_character_id,first_character_id,second_character_id "
        "FROM imperial_arena_active_runs WHERE account_id=?", (event.account_id,),
    ).fetchone()
    expected = (plan.day, plan.dungeon_id, event.run_id, event.recipient_id, *event.roster)
    if active is None or tuple(active) != expected:
        raise ArenaRewardDenied("arena_reward_active_run_replaced")
    count = conn.execute(
        "SELECT COUNT(*) FROM characters WHERE account_id=? AND delete_flag=0 AND character_id IN (?,?)",
        (event.account_id, *event.roster),
    ).fetchone()[0]
    if count != 2:
        raise ArenaRewardDenied("arena_reward_character_not_owned")


def _normal_items(groups):
    items = {}
    for group in groups:
        roll = secrets.randbelow(100)
        for item_id, count, weight in group:
            if roll < weight:
                items[item_id] = items.get(item_id, 0) + count
                break
            roll -= weight
    return tuple(items.items())


def _reward_mail(store, conn, recipient, title, body, items, item_names):
    mail_id = store.send_mail({"characterId": recipient, "title": title, "body": body}, conn)
    if mail_id >= ITEM_ID_BASE:
        raise ArenaRewardDenied("arena_reward_mail_id_overflow")
    for position, (item_id, quantity) in enumerate(items):
        row = conn.execute(
            "INSERT INTO gmkit_mail_items(mail_id,position,item_id,quantity,item_name) VALUES(?,?,?,?,?)",
            (mail_id, position, item_id, quantity, item_names[item_id]),
        )
        if row.lastrowid >= ITEM_ID_BASE:
            raise ArenaRewardDenied("arena_reward_attachment_id_overflow")
    return mail_id


def _deliver(store, conn, event, rules, reward_key, title, body, items):
    plan = event.schedule
    scope = (event.account_id, plan.day, plan.dungeon_id)
    mail_id = _reward_mail(store, conn, event.recipient_id, title, body, items, rules.item_names)
    conn.execute(
        "INSERT INTO imperial_arena_reward_receipts VALUES (?,?,?,?,?,?)",
        (*scope, reward_key, event.recipient_id, mail_id),
    )
    return ArenaRewardDelivery(mail_id, reward_key, items)


def week_start(now):
    """Beijing Thursday 06:00, expressed as a UTC Unix timestamp."""
    return service_day(now) // 7 * (7 * 86400) - 7200


def _weekly_best(conn, account, week):
    if getattr(conn, "dialect", None) != "mysql" and conn.execute(
        "SELECT 1 FROM sqlite_master WHERE type='table' AND name='imperial_arena_weekly_best'"
    ).fetchone() is None:
        return None
    row = conn.execute(
        "SELECT elapsed_ms FROM imperial_arena_weekly_best WHERE account_id=? AND week_start=?",
        (account, week),
    ).fetchone()
    return row[0] if row is not None else None


def _weekly_claimed(conn, account, week):
    if getattr(conn, "dialect", None) != "mysql" and conn.execute(
        "SELECT 1 FROM sqlite_master WHERE type='table' AND name='imperial_arena_weekly_claims'"
    ).fetchone() is None:
        return False
    return conn.execute(
        "SELECT 1 FROM imperial_arena_weekly_claims WHERE account_id=? AND week_start=?",
        (account, week),
    ).fetchone() is not None


def weekly_status(repo, account, now):
    week = week_start(now)
    with repo.open() as conn:
        if not conn.in_transaction:
            conn.execute("BEGIN")
        return _weekly_best(conn, account, week), _weekly_claimed(conn, account, week)


def weekly_best(repo, account, now):
    return weekly_status(repo, account, now)[0]


def claim_weekly_reward(store, challenge, account, recipient, *, now):
    """Create the weekly mail and its account-level receipt in one transaction."""
    week = week_start(now)
    with store.transaction() as conn:
        if conn.execute(
            "SELECT 1 FROM characters WHERE character_id=? AND account_id=? AND delete_flag=0",
            (recipient, account),
        ).fetchone() is None:
            raise ArenaRewardDenied("arena_weekly_wrong_recipient")
        if _weekly_claimed(conn, account, week):
            return None
        best = _weekly_best(conn, account, week)
        if best is None or best > challenge.target_ms:
            raise ArenaRewardDenied("arena_weekly_time_not_met")
        if getattr(conn, "dialect", None) != "mysql":
            conn.execute(
                """CREATE TABLE IF NOT EXISTS imperial_arena_weekly_claims (
                    account_id INTEGER NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
                    week_start INTEGER NOT NULL,
                    recipient_character_id INTEGER NOT NULL,
                    mail_id INTEGER UNIQUE REFERENCES gmkit_mails(id) ON DELETE SET NULL,
                    PRIMARY KEY (account_id, week_start)
                ) WITHOUT ROWID"""
            )
        mail_id = _reward_mail(
            store, conn, recipient, "帝国竞技场每周挑战奖励",
            f"您已在规定时间内通关本周困难模式。请查收{challenge.item_name}。",
            ((challenge.item_id, 1),), {challenge.item_id: challenge.item_name},
        )
        conn.execute("INSERT INTO imperial_arena_weekly_claims VALUES (?,?,?,?)", (account, week, recipient, mail_id))
        return mail_id


def _record_weekly_best(conn, event, now):
    if getattr(conn, "dialect", None) == "mysql":
        conn.execute(
            "INSERT INTO imperial_arena_weekly_best (account_id,week_start,elapsed_ms) VALUES (?,?,?) AS achieved "
            "ON DUPLICATE KEY UPDATE elapsed_ms=LEAST(imperial_arena_weekly_best.elapsed_ms,achieved.elapsed_ms)",
            (event.account_id, week_start(now), event.elapsed_ms),
        )
        return
    conn.execute(
        """CREATE TABLE IF NOT EXISTS imperial_arena_weekly_best (
            account_id INTEGER NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
            week_start INTEGER NOT NULL,
            elapsed_ms INTEGER NOT NULL CHECK (elapsed_ms BETWEEN 1 AND 2147483647),
            PRIMARY KEY (account_id, week_start)
        ) WITHOUT ROWID"""
    )
    conn.execute(
        "INSERT INTO imperial_arena_weekly_best VALUES (?,?,?) "
        "ON CONFLICT(account_id,week_start) DO UPDATE SET elapsed_ms=excluded.elapsed_ms "
        "WHERE excluded.elapsed_ms < imperial_arena_weekly_best.elapsed_ms",
        (event.account_id, week_start(now), event.elapsed_ms),
    )


def settle_arena_rewards(store: MailStore, rules: ArenaRewardRules,
                         event: ConfirmedArenaSettlement, *, now: datetime):
    """Credit an authoritative run's confirmed prefix and commit native mail atomically.

    The run owner must confirm the combat phase and cleared prefix. The write
    transaction verifies its admission receipt again before crediting anything.
    """
    _validate_event(event, rules, now)
    scope = (event.account_id, event.schedule.day, event.schedule.dungeon_id)
    with store.transaction() as conn:
        _check_admission(conn, event)
        if event.cleared_rounds == len(event.schedule.rounds):
            from game.quest.adventure_season1 import record_arena_victory
            record_arena_victory(conn, event.account_id, event.run_id, now.timestamp())
        if event.elapsed_ms is not None:
            _record_weekly_best(conn, event, now)
        if getattr(conn, "dialect", None) != "mysql":
            conn.execute(
                """CREATE TABLE IF NOT EXISTS imperial_arena_reward_receipts (
                    account_id INTEGER NOT NULL,
                    service_day INTEGER NOT NULL,
                    dungeon_id INTEGER NOT NULL CHECK (dungeon_id IN (320, 336)),
                    reward_key INTEGER NOT NULL CHECK (reward_key > 0),
                    recipient_character_id INTEGER NOT NULL,
                    mail_id INTEGER UNIQUE REFERENCES gmkit_mails(id) ON DELETE SET NULL,
                    PRIMARY KEY (account_id, service_day, dungeon_id, reward_key),
                    FOREIGN KEY (account_id, service_day) REFERENCES imperial_arena_paid_days(account_id, service_day)
                      ON DELETE CASCADE
                ) WITHOUT ROWID"""
            )
        previous = {row[0] for row in conn.execute(
            "SELECT reward_key FROM imperial_arena_reward_receipts WHERE account_id=? AND service_day=? AND dungeon_id=?",
            scope,
        )}
        if event.schedule.dungeon_id == HARD:
            old_stage, new_stage = max(previous, default=0), event.cleared_rounds
            if new_stage <= old_stage:
                return ()
            prior = rules.hard_totals[old_stage - 1] if old_stage else {}
            current = rules.hard_totals[new_stage - 1]
            items = tuple((item, amount - prior.get(item, 0)) for item, amount in current.items()
                          if amount > prior.get(item, 0))
            if not items:
                # A future validated table may include a zero-delta stage. Its
                # progress still commits even though no empty mail is created.
                conn.execute("INSERT INTO imperial_arena_reward_receipts VALUES (?,?,?,?,?,NULL)",
                             (*scope, new_stage, event.recipient_id))
                return ()
            title = f"帝国竞技场困难模式第{new_stage}回合奖励"
            return (_deliver(store, conn, event, rules, new_stage, title, "困难模式通关奖励，请查收附件。", items),)

        deliveries = []
        for index, encounter in enumerate(event.schedule.rounds[:event.cleared_rounds], 1):
            if encounter.monster_id in previous:
                continue
            groups = rules.special_rewards if encounter.optional else rules.normal_rewards
            title = "帝国竞技场竞技之王奖励" if encounter.optional else f"帝国竞技场第{index}回合奖励"
            deliveries.append(_deliver(
                store, conn, event, rules, encounter.monster_id, title,
                "帝国竞技场通关奖励，请查收附件。", _normal_items(groups),
            ))
        return tuple(deliveries)
