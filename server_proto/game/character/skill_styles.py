"""Ordinary skill-style ownership. No row means a character predating this feature."""
from __future__ import annotations

from game.chain_loader import load_chain

COMMODITY = 100494
VOUCHER = 821


def state(repo, cid):
    if getattr(repo, "is_pvp_skill_profile", False) is True:
        return True, 0
    with repo.open() as conn:
        row = conn.execute(
            "SELECT unlocked, active_page FROM character_skill_styles WHERE character_id=?",
            (int(cid),),
        ).fetchone()
    if row is None:
        return True, 0
    return bool(row[0]), 1 if row[0] and row[1] == 1 else 0


def permitted(repo, cid, page):
    return page == 0 or (page == 1 and repo.skill_page_state(cid)[0])


def select(repo, cid, page):
    if repo.is_pvp_skill_profile:
        return
    with repo.inventory_transaction_scope() as conn:
        if not permitted(repo, cid, page):
            raise ValueError("skill_style_locked")
        insert = "INSERT IGNORE" if getattr(conn, "dialect", None) == "mysql" else "INSERT OR IGNORE"
        conn.execute(
            f"{insert} INTO character_skill_styles(character_id,unlocked,active_page,origin) "
            "VALUES(?,1,0,'legacy')", (cid,))
        conn.execute("UPDATE character_skill_styles SET active_page=? WHERE character_id=?", (page,cid))


def ensure_second(repo, cid):
    """Seed only a vacant second tree with free class skills. Never mirror spent SP."""
    if repo.is_pvp_skill_profile or not repo.skill_page_state(cid)[0]:
        return
    if repo.count_character_skills(cid, page=1):
        return
    with repo.open() as conn:
        row = conn.execute("SELECT job,grow_type,level FROM characters WHERE character_id=? AND delete_flag=0",
                           (int(cid),)).fetchone()
    if row is None:
        raise ValueError("skill_style_missing_role")
    skills, _ = load_chain("helper-skill_init.py").build_skill_init_snapshot(
        int(row[0]), int(row[1]), level=int(row[2]))
    if not skills:
        raise ValueError("skill_style_missing_defaults")
    repo.seed_character_skills_if_empty(cid, skills, page=1, expected_job=int(row[0]))


def checkout(repo, aid, cid, cost):
    """The character+commodity is the order key. A replay has no new rebate or grant."""
    with repo.inventory_transaction_scope() as conn:
        lock = " FOR UPDATE" if getattr(conn, "dialect", None) == "mysql" else ""
        owner = conn.execute("SELECT a.cera FROM accounts a JOIN characters c ON c.account_id=a.account_id "
                             "WHERE a.account_id=? AND c.character_id=? AND c.delete_flag=0" + lock,
                             (aid, cid)).fetchone()
        if owner is None:
            return False, "character_account_mismatch", {}
        purchase = conn.execute(
            "SELECT unlocked,origin FROM character_skill_styles WHERE character_id=?" + lock,
            (cid,)).fetchone()
        before = int(owner[0])
        replay = bool(purchase and purchase[0] and purchase[1] == "purchase")
        if purchase is None or (purchase[0] and not replay):
            return False, "skill_style_purchase_limit", {}
        detail = dict(skill_style=True, replay=replay, item_id=VOUCHER, purchase_limit=1,
                      purchase_count_after=1, cera_before=before, cera_after=before)
        if replay:
            return True, "skill_style_replay", detail
        if before < cost:
            return False, "cera_insufficient", {}
        changed = conn.execute(
            "UPDATE character_skill_styles SET unlocked=1,origin='purchase',paid_cera=?,"
            "purchased_at=CURRENT_TIMESTAMP WHERE character_id=? AND unlocked=0", (cost, cid))
        if changed.rowcount != 1:
            raise RuntimeError("skill style activation conflict")
        detail["mileage_change"] = repo._settle_cerashop_cera_and_mileage_tx(conn, aid, cost, 0)
        detail["cera_after"] = before - cost
        ensure_second(repo, cid)
        return True, "skill_style_activated", detail

def rebuild_needed(repo, cid):
    with repo.open() as conn:
        row = conn.execute("SELECT ledger_ready FROM character_skill_styles WHERE character_id=?", (cid,)).fetchone()
        return not (row and row[0])


def mark_rebuilt(repo, cid):
    with repo.open() as conn:
        insert = "INSERT IGNORE" if getattr(conn, "dialect", None) == "mysql" else "INSERT OR IGNORE"
        conn.execute(f"{insert} INTO character_skill_styles(character_id,unlocked,origin,ledger_ready) "
                     "VALUES(?,1,'legacy',1)", (cid,))
        conn.execute("UPDATE character_skill_styles SET ledger_ready=1 WHERE character_id=?", (cid,))


def second_skills(repo, cid, job):
    if not repo.skill_page_state(cid)[0]:
        return ()
    ensure_second(repo, cid)
    rows = repo.load_character_skills(cid, page=1, expected_job=job)
    return load_chain("helper-character_skills.py").rows_to_initial_skills(rows)


def refresh_packets(server, repo, session, cid):
    from game.character.pvp_skill_profile import build_profile_skillinfo
    session.ordinary_skill_point_snapshot = None
    record = next(r for r in repo.list_by_account(int(session.account_id), maintain_inventory=False)
                  if int(r.character_id) == cid)
    skills, _ = load_chain("helper-character_skills.py").resolve_skills_for_character(
        repo, cid, record.job, grow_type=record.grow_type, level=record.level)
    body = build_profile_skillinfo(repo, cid, record.job, record.level, skills)
    packets, _ = load_chain("helper-userinfo_equipment.py").build_userinfo0_appearance_packets(
        server, character_id=cid, repo=repo, session=session, record=record)
    return [server._codec_response(0, 0x0013, body), *packets]
