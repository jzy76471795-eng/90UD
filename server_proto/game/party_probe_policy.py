"""Read-only, optional budgeting. A hint never grants a route or proves a member."""
from contextlib import ExitStack

def _transitioning(s, hooks, key):
    # Called only while holding the transport lock. Pending room broadcasts,
    # deaths, or map handoffs invalidate a detached owner's stable stamp.
    return (getattr(s,'dungeon_death_pending',False)
            or getattr(s,'linked_dungeon_retry_pending',None) is not None
            or getattr(s,'_raid_start_wait',None) is not None
            or getattr(s,'_raid_native_approval_pending',None) is not None
            or key in hooks._scopes or key in hooks._hatchery_warps or key in hooks._rejected_entries
            or len(hooks._pending)>64 or len(hooks._shared_deaths)>64
            or any(k==key for k,_ in hooks._pending)
            or any(k==key for k,_ in hooks._shared_deaths))


def detached_room(service, entry, actor):
    """Only a fully loaded, single-owner raid room can sleep.

    Never invoke current(auto=False), _selection or _detached_solo_publication
    here. Those are game-pump operations. No database reads or blocking locks.
    """
    try:
        s=actor.selection[0].session
        if (getattr(s,'in_dungeon_run',False) is not True or s.in_dungeon_select is not False
                or s.dungeon_finish_loading is not True or s.dungeon_clear_phase!=0):
            return None
        key=id(s)
        hooks=service.server.raid_transport_hooks
        bridge=hooks.bridge
        domain=entry.domain
        with ExitStack() as guard:
            for lock in (service._lock,hooks._lock,bridge._lock,domain._lock,service.native_lobby._lock):
                if not lock.acquire(False):return None
                guard.callback(lock.release)
            if (service.current(actor.actor) is not entry or actor.actor in service._disconnected
                    or _transitioning(s,hooks,key)):return None
            epoch=s._raid_selected_epoch
            if epoch is None:return None
            frozen=service._raid_sessions[key]
            if (frozen[0] is not s or frozen[1] is not entry or frozen[2:4]!=(actor.actor,actor.account)
                    or frozen[4] is not epoch or s.selected_channel_id!=actor.channel
                    or s.selected_character_id!=actor.actor or s.account_id!=actor.account):
                return None
            member=domain._admitted[actor.actor]
            if (member is not domain.member(actor.actor) or member.account_id!=str(actor.account)
                    or domain.single):return None
            ordinary=service.ordinary_party
            pause=ordinary._paused[key]
            if (pause[0] is not s or pause[1] is not entry or pause[2:4]!=(actor.actor,actor.account)
                    or pause[4] is not epoch or pause[5]!=member.group):return None
            if any(seat.session is s for p in ordinary._parties.values() for seat in p.members):return None
            if any(i.sender.session is s or i.recipient.session is s
                   for i in service.squad_invites.pending.values()):return None
            native=service.native_party
            owner=service.native_lobby._by_session[key]
            if (owner.session is not s or owner.epoch is not epoch or owner.character_id!=actor.actor
                    or owner.account_id!=actor.account or owner.channel_id!=actor.channel
                    or service.native_lobby._actors.get((actor.channel,actor.actor)) is not owner
                    or (key,epoch) in service._lobby_pending
                    or any(owner in table for table in (native._pending,native._clears,native._sent))):return None
            rec=bridge._records[key]
            if (rec.session is not s or rec.raid is not domain or rec.retired or rec.clear_gate is not None
                    or rec.clear_gate_sent or rec.settlement_result is not None
                    or rec.settlement_prepared or rec.settlement_guarded or rec.settlement_sent
                    or rec.proof is not None or not rec.loading_requested
                    or rec.loading_sent!={(1,0x25),(0,0x1e)}):return None
            binding=rec.binding
            ticket=binding.ticket
            battle=domain.battle
            if (binding.run_generation!=s.dungeon_run_generation or binding.owner.character_id!=actor.actor
                    or binding.owner.generation is not epoch or binding.owner.account_id!=str(actor.account) or binding.owner.channel_id!=actor.channel
                    or ticket.dungeon_id!=s.selected_dungeon_id or len(ticket.participants)!=1
                    or ticket.participants[0] is not member or battle.status!='active'
                    or ticket.phase!=battle.phase or ticket.instance_id!=battle.instance_id
                    or domain._tickets.get(ticket.run_id) is not ticket
                    or ticket.run_id in domain._retired_runs or ticket.run_id not in domain._accepted_runs):return None
            if (domain.progression.epoch if domain.progression is not None else 1)!=ticket.attempt:return None
            group=bridge._groups[ticket.run_id]
            room=(s.dungeon_maze_index,s.dungeon_cell_x,s.dungeon_cell_y,s.dungeon_map_index)
            if (not group.accepted or group.cleared or group.withdrawn or group.raid is not domain
                    or group.ticket is not ticket or len(group.records)!=1
                    or group.records.get(actor.actor) is not rec or room not in rec.sent_rooms
                    or room not in rec.entered_rooms or rec.loading_cycle<=0
                    or rec.loading_room is not s.dungeon_room_states.get(room)
                    or rec.loading_room.get('key')!=room
                    or rec.loading_room.get('map_index')!=room[3]):return None
            return (actor.token,id(entry),id(epoch),ticket.run_id,binding.run_generation,
                    rec.loading_cycle,room)
    except (KeyError,IndexError,TypeError,ValueError,AttributeError,RuntimeError):
        return None


def _selected(service, entry, actor):
    session=actor.selection[0].session
    epoch=session._raid_selected_epoch
    frozen=service._raid_sessions[id(session)]
    owner=service.native_lobby._by_session[id(session)]
    if (epoch is None or frozen[0] is not session or frozen[1] is not entry
            or frozen[2:4]!=(actor.actor,actor.account) or frozen[4] is not epoch
            or session.selected_channel_id!=actor.channel
            or session.selected_character_id!=actor.actor or session.account_id!=actor.account
            or owner.session is not session or owner.epoch is not epoch
            or owner.account_id!=actor.account or owner.character_id!=actor.actor
            or owner.channel_id!=actor.channel
            or service.native_lobby._actors.get((actor.channel,actor.actor)) is not owner
            or service.current(actor.actor) is not entry):
        return None
    return owner


def raid_preflight(service,current,valid):
    """Observe only active invitation pairs and current numbered start seats.
    Matching a selection requests probes only, never a route or an admission.
    """
    from time import monotonic
    warm=set()
    lock=getattr(service,'_lock',None)
    if lock is None or not lock.acquire(False):return warm
    lobby_lock=None
    try:
        lobby_lock=service.native_lobby._lock
        if not lobby_lock.acquire(False):
            lobby_lock=None
            return warm
        invites=service.squad_invites
        pending={}
        now=invites.clock()
        for inv in invites.pending.values():
            if now<inv.expires:
                for peer in (inv.sender,inv.recipient):
                    pending[id(peer.session)]=(peer,inv.entry)
        starting=set()
        for session,entry,cid,account,epoch in service._raid_sessions.values():
            wait=getattr(session,'_raid_start_wait',None)
            if wait and wait[0] is entry and wait[1] is epoch and monotonic()<wait[3]:
                # Already-frozen start roster. No domain lock or game query.
                for member,epochs in wait[2]:
                    if member.group>0 and len(epochs)==1:
                        starting.add((id(entry),member.character_id,id(epochs[0])))
        if not pending and not starting:return warm
        for m in valid:
            actor=current[m]
            session=actor.selection[0].session
            entry=service.current(actor.actor)
            if entry is None:continue
            try:
                owner=_selected(service,entry,actor)
                if owner is None:continue
                pair=pending.get(id(session))
                if pair is not None and pair[0] is owner and pair[1] is entry:
                    warm.add(m)
                elif (id(entry),actor.actor,id(owner.epoch)) in starting:
                    warm.add(m)
            except (KeyError,IndexError,TypeError,ValueError,AttributeError,RuntimeError):
                continue
    except (KeyError,IndexError,TypeError,ValueError,AttributeError,RuntimeError):
        pass
    finally:
        if lobby_lock is not None:lobby_lock.release()
        lock.release()
    return warm


def detached_town(service,entry,actor):
    """No issued run or queued squad work. Only a positively detached,
    unassigned town owner may skip continuous probe work.
    """
    from game.raid.protocol import LOCAL_NATIVE_NAMESPACE
    try:
        s=actor.selection[0].session
        if (s.in_dungeon_run is not False or s.in_dungeon_select is not False
                or s.enter_seria_settled is not True or s.enter_game_pending is not False
                or s.enter_seria_in_progress is not False or s.dungeon_select_active is not False
                or s.dungeon_clear_phase!=0 or s._raid_native_namespace!=LOCAL_NATIVE_NAMESPACE
                or getattr(s,'_raid_start_wait',None) is not None
                or getattr(s,'_raid_native_approval_pending',None) is not None):
            return None
        key=id(s)
        hooks=service.server.raid_transport_hooks
        bridge,domain=hooks.bridge,entry.domain
        runs=service.server.raid_squad_runs
        with ExitStack() as guard:
            for lock in (service._lock,hooks._lock,bridge._lock,domain._lock,
                         service.native_lobby._lock,runs.parties._lock,runs._lock):
                if not lock.acquire(False):return None
                guard.callback(lock.release)
            if _transitioning(s,hooks,key):return None
            owner=_selected(service,entry,actor)
            if owner is None:return None
            epoch=owner.epoch
            member=domain._admitted[actor.actor]
            battle=domain.battle
            if (domain.single or battle.status!='active' or type(member.group) is not int or member.group<0
                    or domain.member(actor.actor) is not member
                    or member.account_id!=str(actor.account)
                    or actor.actor in service._disconnected):return None
            ordinary=service.ordinary_party
            pause=ordinary._paused[key]
            if (pause[0] is not s or pause[1] is not entry or pause[2:4]!=(actor.actor,actor.account)
                    or pause[4] is not epoch or pause[5]!=member.group
                    or any(seat.session is s for party in ordinary._parties.values() for seat in party.members)
                    or key in service.native_solo_party._parties):return None
            # Reconnect leaves the frozen eligibility group intact. Require
            # positive, same-generation evidence of the current solo projection.
            if member.group and (ordinary._history.get(id(entry)) is not entry
                    or ordinary.display_group(entry,actor.actor,member.group)!=0
                    or any(party.entry is entry and seat.character_id==actor.actor
                           for party in ordinary._parties.values() for seat in party.members)):
                return None
            if (any(inv.sender is owner or inv.recipient is owner for inv in service.squad_invites.pending.values())
                    or owner in service.squad_invites.replies
                    or (key,epoch) in service._lobby_pending
                    or (key,epoch) not in service._lobby_projections
                    or service.native_lobby.self_profile._values[key].actor is not owner):return None
            native=service.native_party
            if (any(owner in table for table in (native._pending,native._clears,native._sent))
                    or any(key in table for table in (native._join_replays, runs.expired_returns.pending,
                        runs.completed_returns.pending,runs.completed_returns.waiting,runs.completed_returns.jobs))
                    or any(scope.session is s for scope in hooks._scopes.values())):return None
            rec=bridge._records.get(key)
            if rec is not None and (rec.session is not s or not rec.retired):return None
            return ('detached_town',actor.token,id(entry),id(epoch),battle.instance_id,
                    battle.phase,member.group,s.dungeon_run_generation,s.cur_town_id,s.cur_area_id)
    except (KeyError,IndexError,TypeError,ValueError,AttributeError,RuntimeError):
        return None
