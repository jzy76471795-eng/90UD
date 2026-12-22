"""Raid-only game receipt checks for the optional peer transport upgrade."""
from time import time
from game.party_probe_policy import _selected


def stable_raid_room(stack, server, actors, source, locks, committed, *, combat=False):
    service = server.raid_service
    runs = server.raid_squad_runs
    hooks = server.raid_transport_hooks
    bridge = hooks.bridge
    # Keep transport -> bridge order. Optional probes never wait for a lock.
    if combat and not locks(stack, hooks._lock):
        return None
    if not locks(stack, service._lock, service.native_lobby._lock,
                 runs.parties._lock, runs._lock, bridge._lock):
        return None
    ready = committed(runs, actors, combat=combat)
    if ready is None:
        return None
    run, stamp = ready
    party = run.party
    entry, directory = party.entry, service.ordinary_party
    domain = entry.domain
    if (source != ('raid', *directory.key(party)) or not locks(stack, domain._lock) or domain.single or party.group <= 0
            or directory._parties.get((id(entry), party.group)) is not party
            or service.raids.get(domain.raid_key) is not entry
            or len(party.members) != len(actors)):
        return None
    battle = domain.battle
    # Allow time for the advisory to expire before the battle's hard deadline.
    now = time()
    if battle.status != 'active' or not battle.enter_after <= now < battle.deadline - 2:
        return None
    room = run.cycle.room
    ticket = bridge._records[id(actors[0].selection[0].session)].binding.ticket
    group = bridge._groups[ticket.run_id]
    if (ticket.phase != battle.phase or ticket.instance_id != battle.instance_id
            or ticket.dungeon_id != run.dungeon_id or domain._tickets.get(ticket.run_id) is not ticket
            or ticket.run_id not in domain._accepted_runs or ticket.run_id in domain._retired_runs
            or (domain.progression.epoch if domain.progression is not None else 1) != ticket.attempt
            or not group.accepted or group.cleared or group.withdrawn or group.raid is not domain
            or group.ticket is not ticket or len(group.records) != len(actors)
            or len(ticket.participants) != len(actors)):
        return None
    if combat:
        from game.party_media_policy import _combat_world
        active = hooks._group(bridge._records[id(actors[0].selection[0].session)].binding)
        if (not active.accepted or active.raid is not domain or active.ticket is not ticket
                or len(active.sessions) != len(actors) or active.world is None
                or not locks(stack, active.world._lock)):
            return None
        shared = _combat_world(run, active.world, ticket)
        if shared is None:
            return None
        keys = {id(a.selection[0].session) for a in actors}
        if (any(k in q for k in keys for q in (hooks._scopes, hooks._hatchery_warps, hooks._rejected_entries))
                or any(k in keys for k, _ in hooks._pending)
                or any(k in keys for k, _ in hooks._shared_deaths)):
            return None
        lives = []
    cycles = []
    for a in actors:
        s = a.selection[0].session
        k = id(s)
        owner = _selected(service, entry, a)
        if owner is None:
            return None
        epoch = owner.epoch
        member = domain._admitted[a.actor]
        if (member is not domain.member(a.actor) or member.account_id != str(a.account)
                or not any(m is member for m in ticket.participants)
                or k in directory._paused or k in runs.expired_returns.pending
                or k in runs._entry_replays or k in runs._party_updates
                or (k, epoch) in service._lobby_pending or owner in service.native_party._pending
                or owner in service.native_party._clears
                or any(i.sender.session is s or i.recipient.session is s
                       for i in service.squad_invites.pending.values())):
            return None
        participant = next(p for p in run.participants if p.session is s)
        if (participant.identity.generation is not epoch or not any(
                seat.session is s and seat.epoch is epoch and seat.slot == participant.slot
                and seat.character_id == a.actor and seat.account_id == a.account
                and seat.eligibility_group == member.group for seat in party.members)):
            return None
        rec = bridge._records[k]
        binding = rec.binding
        if (rec.session is not s or rec.raid is not domain or rec.retired or rec.clear_gate is not None
                or rec.clear_gate_sent or rec.settlement_prepared or rec.settlement_guarded
                or rec.settlement_sent or rec.settlement_result is not None or rec.proof is not None
                or rec.entry_sent != {(0, 0x1c), (0, 0x1d)} or not rec.loading_requested
                or rec.loading_sent != {(1, 0x25), (0, 0x1e)} or rec.loading_cycle <= 0
                or rec.loading_room is not s.dungeon_room_states[room] or room not in rec.sent_rooms
                or room not in rec.entered_rooms
                or binding.run_generation != s.dungeon_run_generation or binding.owner.generation is not epoch
                or binding.owner != participant.identity or binding.ticket is not ticket
                or group.records.get(a.actor) is not rec):
            return None
        if combat:
            life = hooks._lives[binding.capability]
            if (active.sessions[k][0] is not s or active.sessions[k][1] is not binding
                    or life.pending_event is not None or life.death_sent):
                return None
            lives.append(life.sequence)
        for row in s.dungeon_room_mons:
            key = room, id(row)
            if combat and row.get('killed', False) is False:
                if key in rec.deaths or key in rec.actor_journal:
                    return None
                continue
            death = rec.deaths[key]
            if (rec.actor_journal[key][0] is not row or death.actor_identity != id(row)
                    or death.room_key != room or death.run_id != ticket.run_id
                    or death.run_generation != binding.run_generation):
                return None
        cycles.append((id(epoch), rec.loading_cycle, getattr(s, 'dungeon_life_event', None)))
    if len({c[1] for c in cycles}) != 1:
        return None
    scene = (stamp, id(entry), party.generation, ticket.run_id, ticket.phase, tuple(cycles))
    if combat:
        return 'wss', (scene, shared, tuple(lives))
    return 'room', scene
