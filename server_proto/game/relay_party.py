"""Original ordinary-party handlers behind authenticated relay preparation.

The controller performs HTTPS on its worker. Actor projection is warmed on the
original Game pump before taking the party lock; all original TCP messages are
still sent only by the owning Game connection thread.
"""
import struct,threading
from game.normal_party import NormalParties
from game.raid.runtime import RaidError
from login.party_relay_client import RelayUnavailable
from game.party_relay_controller import RelayController, RelayWarming
from game.normal_party_udp import UdpUnavailable
from game.normal_party_run import NormalPartyRuns

class RelayedRuns(NormalPartyRuns):
    def _start(self,body,session):
        dispatch=self.parties._dispatch
        previous=getattr(dispatch,'require_connected',False)
        dispatch.require_connected=True
        try:return super()._start(body,session)
        finally:dispatch.require_connected=previous

class RelayedParties(NormalParties):
    def __init__(self,server,controller):
        super().__init__(server)
        self.controller=controller;self._accepted={};self._profile_lock=threading.RLock();self._profiles={}
        self._dispatch=threading.local()
        self.runs=RelayedRuns(self)
        self._town_returns={}
        self._diagnostic_next=0
        self._diagnostic_lock=threading.Lock()
        self._diagnostic_last={}
        controller.add_provider(self.source_groups)

    def _flush_exit_events(self):
        # Called from the existing post-pump hook outside party mutation.
        # Never perform log I/O on the route authority worker or hold its lock.
        if getattr(self._lock,'_is_owned',lambda:True)():return
        super()._flush_exit_events()
        try:
            now=self.controller.clock()
            if now<self._diagnostic_next or not self._diagnostic_lock.acquire(False):return
            try:
                if now<self._diagnostic_next:return
                self._diagnostic_next=now+60
                counts=self.controller.party_diagnostic_counts()
                if not counts or counts==self._diagnostic_last:return
                line='[PartyHealth] cumulative=1 '+' '.join(
                    '%s=%d'%(k,counts[k]) for k in sorted(counts))
            finally:self._diagnostic_lock.release()
            self.server.log(line)
            self._diagnostic_last=counts
        except Exception:
            # Optional telemetry cannot close a live Game connection.
            return

    def note_town_reset(self,session,client):
        # Compatibility entry point. A closed game session leaves the party.
        return None

    def _town_return_offer(self,owner):
        # Discard stale invitations without replaying them on a fresh login.
        with self._lock:
            self._town_returns.pop(owner[2],None)

    def source_groups(self):
        with self._lock:
            if getattr(self,'_room_claims',None):
                for key,row in tuple(self._room_claims.items()):
                    if row.stage=='saved' and self.clock()>=row.expires:self._room_claims.pop(key,None)
            groups=[]
            for party in {id(p):p for p in self._parties.values()}.values():
                members=tuple(party.members.values())
                if len(members)<2:continue
                try:enabled=self.controller.rollout.group(s[2] for s in members)
                except RelayUnavailable:continue # Invalid mixed membership gets no relay authority.
                if enabled:groups.append((('ordinary',id(party)),members))
            return tuple(groups)

    def ordinary_probe_users(self):
        # The game pump holds this same lock while converting a deferred
        # request into an invitation. The worker must never wait for it.
        if not self._lock.acquire(blocking=False):return None
        try:
            viewers=set()
            for wait in self.udp.pending.values():
                if wait.relay and wait.expires>self.clock():
                    viewers.update(id(s[0]) for s in wait.selections)
            for invite in self._invites.values():
                if invite.expires>self.clock():
                    viewers.update((id(invite.sender[0]),id(invite.recipient[0])))
                    if invite.party is not None:
                        viewers.update(id(s[0]) for s in invite.party.members.values())
            return viewers
        finally:self._lock.release()

    def stable_town_stamp(self,actors):
        # A short game-side snapshot. Never call HTTP or acquire the
        # controller lock here. Missing transition information denies hints.
        from game.town_social import scope,position
        with self._lock:
            selections=tuple(a.selection for a in actors)
            sessions=tuple(s[0].session for s in selections)
            party=self._parties.get(id(sessions[0]))
            if (party is None or set(party.members.values())!=set(selections)
                    or party.host_pending or party.peer_refresh_pending
                    or any(self._parties.get(id(s)) is not party for s in sessions)
                    or any(id(s) in queue for s in sessions for queue in
                           (self.returns.pending,self.returns.jobs,self.returns.waiting))
                    or any(inv.party is party for inv in self._invites.values())):
                return None
            place=None;positions=[]
            for actor,s in zip(actors,sessions):
                if (getattr(s,'enter_seria_settled',None) is not True
                        or getattr(s,'enter_game_pending',None) is not False
                        or getattr(s,'enter_seria_in_progress',None) is not False
                        or getattr(s,'dungeon_select_active',None) is not False
                        or getattr(s,'in_dungeon_run',None) is not False
                        or getattr(s,'in_dungeon_select',None) is not False
                        or getattr(s,'dungeon_clear_phase',None)!=0):
                    return None
                location=scope(s)
                if (location is None or location[0]!=actor.channel
                        or any(type(getattr(s,k,None)) is not int for k in
                               ('cur_pos_x','cur_pos_y','cur_direction','dungeon_run_generation'))
                        or (place is not None and place!=location)):
                    return None
                place=location
                positions.append((position(s),s.dungeon_run_generation))
            return id(party),party.revision,place,tuple(positions)

    def _relay_mode(self,selections):
        try:return self.controller.rollout.group(s[2] for s in selections)
        except RelayUnavailable as exc:raise RaidError(str(exc)) from None

    def _owner(self,session,*,town):
        cached=getattr(self._dispatch,'owner',None)
        if town and cached is not None and cached[0].session is session:
            if not self._live(cached) or getattr(session,'in_dungeon_run',False) or getattr(session,'in_dungeon_select',False) or not getattr(session,'enter_seria_settled',False):
                raise RaidError('ordinary party town selection changed')
            return cached
        return super()._owner(session,town=town)

    def handle(self,opcode,body,session):
        # The existing ownership query runs before the global party lock.
        owner=super()._owner(session,town=opcode!=13)
        self._dispatch.owner=owner
        try:
            if (opcode==12 and self.controller.rollout.contains(owner[2])
                    and self._idle_private_room(owner)):
                self._try_warm_profile(owner)
            return super().handle(opcode,body,session)
        finally:
            self._dispatch.owner=None

    def _unrelated_solo(self,session):
        # A different team's invitations and accepted connections must not
        # trigger profile/database work for an unrelated solo client.
        with self._lock:
            if getattr(session,'_room_offer',None):return False
            if id(session) in self._parties:return False
            if any(i.sender[0].session is session or i.recipient[0].session is session
                   for i in self._invites.values()):return False
            if any(s[0].session is session for row in self._accepted.values()
                   for s in row['members']):return False
            return not any(s[0].session is session for wait in self.udp.pending.values()
                           for s in wait.selections)

    def _idle_private_room(self,owner):
        session=owner[0].session
        if (getattr(session,'cur_area_id',None)!=0
                or not getattr(session,'enter_seria_settled',False)
                or getattr(session,'in_dungeon_run',False)
                or getattr(session,'in_dungeon_select',False)):
            return False
        return self._unrelated_solo(session)

    def _solo_dungeon(self, session):
        if not (getattr(session, 'in_dungeon_run', False)
                or getattr(session, 'in_dungeon_select', False)):
            return False
        return self._unrelated_solo(session)

    def _try_warm_profile(self,owner):
        try:
            self._warm_profile(owner)
        except Exception:
            pass  # No readiness is granted from a failed projection.

    def _warm_profile(self,owner):
        from game.town_social import service_for
        from game.character.native_profile_projection import userinfo0_projection
        from game.character.payloads import build_userinfo_subtype0_min
        now=self.clock()
        with self._profile_lock:
            row=self._profiles.get(owner)
            if row is not None and now-row[0]<.5:return
        social=service_for(self.server)
        body=social.cached_actor_body(owner)
        if body is None:
            # The relay only consumes the stamped character ID and vitality.
            # Read the selected character without maintaining the account roster.
            record=self.server._repo().get_character_combat_projection(owner[4])
            if record is None or record.account_id!=owner[2]:
                raise RaidError('relay actor is not owned by its authenticated account')
            body=build_userinfo_subtype0_min(record)
        projection=userinfo0_projection(body)
        if projection is None or projection.character_id!=owner[4] or not 0<=projection.weakness<=100:
            raise RaidError('actual public actor projection unavailable')
        with self._profile_lock:
            self._profiles={key:value for key,value in self._profiles.items() if now-value[0]<3}
            if len(self._profiles)>=1024 and owner not in self._profiles:raise RaidError('relay profile cache capacity')
            self._profiles[owner]=(now,projection.weakness)

    def _peer_addresses(self,selections):
        from game.raid.native_network_protocol import PeerAddress,encode_peer_addresses
        from game.raid.native_udp import native_ipv4_word
        selected=tuple(selections)
        if not self._relay_mode(selected):return super()._peer_addresses(selected)
        try:
            if getattr(self._dispatch,'require_connected',False) and len(selected)>1:self.controller.group_proof(selected)
            endpoints=self.controller.endpoints(selected,invitation=getattr(self._dispatch,'invitation',False),ordinary=True)
        except RelayWarming as exc:
            raise UdpUnavailable(selected, str(exc), relay=True) from None
        except RelayUnavailable as exc:raise RaidError(str(exc)) from None
        peers=[];now=self.clock()
        with self._profile_lock:
            for selection,(actor,ip,port) in zip(selected,endpoints):
                profile=self._profiles.get(selection)
                if profile is None or now-profile[0]>2:
                    if getattr(self._dispatch, 'invitation', False):
                        raise UdpUnavailable(selected, f'relay awaits fresh profile cid={selection[4]}', relay=True)
                    raise RaidError('relay awaits fresh public actor profile')
                address=native_ipv4_word(ip)
                # Conservative native payload budget. RLV2 separately fragments
                # opaque native datagrams up to8192 at the measured outer MTU.
                peers.append(PeerAddress(actor.actor,address,address,port,actor.key,3,512,profile[1]))
        return encode_peer_addresses(peers)

    def _invite_ready(self,owner,body,*,expected=None):
        self._dispatch.invitation=True
        try:
            result=super()._invite_ready(owner,body,expected=expected)
            # The owner pump may still have a previous decline queued. 0008
            # has no request generation. Retire only a matching unposted
            # reply after the new 0007 is successfully registered.
            target,mode=struct.unpack_from('<HB',body)
            if mode==0:
                queue=self._queues.get(owner[0])
                if queue:
                    prefix=struct.pack('<HB',target,mode)
                    remaining=[row for row in queue if not (row[0]==owner
                        and row[1:3]==(0,8) and row[4] is None and row[5] is None
                        and len(row[3])==7 and row[3][:3]==prefix)]
                    if len(remaining)!=len(queue):
                        queue[:]=remaining
                        self._invite_event('queued_decline_superseded')
            return result
        finally:self._dispatch.invitation=False

    def _invite_event(self,outcome):
        # Fixed outcomes only. Reuse the bounded queue drained outside the
        # party lock, with a distinct tag so this is never counted as a leave.
        self._party_exit_events.append('[PartyInvite] stage=accept result='+outcome)

    def _accept(self,owner,body):
        if getattr(owner[0].session,'_room_offer',None):
            from game.party_reentry import answer
            return answer(self.server,owner[0].session,body)
        if not self.controller.rollout.contains(owner[2]):return super()._accept(owner,body)
        cid,mode,value=struct.unpack('<HBI',self._fixed(body,7))
        if value!=0:return super()._accept(owner,body)
        invite=self._invites.get(owner[0])
        if invite is None:
            for row in self._accepted.values():
                if row['owner']==owner and row['body']==body:return [],'relay accept already consumed'
            raise RaidError('relay accept has no delivered invitation')
        if invite.recipient!=owner or invite.sender[4]!=cid or invite.mode!=mode or not invite.delivered or self.clock()>=invite.expires:
            raise RaidError('relay accept has no delivered current invitation')
        claim=getattr(invite,'_town_return',None)
        if claim is not None:
            self._cancel_invite(invite)
            raise RaidError('town return offer expired')
        # Consume only an exact, delivered answer. A rejected preparation
        # must complete the original sender's request (normal C000B behavior).
        try:
            self._peer(owner,cid)
            party=self.current(invite.leader[0].session)
            if party is not invite.party:raise RaidError('invited party changed before preparation')
            old=tuple(party.members.values()) if party is not None else (invite.leader,)
            selections=old+(invite.joiner,)
            try:identity=self.controller.begin(selections,old)
            except RelayUnavailable as exc:raise RaidError(str(exc)) from None
        except (RaidError,ValueError):
            self._invite_event('rejected_before_begin')
            self._cancel_invite(invite)
            raise
        self._invites.pop(owner[0],None)
        self._accepted[identity]={'owner':owner,'invite':invite,'body':bytes(body),'members':selections,'failed':False,'released':False}
        return [],'relay preparing before original native trigger'

    def _remove(self,selection,**kwargs):
        if self.controller.rollout.contains(selection[2]) and selection not in getattr(self._dispatch,'committing',()):self.controller.cancel_selection(selection,'party_leave_kick_or_selection_change')
        previous=self._parties.get(id(selection[0].session))
        session=selection[0].session
        if getattr(session,'_ordinary_reset_mark',None) is not None:
            session._ordinary_reset_mark=None
        self._town_returns.pop(selection[2],None)
        was_leader=previous is not None and previous.owner==selection
        result=super()._remove(selection,**kwargs)
        if (was_leader and previous.members and previous.owner!=selection
                and self._parties.get(id(previous.owner[0].session)) is previous):
            self._note_exit(previous.owner,'host_change','successor')
        if previous is not None and self._parties.get(id(selection[0].session)) is not previous:
            for row in self._accepted.values():
                if row.get('released_party') is previous and selection in row['members']:
                    row.setdefault('departed',set()).add(selection)
        self.controller._wake.set();return result

    def _superseded_accept(self,identity,invite):
        # S0/0008 has no invitation generation. Do not let late failure
        # notices close an unrelated prompt for the same target.
        if invite.recipient[0] in self._invites:return True
        newer=False
        for other,r in self._accepted.items():
            if other==identity:
                newer=True
            elif newer and not r['failed'] and r['invite'].recipient[0] is invite.recipient[0]:
                return True
        return any(wait.opcode==10 and invite.recipient in wait.selections
                   for wait in self.udp.pending.values())

    def _notify_accept_abort(self,identity,invite,released):
        if self._superseded_accept(identity,invite):
            self._invite_event('superseded')
            return
        if self._live(invite.sender) and len(self._current_queue(invite.sender))<128:
            if not released and invite.mode==0:
                # As in NormalParties._cancel_invite: S0/0008 completes
                # mode0. A generic chat line cannot finish the request.
                self._queue(invite.sender,0,8,struct.pack('<HBI',invite.recipient[4],0,1))
                self._invite_event('native_cancel_queued')
            else:
                name=b'System';message=b'Party invitation cancelled. Please invite again.'
                notice=bytes((0,0))+struct.pack('<I',len(name))+name+b'\0'+struct.pack('<I',len(message))+message
                self._queue(invite.sender,0,0x41,notice)
        else:
            self._invite_event('sender_unavailable_or_full')
        if self._live(invite.recipient) and len(self._current_queue(invite.recipient))<128:
            self._queue(invite.recipient,1,11,b'\x00\x13'+bytes([invite.mode]))

    def _advance(self,owner):
        packets=[]
        with self._lock:
            for identity,row in tuple(self._accepted.items()):
                state=self.controller.state(identity)
                claim=getattr(row['invite'],'_town_return',None)
                if claim is not None and state['state'] in ('PREPARING','READY'):
                    self.controller.cancel(identity,'party_membership_changed')
                    continue
                if state['state']=='RETIRED' or (state['state']=='ABORTED' and row['failed']):
                    self._accepted.pop(identity,None);continue
                if state['state']=='ABORTED' and not any(self._live(s) for s in row['members']):
                    self.controller.cleanup_completed(identity);self._accepted.pop(identity,None);continue
                if state['state']=='ABORTED' and state['revoke_acked'] and not row['failed'] and owner in row['members']:
                    row['failed']=True;invite=row['invite']
                    reason=state.get('reason')
                    if reason not in ('prepare_timeout','native_cleanup_watchdog',
                            'actual_game_selection_changed','party_membership_changed',
                            'native_context_or_capability_changed','attempt_transport_changed',
                            'authenticated_relay_session_lost','authoritative_source_conflict',
                            'relay_restarted','party_leave_kick_or_selection_change',
                            'original_accept_commit_failed'):
                        reason='other'
                    if row['released']:
                        targets=self.controller.cleanup_selections(identity) or (invite.joiner,)
                        # A late revocation ACK for an old invitation cannot
                        # evict the same selection from a different party.
                        original_party=row.get('released_party')
                        indexed=[(index,target) for index,target in enumerate(targets)
                            if target not in row.get('departed',()) and
                            (original_party is None or self._parties.get(id(target[0].session)) is original_party)]
                        if not indexed:
                            self._note_exit(invite.joiner,'relay_stale','party_changed')
                            self.controller.cleanup_completed(identity);self._accepted.pop(identity,None)
                            continue
                    self._note_exit(invite.joiner,
                        'relay_abort_released' if row['released'] else 'relay_abort_pending', reason)
                    if row['released']:
                        self._dispatch.committing=row['members']
                        try:
                            details=state.get('failure_details',())
                            for index,target in indexed:
                                if index<len(details):
                                    self._note_exit(target,'relay_loss',details[index])
                                self._remove(target,refresh_peers=False,exit_reason='relay_cleanup')
                        finally:self._dispatch.committing=()
                    self.controller.cleanup_completed(identity)
                    self._notify_accept_abort(identity,invite,row['released'])
                    self._accepted.pop(identity,None)
                elif row['owner']==owner and state['state']=='READY' and self.controller.release(identity,row['members']):
                    cid,mode,value=struct.unpack('<HBI',self._fixed(row['body'],7))
                    self._dispatch.committing=row['members']
                    try:
                        original,_=super()._accept_current(owner,cid,mode,value,row['invite'])
                        row['released_party']=self._parties.get(id(row['invite'].joiner[0].session))
                        row['released']=True;packets.extend(original)
                        if claim is not None:self._note_exit(owner,'town_return','accepted')
                    except Exception:
                        self.controller.cancel(identity,'original_accept_commit_failed');raise
                    finally:self._dispatch.committing=()
        return packets

    def forget(self,session):
        pending=getattr(session,'_pending_room',None) or getattr(session,'_room_offer',None)
        if pending:
            from game.party_reentry import close
            close(pending)
        super().forget(session)
        with self._lock:
            account=getattr(session,'account_id',None)
            claim=self._town_returns.get(account)
            if claim and getattr(session,'login_session_id',None)!=claim['previous']:
                self._town_returns.pop(account,None)
            for identity,row in tuple(self._accepted.items()):
                if all(s[0].session is session or not self._live(s) for s in row['members']):
                    self.controller.cleanup_completed(identity);self._accepted.pop(identity,None)

    def pump(self,session,client):
        try:owner=self._owner(session,town=False)
        except RaidError:return
        if owner[0].client is not client:raise RaidError('relay pump socket ownership mismatch')
        if self.controller.rollout.contains(owner[2]):
            # A solo dungeon cannot start an ordinary-party invitation. Avoid
            # rebuilding its town profile and maintaining the entire roster.
            if not self._idle_private_room(owner) and not self._solo_dungeon(session):
                self._try_warm_profile(owner)
            for packet in self._advance(owner):
                if not self._live(owner):return
                client.sendall(packet)
        return super().pump(session,client)

def install(server,control):
    if getattr(server,'normal_parties',None) is not None:raise RuntimeError('ordinary party service already owns active state')
    controller=RelayController(server,control)
    parties=RelayedParties(server,controller);server.normal_parties=parties
    server.party_relay_controller=controller;controller.start()
    return controller
