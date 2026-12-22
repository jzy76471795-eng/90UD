"""Bounded server-owned reattachment. No client room state or stored wire frames."""
from contextlib import ExitStack,contextmanager
from dataclasses import replace
from types import SimpleNamespace as NS
from uuid import uuid4
import struct
import weakref
import os
from copy import deepcopy
from game.raid.runtime import RaidError
from game.normal_party_run import Participant
from game.raid.dungeon_adapter import OwnerIdentity
from game.party_media_policy import stable_scene,checkpoint_scene
from game import party_live_checkpoint as live

def enabled(server):
    # Full game disconnect ends the squad. No room snapshot is admissible.
    return False

def selected_actor(p,selection):
    # At TCP reset a launcher lease may already be gone. A local Game
    # selection suffices to inspect the old room, never to grant a route.
    conn,_,account,channel,cid,*_=selection
    identity=conn.identity
    require(identity and identity.account_id==account and conn.login_session_id
        and conn.login_session_id==identity.login_session_id==conn.session.login_session_id
        and p.controller.rollout.contains(account) and p._live(selection))
    return NS(selection=selection,actor=cid,channel=channel,account=account)

def boss_town_only(p,party,actors):
    from game.party_media_policy import _committed,_combat_world,_locks
    if not enabled(p.server):return False
    with ExitStack() as stack:
        if not _locks(stack,p._lock,p.runs._lock):return False
        ready=_committed(p.runs,actors,combat=True,town_after_boss=True)
        if not ready:return False
        run=ready[0]
        return (party is run.party and _locks(stack,run.world._lock)
            and _combat_world(run,run.world,run.ticket) is not None)

def require(ok):
    if not ok:raise RaidError('room reentry proof unavailable')

def event(server,key):
    try:server.log('[PartyReentry] result='+key)
    except Exception:pass

def clean(s,room,*,combat=False,boss=False):
    return (s.in_dungeon_run and s.dungeon_finish_loading and not s.in_dungeon_select
        and not s.dungeon_clear_phase and not s.dungeon_death_pending
        and not s.dungeon_card_auto_flip_armed and s.dungeon_run_play_time_ms is None
        and (s.dungeon_maze_index,s.dungeon_cell_x,s.dungeon_cell_y,s.dungeon_map_index)==room
        and ((room[1:3] in s.dungeon_cleared_cells) is not combat)
        and (room[1:3]==(s.dungeon_boss_x,s.dungeon_boss_y)) is boss
        and s.dungeon_room_states[room]['monsters'] is s.dungeon_room_mons
        and s.dungeon_room_mons and (combat or all(m.get('killed') is True for m in s.dungeon_room_mons))
        and not any(getattr(s,k,None) for k in ('dungeon_drops','dungeon_drop_meta',
            'dungeon_special_hell','dungeon_hell_room_active','dungeon_card_reward_plan',
            'dungeon_boss_condition_gate_pending','linked_dungeon_retry_pending',
            'imperial_arena_room_binding','license_settlement','dungeon_special_selector_dungeon_id')))

def capture(server,s,client):
    if not enabled(server):return
    if not getattr(s,'in_dungeon_run',False) or getattr(s,'_pending_room',None):return
    from game.party_reentry_ledger import ledger_for,run_key
    ledger=ledger_for(server)
    if ledger is None:return
    p=server.normal_parties
    raid=s.selected_channel_id in (23,32)
    runs=server.raid_squad_runs if raid else p.runs
    run=runs._current(s)
    if not run:return
    m=runs._member(run,s)
    require(m.selection[0].client is client and s.account_id==server.account_id)
    boss=(s.dungeon_cell_x,s.dungeon_cell_y)==(s.dungeon_boss_x,s.dungeon_boss_y)
    hooks=server.raid_transport_hooks if raid else None
    binding=hooks.bridge.current(s) if raid else None
    world=hooks._group(binding).world if raid else run.world
    stream=getattr(world,'combat_timeline',None)
    if not isinstance(stream,live.Timeline) or stream.cycle is not run.cycle:stream=None
    if boss and stream is None:return 'boss_no_hp_wait_town'
    actors=tuple(selected_actor(p,v.selection) for v in run.participants)
    source=('raid',*server.raid_service.ordinary_party.key(run.party)) if raid else ('ordinary',id(run.party))
    inspect=lambda:checkpoint_scene(server,actors,source) if boss else stable_scene(server,actors,source,allow_wss=True)
    proof=inspect()
    require(proof and proof[0] in ('room','wss','checkpoint'))
    combat=proof[0]!='room'
    cycle=run.cycle
    room=cycle.room
    require(all(clean(v.session,room,combat=combat,boss=boss) for v in run.participants))
    require(world is not None and world._entries[m.character_id]==(s,m.identity))
    # Detached snapshot. Rebind copied rows to the original entity objects,
    # never copy inventory, login, selected-actor or TCP fields.
    state={k:v for k,v in vars(s).items() if (k.startswith(('dungeon_','cur_dungeon_'))
           and not k.startswith(('dungeon_select','dungeon_card','dungeon_solo')))
           or k in ('selected_difficulty','quest_connected','adventure_season1_run','weekly_attendance_run')}
    state['selected_dungeon_id']=run.dungeon_id
    require(len(state['dungeon_room_states'])<=64 and state['dungeon_room_states'][room]['seed']==world._rooms[room].seed)
    with world._lock:
        views={}
        memo={}
        state=deepcopy(state,memo)
        for (sid,key),(rows,bindings) in world._views.items():
            if sid!=id(s):continue
            require(not rows[1] and not any(r.get('personal_quest_actor') for r in rows[0]))
            copied=deepcopy(rows,memo)
            links={}
            for row in rows[0]:
                actual,entity=bindings[id(row)]
                require(actual is row and (entity.dead and row.get('killed') or
                    combat and key==room and not entity.dead and not row.get('killed')))
                clone=memo[id(row)]
                links[id(clone)]=(clone,entity)
            views[key]=(copied,links)
        require(views[room][0][0] is state['dungeon_room_mons'])
    require(run.cycle is cycle and runs._current(s) is run and
        inspect()==proof)
    claim=NS(server=server,p=p,runs=runs,raid=raid,binding=binding,world=world,ledger=ledger,
        key=run_key(run),run=weakref.ref(run),member=m,old=s,revision=run.party.revision,views=views,
        room=room,cycle=cycle,stage='saved',state=state,expires=p.clock()+120.,next=0.,
        combat=combat,qualified=not combat,boss=boss,stream=stream if combat else None,live=False,
        generation=s.dungeon_run_generation,attempt=None,token=None,owner=None)
    with p._lock:
        table=vars(p).setdefault('_room_claims',{})
        for k,v in tuple(table.items()):
            if v.expires<=p.clock() and v.stage=='saved':table.pop(k,None)
        if len(table)<64 and m.account_id not in table:
            table[m.account_id]=claim
            return 'waiting_for_snapshot' if boss else ('waiting_for_clear' if combat else 'saved_room')

class SnapshotBusy(RaidError):
    pass

@contextmanager
def locked(c):
    with ExitStack() as stack:
        locks=[]
        if c.raid:
            hooks=c.server.raid_transport_hooks
            locks.extend((hooks._lock,c.server.raid_service._lock,hooks.bridge._lock,c.run().party.entry.domain._lock))
        locks.extend((c.runs.parties._lock,c.runs._lock,c.world._lock))
        for lock in locks:
            if not lock.acquire(False):raise SnapshotBusy('room checkpoint busy')
            stack.callback(lock.release)
        yield

def prove_clear(c,left):
    """All remaining recipients must agree on the exact old spawn set.

    Never call actor_identity here: it is a committing callback. The
    detached actor gets no synthetic DIE, drops, EXP or mission credit.
    """
    world,room,run=c.world,c.room,c.run()
    prior=c.views[room][1]
    require(run.active and prior and c.cycle.committed and not c.cycle.preparing
        and not run.cancel_attempts and not run.move_intent and not run.move_waiters)
    expected={id(entity) for _,entity in prior.values()}
    require(len(expected)==len(prior) and all((entity.dead is True or c.live and entity.dead is False) and
        entity.identity._world is world and entity.identity.room_key==room for _,entity in prior.values()))
    if c.raid:
        hooks=c.server.raid_transport_hooks
        bridge=hooks.bridge
        ticket=c.binding.ticket
        group=bridge._groups[ticket.run_id]
        domain=run.party.entry.domain
        require(group.accepted and not group.cleared and not group.withdrawn
            and group.ticket is ticket and hooks._group(c.binding).world is world
            and (group.records[c.member.character_id].binding is c.fresh if c.stage=='loading'
                else group.records[c.member.character_id].retired)
            and domain._tickets.get(ticket.run_id) is ticket
            and ticket.run_id in domain._accepted_runs and ticket.run_id not in domain._retired_runs
            and ticket.run_id not in domain._cleared and ticket.run_id not in domain._closed_map_runs)
        domain._active(bridge._clock())
    for m in left:
        s=m.session
        k=id(s)
        require(world._entries[m.character_id]==(s,m.identity)
            and c.runs._live(m) and c.runs._current(s) is run
            and m.selection[0] in c.cycle.loaded and c.runs._member_life(run,c.cycle,m)[1]!=0)
        rows,links=world._views[k,room]
        require(rows[0] is s.dungeon_room_mons and not rows[1]
            and len(rows[0])==len(links)==len(expected)
            and {id(entity) for _,entity in links.values()}==expected)
        if c.raid:
            rec=bridge._records[k]
            require(bridge._check(rec) is group and rec.binding.ticket is ticket
                and rec.session is s and not rec.retired and rec.clear_gate is None
                and not rec.settlement_guarded and not rec.settlement_prepared
                and rec.loading_room is s.dungeon_room_states[room] and room in rec.entered_rooms
                and rec.loading_sent=={(1,0x25),(0,0x1e)} and k not in hooks._scopes
                and all(v[0]!=k for v in hooks._shared_deaths)
                and all(v[0]!=k for v in hooks._pending))
        for row in rows[0]:
            actual,entity=links[id(row)]
            identity=entity.identity
            require(actual is row and row.get('killed',False) is entity.dead and (entity.dead or c.live)
                and (row.get('code'),row.get('type'),row.get('seq'),row.get('wire_visible',True))
                ==(identity.actor_code,identity.actor_type,identity.actor_sequence,identity.wire_visible))
            if c.raid:
                key=room,id(row)
                if not entity.dead:
                    require(key not in rec.deaths and key not in rec.actor_journal)
                    continue
                death=rec.deaths[key]
                require(rec.actor_journal[key][0] is row and death.actor_identity==id(row)
                    and death.room_key==room and death.run_id==ticket.run_id
                    and death.run_generation==rec.binding.run_generation)
    # Update only the replacement's isolated copy. No survivor or ledger
    # mutation, no regeneration, and no callback to domain.enter_map.
    if c.live:
        require(any(not e.dead for _,e in prior.values()))
        for cloned,entity in prior.values():
            require(entity.dead is cloned.get('killed',False) and cloned.get('wire_visible',True)
                and cloned.get('is_blocking',True) and not cloned.get('personal_quest_actor'))
        c.qualified=True
    elif not c.qualified:
        for cloned,entity in prior.values():
            cloned['killed']=True
        c.state['dungeon_cleared_cells']=set(c.state['dungeon_cleared_cells'])|{room[1:3]}
        c.qualified=True

def current(c,o):
    p,runs,run=c.p,c.runs,c.run()
    s=o[0].session
    require(run and run.active and run.cycle is c.cycle and run.cycle.room==c.room and not run.failure
        and not run.move_intent and not run.move_waiters and not any(run.deaths.values())
        and run.departed=={c.member.selection[0]} and p.clock()<c.expires
        and o[2:5]==c.member.selection[2:5] and o[0] is not c.member.selection[0]
        and o[0].login_session_id!=c.member.selection[0].login_session_id
        and p._live(o) and s.account_id==o[2] and s.selected_character_id==o[4]
        and s.selected_channel_id==o[3] and s.enter_seria_settled and not s.in_dungeon_run
        and not s.in_dungeon_select and not s.enter_game_pending and not s.enter_seria_in_progress
        and id(s) not in p._parties and o[0] not in p._invites
        and runs._current(s) is None and runs._valid(run))
    left=runs._members(run)
    require(left)
    if c.combat and c.stage=='saved':
        next_live=bool(c.stream and c.room[1:3] not in left[0].session.dungeon_cleared_cells)
        if c.live!=next_live:c.qualified=False
        c.live=next_live
    require(not c.boss or c.live)
    if c.live:live.ready(c,s)
    require(run.party.revision==c.revision+1
        and all(runs._scene(run,v) and clean(v.session,c.room,combat=c.live,boss=c.boss) and not runs._jobs.get(v.selection[0])
                and v.selection[0] in c.cycle.projected for v in left))
    if c.combat:prove_clear(c,left)
    if c.raid:
        svc=c.server.raid_service
        entry=run.party.entry
        epoch=svc.require_session(entry,s,o[4],o[2])
        q=svc.squad_invites
        row=q.returns.get(o[4])
        require(row and row[0] is entry and row[1] is epoch and q.clock()<row[3]
            and q._same_return(entry,run.party,row[2]) and q.actor(s) not in q.pending
            and not q.actual_party(q.actor(s)))
        require(all(m.slot!=c.member.slot for m in run.party.members))
        leader=next(v for v in left if v.character_id==run.party.host_character_id)
    else:
        require(p._town_returns.get(o[2],{}).get('party',lambda:None)() is run.party
            and not run.party.host_pending and not run.party.peer_refresh_pending
            and c.member.slot not in run.party.members and not any(i.party is run.party for i in p._invites.values()))
        leader=next(v for v in left if v.selection==run.party.owner)
    return leader,tuple(v.selection for v in left)+(o,)

def answer(server,s,body):
    require(enabled(server))
    c=getattr(s,'_room_offer',None)
    if c is None:return
    from game.normal_party import NormalParties
    who,mode,value=struct.unpack('<HBI',NormalParties._fixed(body,7))
    require(not getattr(c,'native_prompt',None))
    require(c.stage=='offered' and who==c.leader and mode==0 and c.owner[0].session is s)
    require(server.account_id==s.account_id and c.p._live(c.owner))
    c.stage='declined' if value else 'answered'
    return [server._codec_response(1,11,b'\1'+struct.pack('<HB',who,0))],'room reentry response'

def rollback(c):
    # The owner thread will close the failed replacement. Remove it now so
    # that neither a queued cancel nor a timeout can cancel surviving peers.
    s=c.owner[0].session
    run=c.run()
    if not run:return
    if c.raid:
        hooks=c.runs.hooks
        with hooks._lock:
            binding=hooks.bridge.current(s)
            if binding and binding is getattr(c,'fresh',None):
                try:hooks._retire(s,binding,'transport_failure')
                except Exception:event(c.server,'retire_callback_failed')
        c.runs.detach(s)
        c.server.raid_service.ordinary_party.forget_session(s)
    else:
        with c.p._lock:
            if c.p._parties.get(id(s)) is run.party:
                c.p._remove(c.owner,exit_reason='relay_cleanup')
    with c.runs._metadata(),c.world._lock:
        if c.owner[0] in run.departed:
            run.participants=c.previous
            run.ticket=c.previous_ticket
            run.generations.pop(c.owner[0],None)
            run.generations[c.member.selection[0]]=c.generation
            run.departed.remove(c.owner[0])
            run.departed.add(c.member.selection[0])
            if c.cycle.first is c.new:c.cycle.first=c.member
            if not c.raid:c.world.ticket=run.ticket
            c.world._entries.pop(c.member.character_id,None)
            for key in c.views:c.world._views.pop((id(s),key),None)
    s.in_dungeon_run=False
    s.dungeon_finish_loading=False

def close(c):
    if getattr(c,'handle',None) is not None:
        try:live.release(c,False)
        except Exception:event(c.server,'snapshot_abort_failed')
    if c.stage in ('linking','loading'):
        try:rollback(c)
        except Exception:event(c.server,'rollback_requires_close')
    c.stage='aborted'
    if c.token is not None:
        try:c.ledger.abort(c.token)
        except Exception:event(c.server,'abort_failed')
        c.token=None
    if c.attempt:
        c.p.controller.cancel(c.attempt,'party_membership_changed')
        c.p.controller.cleanup_completed(c.attempt)
    if c.owner:
        s=c.owner[0].session
        s._room_offer=s._pending_room=None
    with c.p._lock:
        if c.p._room_claims.get(c.member.account_id) is c:c.p._room_claims.pop(c.member.account_id,None)
    event(c.server,'withdrawn')

def frames(c,s,m):
    require(c.qualified and (c.live or all(row.get('killed') is True for row in s.dungeon_room_mons)))
    from game.chain_loader import load_chain
    b=load_chain('helper-dungeon_payloads.py')
    maze,x,y,map_id=c.room
    difficulty,option=c.world._policy
    information=b.build_dungeon_info_001c_us(c.run().dungeon_id,difficulty,
        boss_x=s.dungeon_boss_x,boss_y=s.dungeon_boss_y,maze_index=maze,entry_option=option)
    opts=dict(cell_x=x,cell_y=y,map_index=map_id,seed=s.dungeon_room_states[c.room]['seed'],party_member_index=m.slot)
    if c.live:
        live.prepare(c,s)
        start=b.build_start_map_001d_us(monsters=[r for r in s.dungeon_room_mons if not r.get('killed')],**opts)
    else:start=b.build_start_map_001d_us_empty(**opts)
    return tuple(c.server._codec_response(0,op,data) for op,data in (
        (3,b.build_enter_select_user_state(m.character_id)),
        (0x1b,b.build_enter_select_dungeon_001b_us(m.character_id)),(0x1c,information),(0x1d,start)))

def raid_rebind(c,m):
    from game.raid.dungeon_adapter import RunBinding,_Record
    from game.raid.transport_hooks import _Life
    from game.raid.ordinary_party import Seat
    hooks=c.server.raid_transport_hooks
    bridge=hooks.bridge
    run=c.run()
    svc=c.server.raid_service
    party=run.party
    domain=party.entry.domain
    ticket=c.binding.ticket
    group=bridge._groups[ticket.run_id]
    active=hooks._group(c.binding)
    old=group.records[m.character_id]
    c.prior_record=old
    admitted=domain.member(m.character_id)
    require(old.retired and old.binding is c.binding and old.session is c.old and old.clear_gate is None
        and not old.settlement_guarded and group.accepted and not group.cleared and not group.withdrawn
        and active.accepted and active.world is c.world and group.ticket is ticket
        and domain._tickets.get(ticket.run_id) is ticket and ticket.run_id in domain._accepted_runs
        and ticket.run_id not in domain._retired_runs and ticket.run_id not in domain._cleared
        and ticket.run_id not in domain._closed_map_runs and not domain._squad_leavers.get(ticket.run_id)
        and domain._run_departures.get(ticket.run_id)=={m.character_id}
        and domain._admitted.get(m.character_id) is admitted and bridge.current(m.session) is None
        and all(not group.records[v.character_id].retired and bridge.current(v.session) is group.records[v.character_id].binding
                for v in c.runs._members(run)))
    domain._active(bridge._clock())
    binding=RunBinding(ticket,m.identity,m.session.dungeon_run_generation,c.room,uuid4().hex)
    record=_Record(binding,m.session,domain,failure_cursor=old.failure_cursor)
    bridge._check(record)
    seat=Seat(m.session,m.character_id,m.account_id,m.identity.generation,m.slot,admitted.group)
    run.party=svc.ordinary_party._replace_members(party,party.members+(seat,))
    svc.ordinary_party._paused.pop(id(m.session),None)
    svc.squad_invites.returns.pop(m.character_id,None)
    bridge._records[id(m.session)]=group.records[m.character_id]=record
    active.sessions[id(m.session)]=(m.session,binding)
    hooks._lives[binding.capability]=_Life()
    c.fresh=binding
    for v in c.runs._members(run):c.runs._party_updates[id(v.session)]=(run,run.party,False)

def install(c):
    run,p,runs=c.run(),c.p,c.runs
    o=c.owner
    s=o[0].session
    generation=s._raid_selected_epoch if c.raid else (id(o[0]),o[1],o[6])
    m=Participant(o,c.member.slot,o[4],o[2],OwnerIdentity(o[4],str(o[2]),o[3],generation))
    profiles=runs.profile_builder(c.server,m)
    require(not c.ledger.settled(c.key,o[4]))
    with locked(c):
        host,all_selections=current(c,o)
        require(host.character_id==c.leader and all_selections==c.selections)
        require(c.world._entries[o[4]]==(c.old,c.member.identity)
            and (c.live or all(e.dead for _,e in c.views[c.room][1].values())))
        if c.raid:
            from game.raid.native_network_protocol import encode_peer_addresses
            d=c.server.raid_service.ordinary_party
            peers=encode_peer_addresses(d._facts(tuple(c.server.raid_service.native_lobby._own(v[0].session,town=False) for v in all_selections)))
        else:peers=p._peer_addresses(all_selections)
        require(p.controller.release(c.attempt,all_selections))
        c.stage='linking'
        c.previous=run.participants
        c.previous_ticket=run.ticket
        c.new=m
        c.deadline=min(c.expires,p.clock()+15.)
        s._pending_room=c
        s._room_offer=None
        old_generation=getattr(s,'dungeon_run_generation',0)
        for name,value in c.state.items():setattr(s,name,value)
        s.dungeon_run_generation=max(c.generation,old_generation)+1
        s.in_dungeon_run=True
        s.dungeon_finish_loading=False
        s.dungeon_party_preloaded=True
        s.dungeon_clear_phase=0
        s.dungeon_card_auto_flip_armed=False
        packets=frames(c,s,m)
        if c.raid:
            raid_rebind(c,m)
        else:
            run.party.members[m.slot]=o
            p._parties[id(s)]=run.party
            p._town_returns.pop(o[2],None)
        participants=tuple(m if v is c.member else v for v in run.participants)
        run.participants=participants
        run.ticket=replace(run.ticket,participants=participants)
        if not c.raid:c.world.ticket=run.ticket
        c.world._entries[o[4]]=(s,m.identity)
        for key,view in c.views.items():
            c.world._views.pop((id(c.old),key),None)
            c.world._views[id(s),key]=view
        old=c.member.selection[0]
        run.departed.remove(old)
        run.generations.pop(old,None)
        run.generations[o[0]]=s.dungeon_run_generation
        runs._runs[id(s)]=(s,run)
        cycle=run.cycle
        cycle.life_revisions.pop(old,None)
        if cycle.first is c.member:cycle.first=m
        cycle.profiles[o[0]]=profiles
        cycle.prepared[o[0]]=(c.server._codec_response(0,11,peers),)+packets
        cycle.expires=runs.parties.clock()+30.
        if c.raid:
            runs.hooks._register(s,c.fresh,0x10,packets)
        else:
            p._notify(run.party,omit=o,peers=peers)
        runs._queue(m,'stage',run,cycle)
        c.stage='loading'
        c.new=m

def finish(c,m,client):
    s=m.session
    run=c.run()
    require(c.stage=='loading' and c.new is m and c.p.clock()<c.deadline and c.runs._scene(run,m)
        and run.cycle is c.cycle and c.runs._valid(run) and c.p._live(m.selection)
        and s.dungeon_finish_loading and clean(s,c.room,combat=c.live,boss=c.boss) and m.selection[0] in c.cycle.loaded
        and m.selection[0] in c.cycle.loading_tails)
    from login.party_relay_client import RelayUnavailable
    try:still_clear(c)
    except SnapshotBusy:
        c.runs._queue(m,'project',run,c.cycle)
        return False
    if c.live and not live.applied(c,s):
        c.runs._queue(m,'project',run,c.cycle)
        return False
    try:c.p.controller.group_proof(c.selections)
    except RelayUnavailable:
        c.runs._queue(m,'project',run,c.cycle)
        return False
    if c.raid:
        hooks=c.runs.hooks
        r=hooks.bridge._records[id(s)]
        require(r.binding is c.fresh and r.loading_requested and r.loading_sent=={(1,0x25),(0,0x1e)})
        # Do not replay domain.enter_map: this visit already owns that event.
        require(c.room in c.prior_record.entered_rooms)
    return True

def still_clear(c):
    # A roommate may have departed, progressed or settled during the
    # replacement's fresh START_MAP handshake.
    if not c.combat:return
    with locked(c):
        run=c.run()
        require(not run.departed and c.cycle is run.cycle and run.party.revision==c.revision+2)
        left=tuple(m for m in run.participants if m is not c.new)
        require(left and all(c.runs._scene(run,m) and clean(m.session,c.room,combat=c.live,boss=c.boss)
            and m.selection[0] in c.cycle.projected for m in left))
        require(not any(run.deaths.values()) and c.qualified)
        prove_clear(c,left)

def committed(c):
    m=c.new
    s=m.session
    run=c.run()
    require(c.runs._valid(run) and c.runs._scene(run,m) and run.cycle is c.cycle
        and m.selection[0] in c.cycle.loaded and c.p.clock()<c.deadline)
    still_clear(c)
    # Never hold the world lock over a database round trip. If a newer
    # frame arrives during commit we cannot publish an older projection.
    if c.live:require(live.applied(c,s))
    require(c.ledger.commit(c.token))
    c.token=None
    if c.raid or c.live:
        with locked(c):
            if c.live:
                require(c.p.clock()<c.deadline and live.applied(c,s)
                        and c.runs._valid(run) and run.cycle is c.cycle and not run.departed
                        and not run.move_intent and not run.move_waiters and not any(run.deaths.values())
                        and all(clean(v.session,c.room,combat=True,boss=c.boss) for v in run.participants))
            if c.raid:
                bridge=c.runs.hooks.bridge
                record=bridge._record(s,c.fresh)
                bridge._check(record)
            if c.live:live.release(c,True)
            if c.raid:
                record.entered_rooms.add(c.room)
                record.raid._run_departures[c.fresh.ticket.run_id].discard(m.character_id)
    s._party_restored_run=(c.key,m.character_id)
    s._pending_room=None
    c.stage='done'
    with c.p._lock:
        c.p._room_claims.pop(m.account_id,None)
        if not c.raid:
            from game.normal_party import Invitation
            host=run.party.owner
            invite=Invitation(host,c.owner,host,c.owner,run.party,0,c.expires,True)
            c.p._accepted[c.attempt]=dict(owner=c.owner,members=c.selections,failed=False,
                released=True,released_party=run.party,invite=invite,body=struct.pack('<HBI',c.leader,0,0))
        else:
            # Raid source membership remains owned by the squad directory.
            c.p.controller.cleanup_completed(c.attempt)
    event(c.server,'committed')

def pump(server,s,client,raid=False):
    if not enabled(server):return
    p=getattr(server,'normal_parties',None)
    c=getattr(p,'_room_claims',{}).get(getattr(s,'account_id',None))
    if c is None or c.raid!=raid or c.old is s:return
    if c.owner and c.owner[0].session is not s:return
    try:
        if c.stage=='loading':
            require(p.clock()<c.deadline and c.runs._current(s) is c.run()
                and c.run().active and c.run().cycle is c.cycle and c.p._live(c.owner)
                and p.controller.state(c.attempt)['state'] not in ('ABORTED','RETIRED'))
            return
        if p.clock()>=c.expires or c.run() is None:
            close(c)
            return
        if c.run().cycle is not c.cycle or not c.run().active:
            close(c)
            return
        if c.stage=='saved' and p.clock()<c.next:return
        if c.stage=='declined':
            if raid:server.raid_service.squad_invites.returns.pop(s.selected_character_id,None)
            else:p._town_returns.pop(s.account_id,None)
            close(c)
            return
        o=server.native_game_connections.chat_selection(s)
        require(o and o[0].client is client and server.account_id==o[2])
        if c.stage=='saved':c.next=p.clock()+.5
        with locked(c):leader,selections=current(c,o)
        if not p.controller.healthy():return
        p.controller.capture(o)
        if c.stage=='saved':
            if c.ledger.settled(c.key,o[4]):
                close(c)
                return
            c.owner=o
            c.expires=min(c.expires,p.clock()+30.)
            c.leader=leader.character_id
            c.selections=selections
            c.stage='sending'
            public=c.cycle.profiles[leader.selection[0]][0]
            client.sendall(server._codec_response(0,2,public))
            from . import party_native_return as native
            state=getattr(leader.session,'user_state',None)
            if native.enabled(server) and type(state) is int and 0<state<=255 and state!=6:
                native.offer(c,client)
            else:
                client.sendall(server._codec_response(0,7,struct.pack('<HBIHHHI',c.leader,0,0,0,0,0,0)))
            c.stage='offered'
            s._room_offer=c
            event(server,'offered_live' if c.live else ('offered_after_clear' if c.combat else 'offered'))
            return
        require(o==c.owner and c.selections==selections and c.leader==leader.character_id)
        if c.stage=='answered':
            c.token=c.ledger.reserve(c.key,o[4],c.room,c.generation)
            require(c.token)
            c.attempt=p.controller.begin(selections,selections[:-1])
            c.stage='preparing'
        if c.stage=='preparing':
            state=p.controller.state(c.attempt)['state']
            if state=='PREPARING':return
            require(state=='READY')
            install(c)
    except SnapshotBusy:
        return
    except Exception as exc:
        if c.stage=='saved':return
        fatal=c.stage in ('linking','loading')
        close(c)
        if fatal or isinstance(exc,OSError):raise OSError('reentry abandoned on replacement only') from None
