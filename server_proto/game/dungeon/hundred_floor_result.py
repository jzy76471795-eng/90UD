"""Server-owned hundred-floor clears. These scenes never wait for the card UI."""
from dataclasses import dataclass
import re
import struct
from uuid import uuid4

from game.chain_loader import load_chain
from game.character.character_db import is_virtual_inventory_grant
from game.character.item_metadata import resolve_item_metadata
from game.mail_store import ITEM_ID_BASE, MailStore
from pvf import pvf_runtime

_progress = load_chain("helper-hundred_floor_tower_progress.py")
_RESULTS = {"despair": 0x015C, "grief": 0x04F1}
_SQLITE_SCHEMA = """CREATE TABLE IF NOT EXISTS hundred_floor_tower_settlements (
    character_id BIGINT NOT NULL,
    run_id CHAR(32) NOT NULL,
    account_id BIGINT NOT NULL,
    dungeon_id INT NOT NULL,
    floor_no INT NOT NULL,
    elapsed_ms BIGINT NOT NULL,
    item_id BIGINT NOT NULL,
    item_count BIGINT NOT NULL,
    gold BIGINT NOT NULL,
    mail_id BIGINT NOT NULL,
    settled_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (character_id, run_id)
)"""


@dataclass(frozen=True)
class Challenge:
    run_id: str
    character_id: int
    account_id: int
    generation: int
    dungeon_id: int
    kind: str
    floor: int


def begin(session, cid, dungeon_id):
    kind = _progress.tower_kind_for_dungeon(dungeon_id)
    session.hundred_floor_challenge = (
        Challenge(uuid4().hex, int(cid), int(session.account_id), session.dungeon_run_generation,
                  dungeon_id, kind, _progress.floor_for_dungeon(kind, dungeon_id))
        if kind else None
    )


def is_tower(session):
    return bool(getattr(session, "hundred_floor_challenge", None)
                or _progress.tower_kind_for_dungeon(int(getattr(session, "selected_dungeon_id", 0) or 0))
                or _progress.tower_kind_for_dungeon(int(getattr(session, "cur_dungeon_id", 0) or 0)))


def grief_reward():
    # Only the unconditional grant is specified. Do not infer special floors
    # or a probability divisor from [reward item drop rate].
    text = pvf_runtime.read_text("etc/towerofgrief.etc")
    match = re.search(r"(?im)^\[each layer reward coin item index\]\s+(\d+)\s+(\d+)\s*$", text)
    if not match or min(map(int, match.groups())) <= 0:
        raise ValueError("missing Grief per-floor reward")
    return tuple(map(int, match.groups()))


def result_body(elapsed_ms, floor, item, amount):
    if not 1 <= floor <= 100 or bool(item) != bool(amount):
        raise ValueError("invalid tower result")
    # Gold refreshes through the wallet. It is not a fake item in the reward UI.
    return (struct.pack("<IHB", elapsed_ms, floor, int(bool(item)))
            + (struct.pack("<II", item, amount) if item else b""))


def _mail(repo, conn, run, gold, item, amount):
    title = "悲叹之塔" if run.kind == "grief" else "绝望之塔"
    mid = MailStore(repo.db_path, mysql_backend=repo.mysql_backend).send_mail(
        {"characterId": run.character_id, "title": title, "gold": gold,
         "body": f"第{run.floor}层通关奖励，请在背包有空间时领取。"}, conn)
    if not 0 < mid < ITEM_ID_BASE:
        raise ValueError("invalid tower mail id")
    if item:
        part = conn.execute(
            "INSERT INTO gmkit_mail_items(mail_id,position,item_id,quantity,item_name) VALUES(?,0,?,?,?)",
            (mid, item, amount, resolve_item_metadata(item).name),
        ).lastrowid
        if not 0 < part < ITEM_ID_BASE:
            raise ValueError("invalid tower attachment id")
    return mid


def deliver(repo, conn, run, gold, item, amount):
    """Persist an entire reward or its overflow letter in this same transaction."""
    updates = []
    pending_gold = pending_item = 0
    if gold:
        ok, reason, total = repo.grant_wallet_gold(run.character_id, gold)
        if ok:
            payloads = load_chain("helper-dungeon_payloads.py")
            updates.append((0, 0, payloads.clamp_wallet_gold_for_client(total)))
        elif reason == "wallet_gold_overflow":
            pending_gold = gold
        else:
            raise ValueError("tower wallet grant failed")
    if item:
        ok, note, slot = repo.grant_inventory_item(
            run.character_id, item, amount, require_full_capacity=True)
        if not ok:
            if note != "container_full":
                raise ValueError("tower inventory grant failed")
            pending_item = item
        elif slot >= 0:
            cards = load_chain("opcode0047-select_card.py")
            updates.append(cards._main_inventory_update_entry(repo, run.character_id, slot, item, amount))
        elif not is_virtual_inventory_grant(note):
            raise ValueError("tower item grant missing slot")
    mail = (_mail(repo, conn, run, pending_gold, pending_item, amount)
            if pending_gold or pending_item else 0)
    return updates, mail


def settle(server, session, phase, process):
    run = getattr(session, "hundred_floor_challenge", None)
    if (not run or phase not in (1, 2) or session.dungeon_run_generation != run.generation
            or session.selected_character_id != run.character_id or server.account_id != run.account_id
            or session.account_id != run.account_id or session.selected_dungeon_id != run.dungeon_id
            or session.cur_dungeon_id != run.dungeon_id):
        return [], "C1/002E reject=tower_run_or_phase"
    repo = server._repo()
    # The common EXP and quest code also refreshes session caches. Revert
    # those projections if a later step aborts the shared transaction.
    snapshots = {k: getattr(session, k, None) for k in (
        "dungeon_run_play_time_ms", "dungeon_run_best_time_ms", "character_level",
        "character_exp", "character_expertise_exp", "client_exp_primed",
        "active_quest_pairs", "active_quest_ids", "finished_quest_ids", "quest_hydrated",
    )}
    try:
        with repo.inventory_transaction_scope() as conn:
            if getattr(conn, "dialect", None) != "mysql":
                conn.execute(_SQLITE_SCHEMA)
            if repo.get_account_id_for_character(run.character_id) != run.account_id:
                raise ValueError("tower owner changed")
            row = conn.execute(
                "SELECT dungeon_id, floor_no, elapsed_ms, item_id, item_count, account_id "
                "FROM hundred_floor_tower_settlements WHERE character_id=? AND run_id=?",
                (run.character_id, run.run_id),
            ).fetchone()
            if row:
                if (row[0], row[1], row[5]) != (run.dungeon_id, run.floor, run.account_id):
                    raise ValueError("tower receipt mismatch")
                result = result_body(row[2], row[1], row[3], row[4])
                packets, note = [], "C1/002E tower_receipt=replay"
            elif phase == 1:
                packets, note, elapsed, item, amount, gold, mail = process(run, conn)
                result = result_body(elapsed, run.floor, item, amount)
                conn.execute(
                    "INSERT INTO hundred_floor_tower_settlements "
                    "(character_id,run_id,account_id,dungeon_id,floor_no,elapsed_ms,item_id,item_count,gold,mail_id)"
                    " VALUES (?,?,?,?,?,?,?,?,?,?)",
                    (run.character_id, run.run_id, run.account_id, run.dungeon_id, run.floor,
                     elapsed, item, amount, gold, mail))
            else:
                raise ValueError("tower receipt missing")
            packet = server._codec_response(0, _RESULTS[run.kind], result)
    except Exception as exc:
        for name, value in snapshots.items():
            setattr(session, name, value)
        server.log(f"[Tower] settlement rolled back dungeon={run.dungeon_id} error={type(exc).__name__}")
        return [], "C1/002E tower_settlement_failed=" + type(exc).__name__
    session.dungeon_clear_phase = 2
    session.dungeon_card_reward_plan = None
    session.dungeon_card_layout_sent = False
    session.dungeon_free_card_gold = 0
    session.dungeon_card_flipped = True
    session.dungeon_room_mons = []
    load_chain("flow-card_reward_auto_flip.py").cancel_card_reward_auto_flip(session)
    return packets + [packet], note + f"; tower_result={_RESULTS[run.kind]:04X} floor={run.floor}"
