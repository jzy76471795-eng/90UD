"""Game-owned relay authority. HTTP never runs under a party/directory lock.

Only actual delivered LOGIN selections can become BoundActor values. Providers
copy their current membership while holding their own short lock; this worker
then validates those copies, binds identities and publishes the complete plan.
"""
from collections import Counter
from dataclasses import dataclass,field
import os,secrets,threading,time,uuid
from game.party_media_policy import stable_scene
from game.party_probe_policy import detached_room, detached_town, raid_preflight
from login.party_relay_client import RelayUnavailable,RelayBindingRejected,RelayRollout

COORD_PROBE_PROFILE = 'small-v1'
COORD_PROBE_SIZES = (64, 512)
COORD_PROBE_MAX_AGE_MS = 2000


def _compatible_edge(row):
    return row.get('peer_only') is True and row.get('coord_probe_profile') == COORD_PROBE_PROFILE


def _compatible_coordinator(status):
    return status.get('direct_party_peer_only') is True and status.get('coord_probe_profile') == COORD_PROBE_PROFILE


class RelayWarming(RelayUnavailable):
    """The current authenticated selection may become ready on a later pump."""


@dataclass(frozen=True)
class BoundActor:
    selection:tuple=field(compare=False,repr=False)
    token:tuple
    member:int
    boot:str
    account:int
    login:str
    actor:int
    key:int
    channel:int

    def binding(self):
        return {'account_id':self.account,'login_instance':self.login,'character_id':self.actor,'native_key':self.key,'channel_id':self.channel}

@dataclass
class RelayAttempt:
    id:str
    actors:tuple
    old_actors:tuple
    scope:int
    epoch:int
    deadline:float
    state:str='PREPARING'
    activated:bool=False
    reason:str=''
    view:int=0
    contexts:dict=field(default_factory=dict)
    paths:dict=field(default_factory=dict)
    native_deadline:float=0
    released:bool=False
    cleanup_done:bool=False
    revoke_acked:bool=False
    failed_members:tuple=()
    failure_details:tuple=()
    terminal_at:object=None
    udp_wait_until:float=0
    party_source:object=None
    recovering:tuple=()
    recovery_until:float=0
    recovery_native:tuple=()
    recovery_room:tuple=()

@dataclass(frozen=True)
class RelayGroup:
    actors:tuple
    scope:int
    epoch:int

@dataclass(frozen=True)
class RelayEvidence:
    at:float
    stamp:tuple

class RelayController:
    def __init__(self,server,control,*,clock=time.monotonic):
        self.server,self.control,self.clock=server,control,clock
        self.rollout=RelayRollout(getattr(getattr(control,'config',None),'rollout_accounts',None))
        self._lock=threading.RLock();self._providers=[];self._attempts={};self._groups={}
        self._bound={};self._rejected={};self._boot='';self._version=0;self._epoch=0
        self._status={};self._status_at=0;self._published={};self._published_at=0;self._view=0;self._squad_views={}
        self._relay_evidence={}
        self._probe_preflight={};self._ordinary_preflight={};self._solo_since={}
        self._town_since={};self._media_since={}
        self._next_scene_sample=0
        self._scene_counts={}
        self._rejoin_counts={}
        self._raid_probe_counts={}
        self._stopped=threading.Event();self._wake=threading.Event();self._thread=None
        self.last_error='';self.control_failures=0
        self.conflicted_members=();self.source_errors=0
        self.history_limit=512;self.history_ttl=60.;self.history_pruned=0

    def _prune_attempts(self,now):
        """Metadata only, caller holds _lock. Never discard required cleanup."""
        safe=[]
        for a in self._attempts.values():
            if a.state not in ('ABORTED','RETIRED'):continue
            if a.terminal_at is None:a.terminal_at=now
            if a.state=='RETIRED' or (a.state=='ABORTED' and (not a.released or (a.cleanup_done and a.revoke_acked))):safe.append(a)
        safe.sort(key=lambda a:a.terminal_at)
        excess=max(0,len(safe)-self.history_limit)
        for index,a in enumerate(safe):
            if index<excess or now-a.terminal_at>=self.history_ttl:
                self._attempts.pop(a.id,None);self.history_pruned+=1

    def add_provider(self,provider):
        with self._lock:self._providers.append(provider)

    def capture(self,selection):
        if not isinstance(selection,tuple) or len(selection)!=7:raise RelayUnavailable('invalid delivered LOGIN selection')
        directory=getattr(self.server,'native_game_connections',None)
        if directory is None:
            raise RelayUnavailable('current delivered LOGIN selection unavailable')
        try:
            if directory.chat_selection(selection[0].session)!=selection:raise RelayUnavailable('native selection changed')
            key=directory.key_for_selection(selection)
        except Exception:raise RelayUnavailable('current delivered LOGIN selection unavailable') from None
        connection=selection[0];identity=getattr(connection,'identity',None)
        account,channel,actor=selection[2:5]
        if not self.rollout.contains(account):raise RelayUnavailable('account outside party relay pilot')
        login=getattr(connection,'login_session_id',None)
        session=connection.session
        if identity is None or identity.account_id!=account or identity.login_session_id!=login or getattr(session,'login_session_id',None)!=login or not getattr(identity,'device_id',''):
            raise RelayUnavailable('authenticated native Game login required')
        mapped=self.control.binding_for(account,login)
        if mapped is None:raise RelayUnavailable('fresh launcher relay authorization required')
        if not all(type(v) is int and v>0 for v in (account,channel,actor,key)) or actor>=65535:
            raise RelayUnavailable('invalid actual native actor binding')
        token=(id(connection),login,selection[1],channel,actor,selection[5],id(selection[6]))
        return BoundActor(selection,token,mapped[0],mapped[1],account,login,actor,key,channel)

    def current(self,actor):
        try:return self.capture(actor.selection)==actor
        except Exception:return False

    def begin(self,selections,old_selections):
        actors=tuple(self.capture(s) for s in selections)
        old=tuple(self.capture(s) for s in old_selections)
        if not 2<=len(actors)<=4 or len({a.member for a in actors})!=len(actors) or len({a.channel for a in actors})!=1:
            raise RelayUnavailable('invalid same-channel relay preparation')
        with self._lock:
            if not self._boot or self.clock()-self._published_at>1.25 or self.clock()-self._status_at>1.25:
                raise RelayUnavailable('relay authority not initialized')
            if any(a.boot != self._boot or not _compatible_edge(self._status.get(a.member, {})) for a in actors):
                raise RelayUnavailable('party relay protocol mismatch; update the launcher and reconnect')
            self._prune_attempts(self.clock())
            if len(self._attempts)>=4096:raise RelayUnavailable('relay attempt history bound')
            members={a.member for a in actors}
            if self._recovery_overlap(members):raise RelayWarming('party control recovering')
            if any(a.state in ('PREPARING','READY','CONNECTING') and members.intersection(x.member for x in a.actors) for a in self._attempts.values()):
                raise RelayUnavailable('a member is already preparing')
            self._epoch+=1
            attempt=RelayAttempt(uuid.uuid4().hex,actors,old,secrets.randbits(63)+1,self._epoch,self.clock()+6)
            self._attempts[attempt.id]=attempt
        self._wake.set();return attempt.id

    def cancel(self,attempt_id,reason):
        with self._lock:
            a=self._attempts.get(attempt_id)
            if a is not None and a.state!='ABORTED':a.state='ABORTED';a.reason=reason
        self._wake.set()

    def cancel_selection(self,selection,reason):
        with self._lock:
            for a in self._attempts.values():
                if a.state=='CONNECTED' and a.recovering and any(x.selection==selection for x in a.actors):
                    a.state='RETIRED';a.reason=reason
            ids=[a.id for a in self._attempts.values() if a.state in ('PREPARING','READY','CONNECTING') and any(x.selection==selection for x in a.actors)]
        for identity in ids:self.cancel(identity,reason)

    def state(self,attempt_id):
        with self._lock:
            a=self._attempts.get(attempt_id)
            if a is None:return {'id':attempt_id,'state':'RETIRED','reason':'history_expired','activated':False,'route_view':0,'deadline':0,'released':False,'revoke_acked':True,'failed_members':()}
            return {'id':a.id,'state':a.state,'reason':a.reason,'activated':a.activated,'route_view':a.view,'deadline':a.deadline,'released':a.released,'revoke_acked':a.revoke_acked,'failed_members':a.failed_members,'failure_details':a.failure_details}

    def healthy(self):
        with self._lock:return bool(self._boot) and self.clock()-self._published_at<1.25

    def cleanup_completed(self,attempt_id):
        with self._lock:
            a=self._attempts.get(attempt_id)
            if a is not None:a.cleanup_done=True

    def cleanup_selections(self,attempt_id):
        with self._lock:
            a=self._attempts.get(attempt_id)
            return tuple(x.selection for x in a.actors if x.member in a.failed_members) if a is not None else ()

    def _game_selected(self,actor):
        try:return self.server.native_game_connections.chat_selection(actor.selection[0].session)==actor.selection
        except Exception:return False

    @staticmethod
    def _raid_needs_prewarm(entry, session):
        if getattr(session, 'in_dungeon_run', False) or getattr(session, 'in_dungeon_select', False):
            return True
        # A budgeting hint must never stall the route heartbeat behind
        # a concurrent raid mutation. Unknown state keeps normal probes.
        lock=getattr(entry.domain,'_lock',None)
        if lock is not None and not lock.acquire(False):return True
        try:
            battle = entry.domain.battle
            if battle is None:
                return False
            # Phase zero can still lead to another multiplayer phase after payout.
            final = entry.domain.single or battle.phase == 1
            return not (final and battle.status == 'completed' and battle.reward_finished_at)
        finally:
            if lock is not None:lock.release()

    def _installed_view(self,actor):
        # Caller holds the controller lock. Never carry a table across ACKs.
        return self._squad_views.get(actor.member,self._view)

    @staticmethod
    def _ack_views(ack,members):
        # Old coordinators use one global installation barrier. A negotiated
        # table must be complete, bounded and unanimous within each squad.
        if 'squad_views' not in ack:
            return {}
        rows,ceiling=ack['squad_views'],ack['route_view']
        if (type(rows) is not dict or len(rows)!=len(members)
                or type(ceiling) is not int or not 0<=ceiling<2**64):
            raise RelayUnavailable('invalid squad installation table')
        result={};groups={}
        for row in members:
            key=(row['scope'],row['epoch'])
            value=rows.get(str(row['id']))
            if (type(value) is not int or not 0<value<=ceiling
                    or groups.setdefault(key,value)!=value):
                raise RelayUnavailable('inconsistent squad installation view')
            result[row['id']]=value
        return result

    def group_proof(self,selections):
        """Cached bilateral native proof; never perform HTTP on a Game pump."""
        actors=tuple(sorted((self.capture(s) for s in selections),key=lambda a:a.member))
        key=tuple(a.member for a in actors)
        with self._lock:
            if self._recovery_overlap(key):raise RelayWarming('party control recovering')
            row=self._relay_evidence.get(key)
            if (row is None or self.clock()-row.at>1.25 or self.clock()-self._published_at>1.25
                    or row.stamp[0]!=self._boot or row.stamp[3]!=tuple((a.member,a.token) for a in actors)):
                raise RelayUnavailable('current bilateral native relay proof unavailable')
            return key,row.stamp

    def _evidence_snapshot(self,current,members,sessions):
        grouped={};active={r['id'] for r in members};result={}
        for row in members:grouped.setdefault((row['scope'],row['epoch']),[]).append(current[row['id']])
        for actor in current.values():
            if actor.member not in active:grouped[('solo',actor.member)]=[actor]
        now=self.clock()
        for route,values in grouped.items():
            actors=tuple(sorted(values,key=lambda a:a.member))
            established=route if len(actors)>1 else None
            # A fresh lease after a route withdrawal cannot inherit evidence
            # from the previous installation, even if the actors are identical.
            if established and any(sessions.get(a.member,{}).get('peer_only') is True
                    and (sessions[a.member].get('transport',{}).get('scope'),
                         sessions[a.member].get('transport',{}).get('epoch'))!=established
                    for a in actors):continue
            if any(not self._native_ready(a,sessions.get(a.member,{}),installed=self._installed_view(a)) for a in actors):continue
            if len(actors)>1:
                connected=True
                for actor in actors:
                    peers={p['key']:p for p in (sessions[actor.member]['native'].get('peers') or ())}
                    if any(other is not actor and not (peers.get(other.key,{}).get('state')==0 and peers[other.key].get('incoming_confirmed') is True) for other in actors):connected=False
                if not connected:continue
            scope,epoch=route if route[0]!='solo' else (0,0)
            stamp=(self._boot,scope,epoch,tuple((a.member,a.token) for a in actors))
            result[tuple(a.member for a in actors)]=RelayEvidence(now,stamp)
        return result

    def _native_context_ready(self,actor,status,*,installed=None,context=None):
        if not _compatible_edge(status) or status.get('control_alive') is not True:return False
        if status.get('transport',{}).get('failed'):return False
        if status.get('closed') or not status.get('connected') or status.get('binding')!=actor.binding():return False
        now=int(time.time()*1000);at=status.get('native_report_at_ms',0)
        n=status.get('native',{})
        if not 0<=now-at<=1250 or n.get('character_id')!=actor.actor or not 0<n.get('socket',0)<0xffffffff or not 0<n.get('native_port',0)<=65535 or n.get('context_generation',0)<=0:return False
        if installed is not None:
            receipt=n.get('installed_route_view')
            if type(receipt) is not int or receipt!=installed:return False
            if actor.member in self._squad_views:
                # The status page predates the ACK. It must describe the
                # exact installed squad, including after a roster change.
                row=self._published.get(actor.member)
                path=status.get('transport') or {}
                if (not row or type(path.get('scope')) is not int or type(path.get('epoch')) is not int
                        or (path['scope'],path['epoch'])!=(row['scope'],row['epoch'])):
                    return False
        return context is None or n.get('context_generation') == context

    def _native_ready(self,actor,status,*,installed=None,context=None):
        if not self._native_context_ready(actor, status, installed=installed, context=context):
            return False
        verified=status['native'].get('verified_sizes_age_ms') or {}
        for size in COORD_PROBE_SIZES:
            age=verified.get(str(size),verified.get(size))
            if type(age) is not int or not 0<=age<=COORD_PROBE_MAX_AGE_MS:
                return False
        return True

    def _awaiting_initial_wss_proof(self, attempt, actor, status):
        path = status.get('transport', {})
        # A newly selected WSS path may need its own small probes after UDP
        # prewarm. Stay PREPARING within the original deadline and context.
        return (attempt.state == 'PREPARING' and path.get('mode') == 'wss'
                and (path.get('scope'), path.get('epoch')) == (attempt.scope, attempt.epoch)
                and self._native_context_ready(actor, status, context=attempt.contexts[actor.member]))

    @staticmethod
    def _waiting_for_udp(attempt,sessions,now):
        rows=[sessions.get(actor.member,{}) for actor in attempt.actors]
        standby=any(row.get('udp_standby') is True for row in rows)
        if not standby and not any(row.get('udp_verifying') is True for row in rows):
            return False
        if not attempt.udp_wait_until:
            # A fixed WSS path can wake its standby UDP endpoint when the
            # pending reservation is published. Preserve installation time.
            wait=1.25 if standby else .5
            attempt.udp_wait_until=max(now,min(now+wait,attempt.deadline-1.25))
        return now<attempt.udp_wait_until

    def endpoints(self,selections,*,invitation=False,ordinary=False):
        actors=tuple(self.capture(s) for s in selections)
        with self._lock:
            if self._recovery_overlap({x.member for x in actors}):raise RelayWarming('party control recovering')
            if self.clock()-self._status_at>1.25 or self.clock()-self._published_at>1.25:raise RelayUnavailable('relay authority evidence expired')
            status=self._status;published=self._published
            for actor in actors:
                if actor.boot != self._boot:
                    raise RelayUnavailable(f'relay authority changed for cid={actor.actor}')
                if actor.member in status and not _compatible_edge(status[actor.member]):
                    raise RelayUnavailable('party relay protocol mismatch; update the launcher and reconnect')
            if invitation:
                idle=[a for a in actors if status.get(a.member,{}).get('idle_probe') is True]
                if idle:
                    now=self.clock()
                    plans=self._ordinary_preflight if ordinary else self._probe_preflight
                    added=False
                    for actor in idle:
                        pending=plans.get(actor.member)
                        if pending and pending[0]==actor and now<pending[1]:
                            continue
                        plans[actor.member]=(actor,now+4)
                        added=True
                    if added:
                        self._wake.set()
                    raise RelayWarming('relay is checking the transport for this invitation')
            for actor in actors:
                row = status.get(actor.member, {})
                if self._native_ready(actor, row, installed=None if invitation else self._installed_view(actor)):
                    continue
                native = row.get('native') or {}
                if row.get('closed') or row.get('transport', {}).get('failed'):
                    reason = 'closed or failed transport'
                elif row.get('binding') is not None and row['binding'] != actor.binding():
                    reason = 'selection binding mismatch'
                elif native.get('character_id') not in (None, 0, actor.actor):
                    reason = 'native character mismatch'
                else:
                    ages = native.get('verified_sizes_age_ms') or {}
                    missing = [str(size) for size in COORD_PROBE_SIZES
                               if type(ages.get(str(size), ages.get(size))) is not int
                               or not 0 <= ages.get(str(size), ages.get(size)) <= COORD_PROBE_MAX_AGE_MS]
                    age = int(time.time()*1000) - (row.get('native_report_at_ms') or 0)
                    if not row.get('connected') or not row.get('binding'):
                        reason = 'awaiting connection or binding'
                    elif not 0 <= age <= 1250:
                        reason = 'native report missing or expired'
                    elif missing:
                        reason = 'awaiting probe sizes ' + ','.join(missing)
                    else:
                        reason = 'awaiting native socket, context or route'
                    if invitation:
                        raise RelayWarming(f'relay native capability not ready cid={actor.actor}: {reason}')
                raise RelayUnavailable(f'relay native capability not ready cid={actor.actor}: {reason}')
            if not invitation:
                rows=[published.get(a.member) for a in actors]
                if any(r is None or not r['active'] for r in rows) or len({(r['scope'],r['epoch']) for r in rows})!=1:raise RelayUnavailable('same-generation relay routes not installed')
                route=(rows[0]['scope'],rows[0]['epoch'])
                if {member for member,row in published.items() if row['active'] and (row['scope'],row['epoch'])==route}!={a.member for a in actors}:
                    raise RelayUnavailable('relay route membership does not match exact native party')
        return tuple((a,'198.%d.%d.%d'%(18+(a.member-1)//64516,1+(a.member-1)//254%254,1+(a.member-1)%254),31000) for a in actors)

    def release(self,attempt_id,selections):
        actors=tuple(self.capture(s) for s in selections)
        with self._lock:
            a=self._attempts.get(attempt_id)
            if a is None or a.state!='READY' or a.actors!=actors or self.clock()>=a.deadline:return False
            if self.clock()-self._status_at>1.25 or self.clock()-self._published_at>1.25:return False
            if any(not self._native_ready(x,self._status.get(x.member,{}),installed=self._installed_view(x),context=a.contexts.get(x.member)) for x in actors):return False
            if any(a.paths.get(x.member)!=self._status.get(x.member,{}).get('transport',{}) for x in actors):return False
            a.state='CONNECTING';a.native_deadline=self.clock()+18;a.released=True
            return True

    def _snapshot_sources(self):
        with self._lock:providers=tuple(self._providers)
        # Providers must return only copied selections; no callback under our lock.
        rows=[];errors=0
        for provider in providers:
            try:rows.extend(tuple(provider()))
            except Exception:
                # Revoke the unavailable provider's scopes in this complete
                # snapshot. Other providers must retain their heartbeat.
                errors+=1
        desired={};owners={};conflicts=set()
        for row in rows:
            try:key,selections=row;hash(key);selections=tuple(selections)
            except Exception:errors+=1;continue
            try:
                actors=tuple(self.capture(selected) for selected in selections)
            except RelayUnavailable:
                # Keep the entire squad unpublished until every selected
                # owner has a current binding. A subset is a different party.
                continue
            if len(actors)<2:continue
            ids={a.member for a in actors}
            if len(actors)>4 or len(ids)!=len(actors) or len({a.channel for a in actors})!=1:
                conflicts.update(ids);continue
            if key in desired and desired[key]!=actors:
                conflicts.update(ids);conflicts.update(a.member for a in desired[key])
            for member in ids:
                if member in owners and owners[member]!=key:conflicts.add(member)
                owners[member]=key
            desired[key]=actors
        desired={key:actors for key,actors in desired.items() if not any(a.member in conflicts for a in actors)}
        with self._lock:self.source_errors+=errors
        return desired,conflicts

    def _read_status(self,members):
        # A bounded page prevents many logged-in solo users from making a
        # single status document exceed the private client's response cap.
        result=self.control.request('POST','/v1/control/status',{'member_ids':[]})
        if not _compatible_coordinator(result):
            raise RelayUnavailable('party relay coordinator protocol mismatch')
        result['sessions']=[]
        ordered=sorted(members)
        for offset in range(0,len(ordered),16):
            page=self.control.request('POST','/v1/control/status',{'member_ids':ordered[offset:offset+16]})
            if not _compatible_coordinator(page):
                raise RelayUnavailable('party relay coordinator protocol changed while reading status')
            if page['boot']!=result['boot'] or page['authority']['version']!=result['authority']['version']:
                raise RelayUnavailable('authority changed while reading status pages')
            result['sessions'].extend(page['sessions'])
        return result

    @staticmethod
    def _relay_loss_detail(actor,boot,current,conflicts,sessions,rejected,bound):
        # Fixed diagnostic vocabulary. Never include a login key, raw status,
        # account identifier or session/member number in the event stream.
        member=actor.member
        if member in conflicts:return 'source_conflict'
        if actor.boot!=boot:return 'boot_changed'
        if member not in current:
            if any(x.selection==actor.selection and x.binding()==actor.binding()
                   for x in current.values()):return 'member_replaced'
            return 'binding_unavailable'
        if current[member]!=actor:return 'actor_replaced'
        row=sessions.get(member)
        if row is None:return 'status_missing'
        if row.get('closed',True):return 'session_closed'
        if row.get('control_alive') is False:return 'control_expired'
        if row.get('connected') is not True:return 'session_disconnected'
        path=row.get('transport',{})
        if path.get('failed'):
            mode=path.get('mode')
            if mode=='udp':return 'udp_path_failed'
            if mode=='wss':return 'wss_path_failed'
            return 'path_failed'
        if member in rejected:return 'bind_rejected'
        if row.get('binding')!=actor.binding():return 'binding_mismatch'
        if bound.get(member)!=actor.binding():return 'binding_unconfirmed'
        return 'selection_changed'

    def _recovery_overlap(self,members):
        return any(a.state=='CONNECTED' and a.recovering and any(x.member in members for x in a.actors)
                   for a in self._attempts.values())

    @staticmethod
    def _native_identity(row):
        return tuple(row.get('native',{}).get(k) for k in
                     ('character_id','context_generation','socket','native_port'))

    def _combat_membership_stamp(self,a,source):
        # Metadata only. Never acquire gameplay locks beneath the control
        # lock, authorize traffic, or derive a room from a launcher report.
        # This changes only the removal deadline for a still-open Game TCP.
        try:
            # Preserve the same-TCP combat grace independently of login policy.
            import os
            if (getattr(self.server,'enable_combat_link_grace',False) is not True
                    and os.environ.get('NINETYUS_SAME_TCP_COMBAT_GRACE')!='1'):return ()
            p=self.server.normal_parties
            runs=p.runs
            first=a.actors[0].selection[0].session
            run=runs._current(first)
            if (not run or not run.active or run.failure or run.departed or run.move_intent
                    or run.move_waiters or run.cancel_attempts or source!=('ordinary',id(run.party))
                    or len(run.participants)!=len(a.actors)):return ()
            cycle=run.cycle
            conns={actor.selection[0] for actor in a.actors}
            if (not cycle.committed or cycle.preparing or cycle.loaded!=conns or cycle.projected!=conns
                    or {v.selection for v in run.participants}!={x.selection for x in a.actors}
                    or conns!={v[0] for v in run.party.members.values()}):return ()
            result=[]
            for actor in a.actors:
                conn=actor.selection[0]
                s=conn.session
                if (conn.client.fileno()<0 or runs._current(s) is not run or p._parties.get(id(s)) is not run.party
                        or (s.account_id,s.selected_character_id,s.selected_channel_id)!=(actor.account,actor.actor,actor.channel)
                        or not s.in_dungeon_run or not s.dungeon_finish_loading or s.in_dungeon_select
                        or s.dungeon_clear_phase!=0 or s.dungeon_death_pending or s.dungeon_card_auto_flip_armed
                        or run.generations.get(conn)!=s.dungeon_run_generation or s.selected_dungeon_id!=run.dungeon_id
                        or (s.dungeon_maze_index,s.dungeon_cell_x,s.dungeon_cell_y,s.dungeon_map_index)!=cycle.room):
                    return ()
                room=s.dungeon_room_states[cycle.room]
                if room['monsters'] is not s.dungeon_room_mons:return ()
                result.append((id(conn),id(room),s.dungeon_run_generation))
            if run.cycle is not cycle or not run.active:return ()
            boss=cycle.room[1:3]==(first.dungeon_boss_x,first.dungeon_boss_y)
            return (boss,id(run),run.ticket.run_id,id(cycle),cycle.room,run.party.revision,tuple(result))
        except (AttributeError,KeyError,IndexError,TypeError,RuntimeError,ValueError,OSError):
            return ()

    def _hold_membership(self,a,failed,source,now,status,sessions,current,game_selected):
        # Keep a game roster only. Detached members are never added to valid,
        # so their route is removed in this very snapshot, even during grace.
        if (not a.released or source is None or a.party_source!=source or len(failed)>1
                or not _compatible_coordinator(status)
                or a.recovering and (now>=a.recovery_until or not set(failed)<=set(a.recovering))):
            return False
        key=tuple(sorted(x.member for x in a.actors))
        prior=a.recovery_native
        if a.recovering and a.recovery_room and a.recovery_room!=self._combat_membership_stamp(a,source):
            self._rejoin_event('rejoin_room_changed')
            return False
        if not a.recovering:
            previous=self._relay_evidence.get(key)
            if (not failed or previous is None or not 0<=now-previous.at<=1.25
                    or previous.stamp[:3]!=(self._boot,a.scope,a.epoch)):
                return False
            before=self._status.get(failed[0],{})
            if not _compatible_edge(before) or before.get('control_alive') is not True:return False
            prior=self._native_identity(before)
        for actor in a.actors:
            m=actor.member
            row=sessions.get(m,{})
            if (m not in game_selected or current.get(m)!=actor or m in self._rejected
                    or self._bound.get(m)!=actor.binding() or row.get('binding')!=actor.binding()
                    or not _compatible_edge(row) or row.get('control_alive') is not True
                    or row.get('closed') is not False or row.get('transport',{}).get('failed')):
                return False
            if m in failed and row.get('connected') is not False:return False
            if m in failed or m in a.recovering:
                # Compare to the most recent proven room, not the generation
                # captured at the original invitation before map changes.
                if self._native_identity(row)!=prior:return False
        if not a.recovering:
            self._rejoin_event('rejoin_held')
            a.recovering=failed
            a.recovery_native=prior
            a.recovery_until=now+1.25
            a.recovery_room=self._combat_membership_stamp(a,source)
            if a.recovery_room:
                a.recovery_until=now+5.
                self._rejoin_event('rejoin_boss_held' if a.recovery_room[0] else 'rejoin_room_held')
            self._relay_evidence.pop(key,None)
        return True

    def _live_preflights(self,current,now):
        # Copy under the worker lock. Never take the game's party lock while
        # holding it. A newer invitation registered during the read always wins.
        with self._lock: prior=self._ordinary_preflight.copy()
        users=None
        if prior:
            try:users=self.server.normal_parties.ordinary_probe_users()
            except (AttributeError,RuntimeError):pass
        with self._lock:
            self._ordinary_preflight={m:v for m,v in self._ordinary_preflight.items()
                if v[1]>now and current.get(m)==v[0] and (users is None or prior.get(m) is not v
                    or id(v[0].selection[0]) in users)}
            self._probe_preflight={m:v for m,v in self._probe_preflight.items()
                if v[1]>now and current.get(m)==v[0]}
            return self._probe_preflight.keys() | self._ordinary_preflight.keys()

    def _town_hints(self,current,members,pending,sessions,groups,raid_actors,now):
        if now-self._published_at>1.25:
            self._town_since.clear()
            return []
        parties=getattr(self.server,'normal_parties',None)
        evidence=self._evidence_snapshot({m:current[m] for m in {r['id'] for r in members}},members,sessions)
        excluded=raid_actors|{row['id'] for row in pending}
        with self._lock:
            excluded.update(x.member for a in self._attempts.values()
                if a.state in ('PREPARING','READY','CONNECTING') or a.state=='CONNECTED' and a.recovering
                for x in a.actors)
        stable={};allowed=[]
        for group in groups:
            actors=tuple(sorted(group.actors,key=lambda x:x.member))
            key=tuple(a.member for a in actors)
            if len(key)<2 or key not in evidence or excluded.intersection(key):continue
            if any(self._published.get(m,{}).get('scope')!=group.scope
                    or self._published.get(m,{}).get('epoch')!=group.epoch
                    or sessions[m].get('peer_only') is not True or sessions[m].get('control_alive') is not True
                    or sessions[m].get('transport',{}).get('mode')!='wss'
                    or sessions[m]['transport'].get('scope')!=group.scope
                    or sessions[m]['transport'].get('epoch')!=group.epoch for m in key):continue
            try:town=parties.stable_town_stamp(actors)
            except Exception:continue
            if town is None:continue
            stamp=(town,evidence[key].stamp,tuple(sessions[m]['native']['context_generation'] for m in key))
            since,last=self._town_since.get(stamp,(now,now))
            if now-last>1.25:since=now
            stable[stamp]=(since,now)
            if now-since>=3 and len(allowed)+len(key)<=512:allowed.extend(key)
        self._town_since=stable
        return sorted(allowed)

    def scene_reason_counts(self):
        """Process-local sampled group decisions. No session, scope or timing data."""
        return self._scene_counts.copy()

    def _rejoin_event(self,kind):
        # Controller worker only. Publish immutable snapshots to Game pumps.
        counts=self._rejoin_counts.copy()
        counts[kind]=min(2147483647,counts.get(kind,0)+1)
        self._rejoin_counts=counts

    def party_diagnostic_counts(self):
        return {**self._scene_counts, **self._raid_probe_counts, **self._rejoin_counts}

    def _media_hints(self,current,members,pending,sessions,groups,sources,excluded,now,*,allow_wss=False,sample=None):
        # Never infer a safe scene from transport health or loading alone.
        stable={};town=[];rooms=[];wss=[]
        if not 0<=now-self._published_at<1.25:
            self._media_since.clear()
            if sample is not None:sample['publish_gap']+=len(groups)
            return town,rooms,wss
        evidence=self._evidence_snapshot({v['id']:current[v['id']] for v in members},members,sessions)
        excluded=excluded|{row['id'] for row in pending}
        for group in groups:
            try:
                actors=tuple(sorted(group.actors,key=lambda a:a.member))
                key=tuple(a.member for a in actors)
                source=sources.get(frozenset(actors))
                if source is None:
                    if sample is not None:sample['source_missing']+=1
                    continue
                if key not in evidence:
                    if sample is not None:sample['route_receipt']+=1
                    continue
                if excluded.intersection(key):
                    if sample is not None:sample['pending_or_prewarm']+=1
                    continue
                if any(self._published.get(m,{}).get('scope')!=group.scope
                        or self._published[m].get('epoch')!=group.epoch
                        or sessions[m].get('peer_only') is not True or sessions[m].get('control_alive') is not True
                        or sessions[m]['transport']['mode'] not in ('wss','udp')
                        or sessions[m]['transport']['revision']<=0 for m in key):
                    if sample is not None:sample['transport_changed']+=1
                    continue
                # This is the control leg only. The direct WSS pair and FIFO
                # must independently qualify at the receiver of this hint.
                ordered=allow_wss and all(sessions[m]['transport']['mode']=='wss' for m in key)
                denied=[] if sample is not None else None
                scene=stable_scene(self.server,actors,source,allow_wss=ordered,denied=denied)
                if scene is None:
                    if sample is not None:
                        reason=denied[0] if denied else 'scene_receipt'
                        if reason=='not_cleared' and not ordered:
                            reason='uncleared_no_ordered_control'
                        sample[reason]+=1
                    continue
                stamp=(source,scene,evidence[key].stamp,tuple((sessions[m]['native']['context_generation'],
                      sessions[m]['transport']['revision'],sessions[m]['transport']['mode']) for m in key))
                previous=self._media_since.get(stamp)
                if previous is None or not 0<=now-previous[1]<1.25:
                    since=now
                    phase=((1<<63) | (secrets.randbits(62)+1)) if scene[0]=='wss' else secrets.randbits(63)+1
                else:since,_,phase=previous
                stable[stamp]=(since,now,phase)
                if now-since<3:
                    if sample is not None:sample['stabilizing']+=1
                    continue
                if scene[0]=='town':town.extend(key)
                elif scene[0]=='room':rooms.extend({'member':m,'phase':phase} for m in key)
                elif scene[0]=='wss' and ordered:wss.extend({'member':m,'phase':phase} for m in key)
                if sample is not None:
                    sample[{'town':'hint_town','room':'hint_room','wss':'hint_combat'}[scene[0]]]+=1
            except Exception:
                if sample is not None:sample["group_snapshot"]+=1
                # The hint cannot abort the signed route update, even if a
                # source is concurrently departing or a receipt is absent.
                continue
        self._media_since=stable
        return sorted(town),sorted(rooms,key=lambda row:row['member']),sorted(wss,key=lambda row:row['member'])

    def _reserve_ordinary_fallback(self,attempt,ordinary):
        """Reserve a new generation before an expansion can retire its old route.

        Caller holds _lock. This is not a grant: this cycle still publishes
        the expanded roster only. A later cycle must independently validate
        the exact ordinary provider, selections, bindings and live sessions.
        Reserve before publication because a successful ACK can be lost.
        """
        if len(attempt.old_actors)<2:return
        original=frozenset(attempt.old_actors)
        if not original<frozenset(attempt.actors):return
        key=ordinary.get(original)
        group=self._groups.get(key)
        if key is None or group is None or frozenset(group.actors)!=original:return
        self._epoch+=1
        fallback=RelayGroup(group.actors,secrets.randbits(63)+1,self._epoch)
        self._groups[key]=fallback
        # A CONNECTED invitation normally overrides its provider's scope.
        # Retire both copies; never resurrect a retired/aborted invitation.
        for old in self._attempts.values():
            if (old.state=='CONNECTED' and not old.recovering
                    and old.party_source==key and frozenset(old.actors)==original):
                old.scope,old.epoch=fallback.scope,fallback.epoch

    def cycle(self):
        desired,conflicts=self._snapshot_sources()
        with self._lock:attempts=tuple(self._attempts.values())
        candidates=[a for rows in desired.values() for a in rows]
        directory=getattr(self.server,'native_game_connections',None)
        for selection in directory.chat_selections() if directory is not None else ():
            try:
                actor=self.capture(selection)
                candidates.append(actor)
            except RelayUnavailable:continue
        for attempt in attempts:
            if attempt.state in ('ABORTED','RETIRED'):continue
            for actor in attempt.actors:
                if self.current(actor):candidates.append(actor)
        current={}
        for actor in candidates:
            if actor.member in current and current[actor.member]!=actor:conflicts.add(actor.member)
            else:current[actor.member]=actor
        current={member:actor for member,actor in current.items() if member not in conflicts}
        desired={key:actors for key,actors in desired.items() if not any(a.member in conflicts for a in actors)}
        with self._lock:self.conflicted_members=tuple(sorted(conflicts))
        status=self._read_status(current)
        boot=status['boot'];authority=status['authority']
        sessions={row['member_id']:row for row in status['sessions']}
        with self._lock:
            if self._boot and boot!=self._boot:
                for a in self._attempts.values():
                    # Retired invitations have no cleanup owner. Never revive an
                    # old roster or revoke the same member's subsequent group.
                    if a.state=='RETIRED':continue
                    a.state='ABORTED';a.reason='relay_restarted'
                self._groups={};self._bound={};self._rejected={};self._published={};self._squad_views={};self._probe_preflight={};self._ordinary_preflight={};self._solo_since={}
            self._boot=boot;self._epoch=max(self._epoch,authority.get('max_epoch',0));self._version=max(self._version,authority['version'])
        # A dead/replaced edge cannot bind. Omit only that session instead of
        # repeatedly failing the global heartbeat for unrelated live teams.
        admissible={member for member,a in current.items() if a.boot==boot
            and _compatible_edge(sessions.get(member,{}))
            and sessions[member].get('control_alive') is True
            and not sessions.get(member,{}).get('closed',True)
            and not sessions.get(member,{}).get('transport',{}).get('failed',False)
            and sessions.get(member,{}).get('connected') is True
            and sessions[member].get('binding',{}).get('account_id')==a.account
            and sessions[member].get('binding',{}).get('login_instance')==a.login}
        self._rejected={member:token for member,token in self._rejected.items()
            if member in current and token==(boot,current[member].token)
            and sessions.get(member,{}).get('binding')!=current[member].binding()}
        changed=[a for a in current.values() if a.member in admissible
            and a.member not in self._rejected and self._bound.get(a.member)!=a.binding()]
        if changed:
            # Revoke the previous actor routes and obtain ACK before rebinding.
            removed={a.member for a in changed}
            # An unchanged lease excluded at this fence must not be restored
            # by the same snapshot with its now-retired epoch.
            admissible={m for m in admissible if m in removed
                or sessions[m].get('binding')==current[m].binding()}
            with self._lock:
                retained=[r for member,r in self._published.items() if member not in removed
                    and member in admissible]
                self._version+=1;version=self._version
            fence=self.control.publish(boot,version,retained,[])
            self._ack_views(fence,retained)
            for actor in changed:
                try:self.control.request('POST','/v1/control/bind',{'member_id':actor.member,'binding':actor.binding()})
                except RelayBindingRejected:
                    self._bound.pop(actor.member,None);self._rejected[actor.member]=(boot,actor.token)
                else:self._bound[actor.member]=actor.binding()
            before_bind=sessions
            status=self._read_status(current)
            if status['boot']!=boot:
                raise RelayUnavailable('relay authority changed during binding')
            sessions={r['member_id']:r for r in status['sessions']}
        now=self.clock()
        valid={member for member,a in current.items() if member in admissible
            and member not in self._rejected and self._bound.get(member)==a.binding()
            and _compatible_edge(sessions.get(member,{}))
            and sessions[member].get('connected') is True
            and not sessions[member].get('closed',True)
            and sessions[member].get('control_alive') is True
            and not sessions[member].get('transport',{}).get('failed',False)
            and sessions[member].get('binding')==a.binding() and self.current(a)}
        game_selected={a.member for a in candidates+[x for attempt in attempts for x in attempt.actors]
            if self._game_selected(a)}
        with self._lock:
            sources={frozenset(actors):key for key,actors in desired.items()}
            ordinary={frozenset(actors):key for key,actors in desired.items()
                if isinstance(key,tuple) and key and key[0]=='ordinary'}
            # Link-up may precede the first new native report. Keep only the
            # roster within the existing deadline; do not publish this actor,
            # extend grace, or churn the surviving subset's epoch while waiting.
            awaiting_native=set()
            for a in self._attempts.values():
                if (a.state!='CONNECTED' or not a.recovering
                        or not all(x.member in valid for x in a.actors)):
                    continue
                source=ordinary.get(frozenset(a.actors))
                if (self._hold_membership(a,(),source,now,status,sessions,current,game_selected)
                        and not all(self._native_context_ready(x,sessions[x.member]) for x in a.actors)):
                    awaiting_native.add(a.id)
                    valid.difference_update(a.recovering)
                    self._rejoin_event('rejoin_wait_native_cycle')
            for key,actors in tuple(desired.items()):
                actors=tuple(a for a in actors if a.member in valid)
                if len(actors)<2:desired.pop(key);continue
                prior=self._groups.get(key)
                if prior is None or prior.actors!=actors:
                    self._epoch+=1;prior=RelayGroup(actors,secrets.randbits(63)+1,self._epoch)
                desired[key]=prior
            self._groups=desired
            groups=list(desired.values());pending=[]
            for a in self._attempts.values():
                if a.id in awaiting_native:continue
                if a.state=='CONNECTED':
                    failed=tuple(x.member for x in a.actors if x.member not in valid and x.member in game_selected)
                    source=ordinary.get(frozenset(a.actors))
                    if a.recovering and source!=a.party_source and not failed:
                        a.state='RETIRED';continue
                    if failed or a.recovering:
                        hold=self._hold_membership(a,failed,source,now,status,sessions,current,game_selected)
                        if hold and failed:continue
                        if a.recovering and not failed:
                            restored=hold and all(self._native_context_ready(x,sessions.get(x.member,{}))
                                for x in a.actors)
                            if restored:
                                # A removed epoch is tombstoned. Reuse only the
                                # new full-roster generation allocated above.
                                fresh=desired[source]
                                a.scope,a.epoch=fresh.scope,fresh.epoch
                                self._rejoin_event('rejoin_restored')
                                if a.recovery_room:
                                    self._rejoin_event('rejoin_boss_restored' if a.recovery_room[0] else 'rejoin_room_restored')
                                    a.recovery_room=()
                                a.recovering=();a.recovery_until=0;a.recovery_native=();a.paths={}
                            else:
                                failed=a.recovering
                    if source is not None:a.party_source=source
                    if failed:
                        # Record the status which actually excluded this actor,
                        # not the later snapshot after re-binding a different edge.
                        a.failure_details=tuple('rejoin_expired' if a.recovering and now>=a.recovery_until
                            else 'rejoin_context_changed' if a.recovering and x.member in valid
                            else self._relay_loss_detail(x,boot,current,conflicts,
                            before_bind if changed and x.member not in admissible else sessions,
                            self._rejected,self._bound) for x in a.actors if x.member in failed)
                        if a.recovering:
                            self._rejoin_event('rejoin_expired' if now>=a.recovery_until else 'rejoin_rejected')
                        a.state='ABORTED';a.reason='authoritative_source_conflict' if conflicts.intersection(failed) else 'authenticated_relay_session_lost';a.failed_members=failed
                if a.state=='CONNECTED' and not any(set(g.actors)==set(a.actors) for g in groups):
                    a.state='RETIRED'
                if a.state=='RETIRED':continue
                if a.state in ('PREPARING','READY') and now>=a.deadline:a.state='ABORTED';a.reason='prepare_timeout'
                if a.state=='CONNECTING' and now>=a.native_deadline:a.state='ABORTED';a.reason='native_cleanup_watchdog'
                if a.state in ('PREPARING','READY','CONNECTING') and any(x.member not in valid for x in a.actors):a.state='ABORTED';a.reason='actual_game_selection_changed'
                if a.state=='ABORTED':
                    if not any(x.member in game_selected for x in a.actors):a.cleanup_done=True
                    # Post-release cleanup removes the joiner on the owning pump;
                    # until then it must not remain authorized by the old roster.
                    if a.released and not a.cleanup_done:
                        new=set(a.failed_members) or ({x.member for x in a.actors}-{x.member for x in a.old_actors})
                        # A replacement launcher member can refer to the very
                        # same game selection. Never publish that successor
                        # from the stale roster while cleanup is still pending.
                        blocked={x.token for x in a.actors if x.member in new}
                        groups=[RelayGroup(tuple(x for x in g.actors if x.member not in new
                            and x.token not in blocked),g.scope,g.epoch) for g in groups]
                    continue
                ids={x.member for x in a.actors}
                overlap=[g for g in groups if ids.intersection(x.member for x in g.actors)]
                if any(not {x.member for x in g.actors}.issubset(ids) for g in overlap):a.state='ABORTED';a.reason='party_membership_changed';continue
                ready=all(self._native_ready(x,sessions.get(x.member,{})) for x in a.actors)
                if a.state=='PREPARING' and not a.activated and ready and not self._waiting_for_udp(a,sessions,now):
                    # Adopt a fresh epoch after reading relay tombstones.
                    self._epoch+=1;a.epoch=self._epoch;a.activated=True
                    self._reserve_ordinary_fallback(a,ordinary)
                    a.contexts={x.member:sessions[x.member]['native']['context_generation'] for x in a.actors}
                if a.activated and a.state in ('PREPARING','READY','CONNECTING','CONNECTED'):
                    if a.state in ('READY','CONNECTING') and any(a.paths.get(x.member)!=sessions.get(x.member,{}).get('transport',{}) for x in a.actors):
                        a.state='ABORTED';a.reason='attempt_transport_changed';continue
                    if a.state!='CONNECTED' and any(
                            not self._native_ready(x, sessions.get(x.member, {}), context=a.contexts.get(x.member))
                            and not self._awaiting_initial_wss_proof(a, x, sessions.get(x.member, {}))
                            for x in a.actors):
                        a.state='ABORTED';a.reason='native_context_or_capability_changed';continue
                    groups=[g for g in groups if not ids.intersection(x.member for x in g.actors)]
                    groups.append(RelayGroup(a.actors,a.scope,a.epoch))
                elif a.state=='PREPARING':
                    pending.extend({'id':x.member,'scope':a.scope,'epoch':a.epoch,'active':False} for x in a.actors)
            members=[]
            for group in groups:
                if len(group.actors)<2:continue
                members.extend({'id':x.member,'scope':group.scope,'epoch':group.epoch,'active':True} for x in group.actors)
            members.sort(key=lambda r:r['id']);pending.sort(key=lambda r:r['id'])
            self._version+=1;version=self._version
        # Sample complete groups once per second at most. Only a successful
        # publish contributes. No writes, retries or callbacks on the heartbeat.
        sample=probe_sample=None
        if (groups or valid) and now>=self._next_scene_sample:
            self._next_scene_sample=now+1
            if groups:sample=Counter()
            if valid:probe_sample=Counter()
        if status.get('idle_probe_v1') is True:
            raid=getattr(self.server,'raid_service',None)
            raid_members = set();raid_actors=set()
            busy={r['id'] for r in members+pending}
            preflight=valid & self._live_preflights(current,now)
            stable={}
            with self._lock:
                transitioning={actor.member for item in self._attempts.values()
                    if item.state in ('PREPARING','READY','CONNECTING') or item.recovering
                    for actor in item.actors}
            if raid is not None:
                preflight.update(raid_preflight(raid,current,valid))
                for member in valid:
                    actor = current[member]
                    entry = raid.current(actor.actor)
                    if entry is not None:raid_actors.add(member)
                    if entry is not None and self._raid_needs_prewarm(entry, actor.selection[0].session):
                        row=sessions.get(member,{})
                        stamp=None
                        if (member not in busy and member not in preflight and member not in transitioning
                                and status.get('direct_party_peer_only') is True
                                and row.get('peer_only') is True and row.get('control_alive') is True
                                and row.get('connected') is True and not row.get('closed')
                                and not row.get('transport',{}).get('scope')
                                and not row.get('transport',{}).get('failed')
                                and row.get('binding')==actor.binding()):
                            stamp=(detached_room(raid,entry,actor)
                                if getattr(actor.selection[0].session,'in_dungeon_run',False)
                                else detached_town(raid,entry,actor))
                        if stamp is not None:
                            key=(member,stamp)
                            since,last=self._solo_since.get(key,(now,now))
                            if not 0<=now-last<=1.25:since=now
                            stable[key]=(since,now)
                            if now-since>=3:
                                if probe_sample is not None:
                                    probe_sample['raid_sleep_town' if stamp[0]=='detached_town' else 'raid_sleep_room']+=1
                                continue
                        raid_members.add(member)
                        if probe_sample is not None:
                            if member in busy:label='raid_busy'
                            elif member in preflight or member in transitioning:label='raid_preflight'
                            elif stamp is not None:label='raid_stabilizing'
                            else:label='raid_warm_requested'
                            probe_sample[label]+=1
                    elif entry is not None and probe_sample is not None:
                        probe_sample['raid_no_battle_demand']+=1
            self._solo_since=stable
            # Active and preparing paths already demand full proof. They
            # cannot consume the limited warm-up slots or spill into idle.
            warm=sorted((raid_members | preflight) - busy)
            policy={'established_udp_budget':True} if status.get('established_udp_budget_v1') is True else {}
            if status.get('peer_town_upgrade_v1') is True and status.get('direct_party_peer_only') is True:
                if status.get('peer_media_gate_v1') is True:
                    self._town_since.clear()
                    allow_wss=status.get('peer_wss_batch_v1') is True
                    town,rooms,wss=self._media_hints(current,members,pending,sessions,groups,sources,
                                                  transitioning|preflight,now,allow_wss=allow_wss,sample=sample)
                    if allow_wss:policy['peer_wss_members']=wss
                    policy.update(peer_room_members=rooms,peer_batch_members=town)
                    if (status.get('peer_udp_source_v1') is True and (rooms or wss)
                            and os.environ.get('NINETYUS_ROOM_SOURCE')=='1'):
                        policy['peer_udp_source']=True
                else:
                    self._media_since.clear()
                    town=self._town_hints(current,members,pending,sessions,groups,raid_actors,now)
                if town:policy['peer_town_members']=town
            else:self._town_since.clear();self._media_since.clear()
            ack=self.control.publish(boot,version,members,pending,warm_probe_members=warm[:512],**policy)
        else:
            self._town_since.clear();self._media_since.clear();self._solo_since.clear()
            ack=self.control.publish(boot,version,members,pending)
        views=self._ack_views(ack,members)
        with self._lock:
            if self._view and self._view!=ack['route_view']:
                # Count unchanged squads once per global transition. Do not
                # persist identities, route numbers, or raw client reports.
                prior={};updated={}
                for row in self._published.values():
                    prior.setdefault((row['scope'],row['epoch']),set()).add(row['id'])
                for row in members:
                    updated.setdefault((row['scope'],row['epoch']),set()).add(row['id'])
                for key,ids in updated.items():
                    if prior.get(key)==ids and len(ids)>1:
                        stable=all(views.get(i,ack['route_view'])==
                                   self._squad_views.get(i,self._view) for i in ids)
                        self._rejoin_event('unchanged_squad_kept' if stable else 'unchanged_squad_reinstalled')
            self._squad_views=views
            self._published={r['id']:r for r in members};self._published_at=self.clock();self._view=ack['route_view']
            active={member:a for member,a in current.items() if member in valid}
            proof=self._evidence_snapshot(active,members,sessions)
            for ids,previous in self._relay_evidence.items():
                if len(ids)<2 or ids in proof:continue
                if all(i in self._published and
                       (self._published[i]['scope'],self._published[i]['epoch'])==previous.stamp[1:3]
                       for i in ids):
                    self._rejoin_event('active_squad_proof_lost')
            self._status=sessions;self._status_at=self.clock()
            self._relay_evidence=proof
            for a in self._attempts.values():
                if a.state=='ABORTED':
                    a.revoke_acked=not any(r['scope']==a.scope and r['epoch']==a.epoch for r in members)
                if not a.activated or a.state not in ('PREPARING','READY','CONNECTING'):continue
                installed=all(self._native_ready(x,sessions.get(x.member,{}),installed=self._installed_view(x),context=a.contexts.get(x.member)) for x in a.actors)
                if a.state=='PREPARING' and installed:
                    a.state='READY';a.view=self._installed_view(a.actors[0])
                    a.paths={x.member:dict(sessions[x.member].get('transport',{})) for x in a.actors}
                if a.state=='CONNECTING' and installed:
                    connected=True
                    for actor in a.actors:
                        peers={p['key']:p for p in (sessions[actor.member]['native'].get('peers') or ())}
                        for other in a.actors:
                            if other is not actor and not (peers.get(other.key,{}).get('state')==0 and peers[other.key].get('incoming_confirmed') is True):connected=False
                    if connected:a.state='CONNECTED'
            self._prune_attempts(self.clock())
        if sample is not None:
            if not sample:sample['gate_disabled']+=len(groups)
            counts=self._scene_counts.copy()
            for reason,n in sample.items():
                counts[reason]=min(2147483647,counts.get(reason,0)+n)
            self._scene_counts=counts
        if probe_sample:
            counts=self._raid_probe_counts.copy()
            for reason,n in probe_sample.items():
                counts[reason]=min(2147483647,counts.get(reason,0)+n)
            self._raid_probe_counts=counts

    def notify_squad_invitation(self):
        self._wake.set()

    def start(self):
        if self._thread is not None:raise RuntimeError('relay authority already started')
        def run():
            while not self._stopped.is_set():
                try:self.cycle()
                except Exception as exc:
                    # Do not renew cached authority on any source/control failure.
                    # DLL lease and relay heartbeat expire independently.
                    with self._lock:self.last_error=type(exc).__name__;self.control_failures+=1
                self._wake.wait(.2);self._wake.clear()
        self._thread=threading.Thread(target=run,name='party-relay-authority',daemon=True);self._thread.start()

    def stop(self):
        self._stopped.set();self._wake.set()
        if self._thread is not None:self._thread.join(2)
