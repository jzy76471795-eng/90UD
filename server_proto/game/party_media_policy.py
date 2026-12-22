"""Transient, read-only media hints. Never grants a route or touches gameplay."""
from contextlib import ExitStack
from functools import partial


class _SceneChecks(ExitStack):
    """An in-flight decision. No entity data enters diagnostics."""
    reason = 'scene_receipt'


def _deny(checks, reason):
    if checks is not None:
        checks.reason = reason
    return None


def _locks(stack, *locks):
    for lock in locks:
        if not lock.acquire(False):
            if isinstance(stack, _SceneChecks):
                stack.reason = "lock_busy"
            return False
        stack.callback(lock.release)
    return True


def _committed(runs, actors, *, combat=False, checks=None, town_after_boss=False):
    """Native receipts. Boss receipts are limited to recovery, never transport batching."""
    by_connection = {a.selection[0]: a for a in actors}
    connections = set(by_connection)
    run = runs._current(actors[0].selection[0].session)
    if (run is None or not run.active or run.failure or run.departed or run.cancel_attempts
            or run.move_intent is not None or run.move_waiters or any(run.deaths.values())
            or len(run.participants) != len(actors) or len(connections) != len(actors)
            or run.ticket.dungeon_id != run.dungeon_id or run.ticket.participants != run.participants
            or not run.ticket.run_id or {m.selection[0] for m in run.participants} != connections):
        return _deny(checks, 'run_transition')
    cycle = run.cycle
    if (cycle.kind not in ('entry', 'move') or cycle.committed is not True or cycle.preparing
            or any(set(table) != connections for table in (cycle.prepared, cycle.staged,
                cycle.sent, cycle.loading_tails, cycle.loaded, cycle.projected, cycle.life_revisions, cycle.profiles))
            or any(alive != 1 for _, alive in cycle.member_life_reports.values())):
        return _deny(checks, 'cycle_receipt')
    receipts = []
    for member in run.participants:
        conn = member.selection[0]
        a = by_connection[conn]
        s = member.session
        returns = runs.parties.returns
        if (a.selection != member.selection or member.character_id != a.actor or member.account_id != a.account
                or runs._current(s) is not run or runs._jobs.get(conn)
                or any(id(s) in q for q in (returns.pending, returns.jobs, returns.waiting))
                or (s.account_id, s.selected_character_id, s.selected_channel_id) != (a.account, a.actor, a.channel)
                or s.enter_game_pending is not False or s.enter_seria_in_progress is not False
                or s.in_dungeon_run is not True or s.in_dungeon_select is not False
                or s.dungeon_select_active is not False or s.dungeon_finish_loading is not True
                or s.dungeon_death_pending is not False or s.dungeon_clear_phase != 0
                or s.dungeon_card_auto_flip_armed is not False or s.dungeon_run_play_time_ms is not None
                or s.linked_dungeon_retry_pending is not None or s.dungeon_boss_condition_gate_pending is not False
                or s.dungeon_run_generation <= 0 or run.generations[conn] != s.dungeon_run_generation
                or s.selected_dungeon_id != run.dungeon_id):
            return _deny(checks, 'member_state')
        room = (s.dungeon_maze_index, s.dungeon_cell_x, s.dungeon_cell_y, s.dungeon_map_index)
        boss = (s.dungeon_boss_x, s.dungeon_boss_y)
        if (room != cycle.room or any(type(n) is not int or n < 0 for n in room + boss)
                or room[3] <= 0):
            return _deny(checks, 'room_identity')
        if town_after_boss and room[1:3] != boss:
            return _deny(checks, 'boss_mismatch')
        if room[1:3] == boss and not town_after_boss:
            return _deny(checks, 'boss_guard')
        cached = s.dungeon_room_states[room]
        rows = s.dungeon_room_mons
        if (cached['key'] != room or cached['map_index'] != room[3] or cached['monsters'] is not rows
                or rows is None):
            return _deny(checks, 'room_cache')
        if not rows:
            return _deny(checks, 'no_monster_rows')
        if len(rows) > 256:
            return _deny(checks, 'room_cache')
        if combat:
            # A visit with a committed living blocker cannot authorize the
            # clear-room upgrade, even when every other receipt is present.
            if (not isinstance(s.dungeon_cleared_cells, (set, frozenset))
                    or room[1:3] in s.dungeon_cleared_cells
                    or not any(r.get('is_blocking') is True and r.get('wire_visible', True) is True
                               and r.get('killed', False) is False for r in rows)):
                return _deny(checks, 'combat_blocker')
        elif room[1:3] not in s.dungeon_cleared_cells:
            return _deny(checks, 'not_cleared')
        elif (any(r['killed'] is not True for r in rows)
                or not any(r.get('is_blocking', True) for r in rows)):
            return _deny(checks, 'clear_receipt')
        expected = {}
        for peer in run.participants:
            if peer is member:
                continue
            revision, alive = runs._member_life(run, cycle, peer)
            if alive == 0:
                return _deny(checks, 'life_pending')
            expected[peer.character_id] = revision
        if cycle.life_revisions[conn] != expected:
            return _deny(checks, 'life_revision')
        receipts.append((s.dungeon_run_generation, id(cached), len(rows),
                         tuple(sorted(cycle.life_revisions[conn].items()))))
    return run, (id(run.party), run.party.revision, run.ticket.run_id, id(cycle),
                 cycle.queued_at, cycle.room, tuple(receipts))


def _combat_world(run, world, ticket):
    """Read the original spawn bindings. actor_identity would commit a death."""
    if world.ticket is not ticket or world.dungeon_id != run.dungeon_id:
        return None
    common = None
    lives = []
    for m in run.participants:
        s = m.session
        if (world._entries[m.character_id][0] is not s
                or world._entries[m.character_id][1] != m.identity):
            return None
        revision, alive = getattr(s, 'dungeon_life_event', (0, 1))
        if type(revision) is not int or revision < 0 or alive != 1:
            return None
        lives.append(revision)
        rows, bindings = world._views[id(s), run.cycle.room]
        if rows[0] is not s.dungeon_room_mons:
            return None
        signature = []
        for row in rows[0]:
            actual, entity = bindings[id(row)]
            identity = entity.identity
            # load_map_monsters leaves killed absent on the first owner;
            # require the exact shared entity as an independent life proof.
            if (actual is not row or identity._world is not world or identity.room_key != run.cycle.room
                    or row.get('personal_quest_actor') or type(row.get('killed', False)) is not bool
                    or entity.dead is not row.get('killed', False)
                    or (row.get('code'), row.get('type'), row.get('seq'), row.get('wire_visible', True)) != (
                        identity.actor_code, identity.actor_type, identity.actor_sequence, identity.wire_visible)):
                return None
            signature.append((id(identity), entity.dead, row.get('is_blocking', True)))
        if common is not None and signature != common:
            return None
        common = signature
    return tuple(lives), tuple(common)


def _ordinary(stack, server, actors, source, *, combat=False, boss_checkpoint=False):
    p = server.normal_parties
    runs = p.runs
    if not _locks(stack, p._lock, runs._lock):
        return None
    sessions = tuple(a.selection[0].session for a in actors)
    party = p._parties[id(sessions[0])]
    if (source != ('ordinary', id(party)) or set(party.members.values()) != {a.selection for a in actors}
            or party.host_pending or party.peer_refresh_pending
            or any(p._parties.get(id(s)) is not party for s in sessions)
            or any(p.selectors.jobs.get(a.selection[0]) for a in actors)
            or any(inv.party is party for inv in p._invites.values())):
        return _deny(stack, 'party_transition')
    if all(s.in_dungeon_run is False for s in sessions):
        if (id(party) in p.selectors.rounds or any(runs._current(s) is not None for s in sessions)
                or any(runs._jobs.get(a.selection[0]) for a in actors)):
            return _deny(stack, 'town_transition')
        town = p.stable_town_stamp(actors)
        if town is not None:
            return 'town', (town, tuple(getattr(s, 'town_scene_generation', 0) for s in sessions))
        return _deny(stack, 'town_receipt')
    if combat and (id(party) in p.selectors.rounds
            or any(getattr(s, '_normal_party_selector', None) is not None for s in sessions)):
        return _deny(stack, 'selector_pending')
    ready = _committed(runs, actors, combat=combat, checks=stack, town_after_boss=boss_checkpoint)
    if ready is None:
        return None
    run, stamp = ready
    world = run.world
    stack.reason = "world_receipt"
    if run.party is not party or not _locks(stack, world._lock) or world.ticket is not run.ticket:
        return None
    if combat:
        if any(party.members[m.slot] != m.selection for m in run.participants):
            return _deny(stack, 'world_member')
        shared = _combat_world(run, world, run.ticket)
        return None if shared is None else ('wss', (stamp, shared))
    for m in run.participants:
        s = m.session
        if (party.members[m.slot] != m.selection or world._entries[m.character_id][0] is not s
                or world._entries[m.character_id][1] != m.identity):
            return _deny(stack, 'world_member')
        rows, bindings = world._views[id(s), run.cycle.room]
        if rows[0] is not s.dungeon_room_mons:
            return _deny(stack, 'world_rows')
        for row in rows[0]:
            actual, entity = bindings[id(row)]
            if actual is not row or entity.dead is not True or entity.identity.room_key != run.cycle.room:
                return _deny(stack, 'world_death')
    return 'room', stamp


def stable_scene(server, actors, source, *, allow_wss=False, denied=None):
    return _inspect_scene(server,actors,source,allow_wss=allow_wss,denied=denied)

def checkpoint_scene(server, actors, source):
    # Kept separate from transport permissions. Never export a boss batch hint.
    result=_inspect_scene(server,actors,source,allow_wss=True,boss_checkpoint=True)
    if result and result[0]=='wss':
        return 'checkpoint',result[1]

def _inspect_scene(server, actors, source, *, allow_wss=False, denied=None, boss_checkpoint=False):
    """Collect one fixed reason only after releasing all gameplay locks."""
    try:
        with _SceneChecks() as stack:
            if not 2 <= len(actors) <= 4:
                scene = _deny(stack, 'group_size')
            else:
                first = actors[0].selection[0].session
                combat = (allow_wss and first.in_dungeon_run is True
                          and (first.dungeon_cell_x, first.dungeon_cell_y) not in first.dungeon_cleared_cells)
                if source[0] == 'raid':
                    from game.raid.media_policy import stable_raid_room
                    stack.reason = 'raid_receipt'
                    scene = stable_raid_room(stack, server, actors, source, _locks,
                                             partial(_committed, checks=stack, town_after_boss=boss_checkpoint), combat=combat)
                else:
                    scene = _ordinary(stack, server, actors, source, combat=combat, boss_checkpoint=boss_checkpoint)
        if scene is not None:
            return scene
        reason = stack.reason
    except Exception:
        # A transitional snapshot must never suppress the signed route heartbeat.
        reason = 'incomplete_snapshot'
    if denied is not None:
        denied.append(reason)
    return None
