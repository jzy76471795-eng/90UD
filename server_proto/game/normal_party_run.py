"""Owned ordinary-party scenes; handlers and sends run only on each owner thread.

Metadata locks never enclose admission, inventory, profile factories or socket
I/O. Public world identities are shared; progression and loot remain private.
"""
from contextlib import contextmanager
from copy import deepcopy
from dataclasses import dataclass, field
from os import getenv
from threading import RLock, local
from time import monotonic
from uuid import uuid4
import struct

from game.game_wire import parse_game_header
from game.raid.dungeon_adapter import OwnerIdentity
from game.raid.runtime import RaidError
from game.raid.shared_world import SharedRunWorld


def _packet_key(packet):
    h = parse_game_header(packet[:0x10])
    return h.flag_or_magic & 255, h.opcode & 65535


@dataclass(frozen=True)
class Participant:
    selection: tuple
    slot: int
    character_id: int
    account_id: int
    identity: OwnerIdentity

    @property
    def session(self):
        return self.selection[0].session


@dataclass(frozen=True)
class Ticket:
    run_id: str
    dungeon_id: int
    participants: tuple


@dataclass(eq=False)
class Cycle:
    kind: str
    body: bytes
    expires: float
    prepared: dict = field(default_factory=dict)
    preparing: set = field(default_factory=set)
    staged: set = field(default_factory=set)
    sent: set = field(default_factory=set)
    loading_tails: dict = field(default_factory=dict)
    loaded: set = field(default_factory=set)
    profiles: dict = field(default_factory=dict)
    projected: set = field(default_factory=set)
    room: object = None
    committed: bool = False
    first: object = None
    previous: object = None
    queued_at: float = field(default_factory=monotonic)
    life_revisions: dict = field(default_factory=dict)
    member_life_reports: dict = field(default_factory=dict)
    loading_timing: dict = field(default_factory=dict)


@dataclass(eq=False)
class Run:
    party: object
    participants: tuple
    dungeon_id: int
    world: object
    ticket: Ticket
    cycle: Cycle
    generations: dict = field(default_factory=dict)
    room_definitions: dict = field(default_factory=dict)
    departed: set = field(default_factory=set)
    deaths: dict = field(default_factory=dict)
    cancel_attempts: dict = field(default_factory=dict)
    active: bool = True
    failure: str = ''
    move_intent: object = None
    move_deadline: float = 0
    move_waiters: dict = field(default_factory=dict)


class NormalPartyRuns:
    # RaidSquadRuns has its own initializer. An absent optional transport
    # must use the normal server writer for both ordinary and raid actors.
    equipment_profile_port = None
    profile_shadow = None
    _next_run_sweep = 0.0
    def __init__(self, parties):
        self.parties, self.server = parties, parties.server
        self._lock, self._scope = RLock(), local()
        self._runs, self._jobs = {}, {}
        self.packet_key = _packet_key
        from game.normal_party_profiles import build_profiles
        self.profile_builder = build_profiles
        self.equipment_profile_port = None
        self.profile_shadow = None
        self.trace_entry_timing = getenv('NINETYUS_PARTY_ENTRY_TIMING') == '1'
        import os
        if os.environ.get('NINETYUS_PROFILE_SHADOW')=='1':
            from game.character.profile_shadow import ProfileShadow
            self.profile_shadow=ProfileShadow()

    @contextmanager
    def _metadata(self):
        with self.parties._lock, self._lock:
            yield

    def _live(self, member):
        return self.parties._live(member.selection)

    def _members(self, run):
        return tuple(m for m in run.participants if m.selection[0] not in run.departed)

    def _connections(self, run):
        return {m.selection[0] for m in self._members(run)}

    def _current(self, session):
        row = self._runs.get(id(session))
        return row[1] if row is not None and row[0] is session else None

    def _member(self, run, session):
        m = next((m for m in self._members(run) if m.session is session), None)
        if m is None or not self._live(m):
            raise RaidError('ordinary shared scene selected connection expired')
        return m

    def _valid(self, run):
        return (run.active and all(self._live(m) and
            self.parties._parties.get(id(m.session)) is run.party and
            run.party.members.get(m.slot) == m.selection for m in self._members(run)))

    def _owned(self, run, member):
        return (self._live(member) and self._current(member.session) is run and
            member.selection[0] not in run.departed)

    def _scene(self, run, member):
        s = member.session
        return (self._owned(run, member) and getattr(s, 'in_dungeon_run', False) and
            id(s) not in self.parties.returns.pending and
            run.generations.get(member.selection[0]) == getattr(s, 'dungeon_run_generation', None))

    def _queue(self, member, kind, run, cycle=None, body=b''):
        rows = self._jobs.setdefault(member.selection[0], [])
        if any(r[:4] == (member, kind, run, cycle) for r in rows):
            return
        if len(rows) >= 16:
            raise RaidError('ordinary shared scene delivery queue full')
        rows.append((member, kind, run, cycle, bytes(body)))

    def _cancel(self, run, reason):
        if not run.active:
            return
        run.active, run.failure = False, reason
        for m in self._members(run):
            c = m.selection[0]
            self._jobs[c] = [r for r in self._jobs.get(c, ()) if r[2] is not run]
            self._queue(m, 'cancel', run)
        run.deaths.clear()

    def detach(self, session, *, continue_move=True, continue_entry=False):
        """Metadata only; called on confirmed return/actual membership removal."""
        with self._metadata():
            run = self._current(session)
            if run is None:
                return
            m = next((m for m in self._members(run) if m.session is session), None)
            if m is None:
                return
            # Once every native entry committed, a returning member must not
            # cancel survivors merely because their loading is still pending.
            cycle = run.cycle
            keep_move = continue_move and cycle.kind == 'move' and run.active
            keep_preparing = keep_move or (continue_entry and cycle.kind == 'entry' and run.active)
            if not cycle.committed and not keep_preparing:
                self._cancel(run, 'member left during shared scene preparation')
            c = m.selection[0]
            run.departed.add(c)
            # A refused door restores the previous room's delivery cursors.
            cycles = (cycle, cycle.previous) if keep_move else (cycle,)
            for room in cycles:
                for values in (room.preparing, room.staged, room.sent, room.loaded, room.projected):
                    values.discard(c)
                for values in (room.prepared, room.profiles, room.loading_tails, room.loading_timing):
                    values.pop(c, None)
            run.deaths.pop(c, None)
            self._jobs.pop(c, None)
            self._runs.pop(id(session), None)
            run.move_intent = None
            for waiting in run.move_waiters.values():
                if waiting.selection[0] != c:
                    self._queue(waiting, 'door_refused', run, cycle)
            run.move_waiters.clear()
            if not self._members(run):
                run.active = False
            elif run.active:
                if keep_preparing and not cycle.committed:
                    survivors = self._members(run)
                    if cycle.first is m:
                        cycle.first = next((peer for peer in survivors
                            if peer.selection[0] in cycle.prepared), survivors[0])
                    if set(cycle.prepared) == self._connections(run):
                        self._commit_prepared(run, cycle)
                    else:
                        for peer in survivors:
                            if peer.selection[0] not in cycle.prepared:
                                self._queue(peer, 'prepare', run, cycle)
                self._advance(run,cycle)

    def _commit_prepared(self, run, cycle):
        members = self._members(run)
        if cycle.kind == 'entry':
            from game.chain_loader import load_chain

            license_dungeon = load_chain('helper-dungeon_license_boss.py')
            limit = license_dungeon.license_dungeon_entry_limit(run.dungeon_id)
            if limit is not None:
                try:
                    if not license_dungeon.record_license_dungeon_entries(
                        self.server._repo(), tuple(m.character_id for m in members), limit
                    ):
                        self._cancel(run, 'license_dungeon_entry_limit')
                        return
                except Exception as exc:
                    self._cancel(run, 'license_dungeon_entry_error=%s' % type(exc).__name__)
                    return
        cycle.committed = True
        for member in members:
            self._queue(member, 'stage', run, cycle)

    def _advance(self,run,cycle):
        """Metadata only. Each phase is released onto the actual owner loop."""
        connections = self._connections(run)
        if cycle.staged == connections:
            for m in self._members(run):
                if m.selection[0] not in cycle.sent:self._queue(m,'send',run,cycle)
        if cycle.sent == connections and set(cycle.loading_tails) == connections:
            for m in self._members(run):
                if m.selection[0] not in cycle.loaded:self._queue(m,'release_loading',run,cycle)
        if cycle.loaded == connections:
            for m in self._members(run):
                if m.selection[0] not in cycle.projected:self._queue(m,'project',run,cycle)

    def forget(self, session):
        self.detach(session)
        with self._metadata():
            for c in tuple(self._jobs):
                if c.session is session:
                    self._jobs.pop(c, None)

    def confirm_town(self, session):
        """Retire a completed member only after an accepted town request."""
        with self._metadata():
            run = self._current(session)
            if (run is None or getattr(session, 'in_dungeon_run', False)
                    or getattr(session, 'in_dungeon_select', False)
                    or not 1 <= int(getattr(session, 'cur_town_id', 0) or 0) <= 254
                    or not 0 <= int(getattr(session, 'cur_area_id', 255)) <= 254):
                return
            member = self._member(run, session)
            if run.generations.get(member.selection[0]) == getattr(session, 'dungeon_run_generation', None):
                self.detach(session)
                # A sole survivor continuing via the native result menu has
                # no group-return ticket. Retire its completed board here.
                cards = getattr(self.parties, 'cards', None)
                if cards is not None and not self._members(run):
                    cards.forget(session)

    def route(self, opcode, body, session):
        if opcode == 0x10:
            return self._start(body, session)
        with self._metadata():
            run = self._current(session)
            if run is None:
                return None
            member = self._member(run, session)
            if not run.active:
                return ([self.server._codec_response(1, 0x2d, b'\0')] if opcode == 0x2d else []), 'ordinary shared scene cancellation pending'
            cycle = run.cycle
            if opcode == 0x25:
                if getattr(session,'_pending_room',None) and member.selection[0] not in cycle.sent:
                    return [],'reentry waits for actual START_MAP write'
                if member.selection[0] not in cycle.loaded:
                    if self.trace_entry_timing:
                        frame_at = getattr(session, '_party_loading_frame_at', None)
                        session._party_loading_frame_at = None
                        cycle.loading_timing.setdefault(member.selection[0], (frame_at, monotonic()))
                    self._queue(member, 'loading', run, cycle, body)
                return [], 'ordinary shared loading queued on the actual member thread'
            if getattr(getattr(session,'_pending_room',None),'live',False):
                if opcode == 0x27:
                    return [], 'live reentry awaits confirmed combat projection'
                if opcode == 0x2d:
                    return [self.server._codec_response(1,0x2d,b'\0')], 'live reentry cannot initiate movement'
            if opcode == 0x27:
                if not self._scene(run, member) or member.selection[0] not in cycle.loaded:
                    return [], 'ordinary shared combat awaits owned scene loading'
                return None
            if opcode == 0x2d:
                raw = bytes(body)
                if (len(raw) < 2 or not self._scene(run, member)
                        or cycle.room != SharedRunWorld.room_key(session)):
                    return [self.server._codec_response(1, 0x2d, b'\0')], 'shared door refused; native wait released'
                # Keep a legitimate request across recipient loading/death
                # callbacks. The client has already set its request latch.
                if run.move_intent is None:
                    run.move_intent = (member, raw, cycle)
                    run.move_deadline = self.parties.clock() + 30
                elif run.move_intent[2] is not cycle or run.move_intent[1][:2] != raw[:2]:
                    return [self.server._codec_response(1, 0x2d, b'\0')], 'another shared door is pending; native wait released'
                run.move_waiters[member.selection[0]] = member
                return [], 'ordinary shared door queued for all actual members'
        return None

    def _start(self, body, session):
        with self._metadata():
            if self._current(session) is not None:
                return [], 'ordinary shared entry already queued or active'
            party = self.parties.current(session)
            if party is None or len(party.members) < 2:
                return None
            owner = self.parties._owner(session, town=False)
            if owner != party.owner:
                raise RaidError('only the actual ordinary leader can start a group dungeon')
            selector = self.parties.selectors.rounds.get(id(party))
            if (selector is None or not self.parties.selectors._valid(selector) or
                    selector.entered != {s[0] for s in selector.members}):
                raise RaidError('ordinary group entry requires all actual members in its selector')
            revision = party.revision
            ordered = [(k,s) for k,s in sorted(party.members.items()) if s == owner]
            ordered += [(k,s) for k,s in sorted(party.members.items()) if s != owner]
            members = tuple(Participant(s,k,s[4],s[2],OwnerIdentity(s[4],str(s[2]),s[3],
                (id(s[0]),s[1],s[6]))) for k,s in ordered)
            if any(not self._live(m) or not getattr(m.session,'in_dungeon_select',False)
                   or getattr(m.session,'in_dungeon_run',False) for m in members):
                raise RaidError('ordinary group member is outside its frozen selector')
        raw = bytes(body)
        if len(raw) not in (17,32):
            raise ValueError('ordinary group SELECT requires the frozen Stage3 body')
        from game.chain_loader import load_chain
        parsed = load_chain('flow-dungeon_enter.py').parse_0010_plain(raw)
        dungeon = parsed['dungeon_id']
        if type(dungeon) is not int or not 1 <= dungeon <= 65535 or parsed['difficulty'] not in range(6):
            raise ValueError('invalid ordinary shared dungeon selection')

        # The native handler resolves a one-shot linked selection independently
        # for each actor. Preview only immutable fields; each real SELECT still
        # performs the authorization and consumes its own pending transition.
        if any(getattr(m.session, 'linked_dungeon_retry_pending', None) is not None for m in members):
            from types import SimpleNamespace
            resolve = load_chain('helper-dungeon_linked_chain.py').resolve_linked_dungeon_retry
            targets = set()
            for m in members:
                s = m.session
                snapshot = SimpleNamespace(linked_dungeon_retry_pending=getattr(s, 'linked_dungeon_retry_pending', None),
                    dungeon_run_generation=getattr(s, 'dungeon_run_generation', None),
                    selected_character_id=getattr(s, 'selected_character_id', None))
                targets.add(resolve(snapshot, dungeon, parsed['difficulty'])[0])
            if len(targets) != 1 or not 1 <= next(iter(targets)) <= 65535:
                raise RaidError('ordinary group linked destinations disagree')
            dungeon = targets.pop()
        self.parties._peer_addresses(m.selection for m in members)
        world = SharedRunWorld(dungeon, tuple(m.character_id for m in members))
        ticket = Ticket(uuid4().hex, dungeon, members)
        world.attach_ticket(ticket)
        cycle = Cycle('entry', raw, self.parties.clock()+30, first=members[0])
        run = Run(party, members, dungeon, world, ticket, cycle)
        with self._metadata():
            if (party.revision != revision or not self.parties.selectors._valid(selector)
                    or any(self._current(m.session) is not None for m in members)
                    or not self._valid(run)):
                raise RaidError('ordinary shared membership changed during preflight')
            for m in members:
                self._runs[id(m.session)] = (m.session, run)
                self._queue(m,'prepare',run,cycle)
        return [], 'ordinary shared entry queued for every actual member'

    @staticmethod
    def _clear(session):
        return all(bool(r.get('killed')) for r in getattr(session,'dungeon_room_mons',())
                   if r.get('is_blocking',True))

    def _closing_cleanup_pending(self, run):
        return False

    def _maintain(self, *, completed_run=None):
        runs = ((completed_run,) if completed_run is not None else
                tuple({id(r):r for _,r in self._runs.values()}.values()))
        for run in runs:
            if not run.active:
                continue
            cycle = run.cycle
            if not self._valid(run):
                if self._closing_cleanup_pending(run):
                    continue
                self._cancel(run,'shared membership or selected connection changed')
            elif cycle.projected != self._connections(run) and self.parties.clock() >= cycle.expires:
                self._cancel(run,'shared scene preparation/loading expired')
            elif run.move_intent is not None:
                member, body, previous = run.move_intent
                members = self._members(run)
                if (previous is not cycle or not self._scene(run,member)
                        or self.parties.clock() >= run.move_deadline):
                    run.move_intent = None
                    if previous is cycle:
                        for waiting in run.move_waiters.values():
                            self._queue(waiting, 'door_refused', run, cycle)
                    run.move_waiters.clear()
                elif cycle.projected == self._connections(run) and all(self._scene(run,m) and self._clear(m.session) and
                        SharedRunWorld.room_key(m.session) == cycle.room for m in members) and not any(run.deaths.values()):
                    run.move_intent = None
                    run.move_waiters.clear()
                    run.cycle = Cycle('move',body,self.parties.clock()+30,first=member,previous=cycle)
                    for m in members:
                        self._queue(m,'prepare',run,run.cycle)

    def _scene_jobs(self, session, connection, jobs):
        """Finish a ready handoff on the same owner without another outer poll.

        Never pull a prepare retry, cross a scene change or overtake other work.
        All existing send/ACK/room barriers still apply inside each handler.
        """
        yield from jobs
        if len(jobs) != 1 or not self.inline_raid_handoffs:
            return
        owner, kind, run, cycle, _ = jobs[0]
        following = {'prepare': 'stage', 'stage': 'send', 'loading': 'release_loading'}
        while kind in following:
            with self._metadata():
                pending = self._jobs.get(connection)
                if (not pending or len(pending) != 1 or pending[0][0] is not owner
                        or pending[0][1] != following[kind] or pending[0][2] is not run
                        or pending[0][3] is not cycle or run.cycle is not cycle
                        or not run.active or run.departed or self.parties.clock() >= cycle.expires
                        or self.server.account_id != getattr(session, 'account_id', None)
                        or getattr(session, '_pending_room', None)
                        or id(session) in self.parties.returns.pending
                        or not self._scene(run, owner) or not self._valid(run)):
                    return
                job = self._jobs.pop(connection)[0]
                kind = job[1]
            yield job

    inline_raid_handoffs = False

    def pump(self, session, client):
        if self.server.account_id != getattr(session,'account_id',None):
            return
        with self._metadata():
            run = self._current(session)
            # Every owner tick checks its own scene immediately. Even a town
            # tick can sweep stalled teams, once per scheduler per 250 ms.
            if self._runs:
                now = self.parties.clock()
                if now >= self._next_run_sweep:
                    self._maintain()
                    self._next_run_sweep = now + 0.25
                elif run is not None:
                    self._maintain(completed_run=run)
            if run is None:
                return
            member = self._member(run,session)
            connection = member.selection[0]
            if connection.client is not client:
                raise RaidError('ordinary shared delivery socket ownership mismatch')
            jobs = self._jobs.pop(connection,())
        for m,kind,run,cycle,body in self._scene_jobs(session, connection, jobs):
            with self._metadata():
                if not self._owned(run,m):
                    continue
                if kind != 'cancel' and (not run.active or cycle is not run.cycle
                        or id(session) in self.parties.returns.pending):
                    continue
            try:
                if kind == 'prepare':
                    self._prepare(m,run,cycle,client)
                elif kind == 'stage':
                    self._stage_start(m,run,cycle,client)
                elif kind == 'send':
                    self._send_start(m,run,cycle,client)
                elif kind == 'loading':
                    self._loading(m,run,cycle,body,client)
                elif kind == 'release_loading':
                    self._release_loading(m,run,cycle,client)
                elif kind == 'project':
                    self._project(m,run,cycle,client)
                elif kind == 'door_refused':
                    client.sendall(self.server._codec_response(1, 0x2d, b'\0'))
                elif kind == 'cancel':
                    self._restore(m,run,client)
            except Exception as exc:
                recovering=getattr(m.session,'_pending_room',None)
                if recovering:
                    from game.party_reentry import close
                    close(recovering)
                    raise OSError('replacement room delivery failed') from None
                with self._metadata():
                    detail = str(exc).replace('\r',' ').replace('\n',' ')[:512]
                    if m.selection[0] not in run.departed:
                        self._cancel(run,'%s during %s: %s' % (type(exc).__name__,kind,detail))
                logger = getattr(self.server,'log',None)
                if callable(logger):
                    logger('[PartyRun] cid=%s action=%s failed=%s dungeon=%s detail=%s' %
                           (m.character_id,kind,type(exc).__name__,run.dungeon_id,detail))
                if isinstance(exc,OSError):
                    raise
        self._drain_deaths(session,client)
        self._sync_member_life(member,run,client)

    def _prepare(self,m,run,cycle,client):
        preparation_started = monotonic()
        native_finished = profiles_started = profiles_finished = None
        c,s = m.selection[0],m.session
        with self._metadata():
            if not self._valid(run):
                self._cancel(run,'membership changed before native scene preparation');return
            if c in cycle.prepared or c in cycle.preparing:
                return
            if m is not cycle.first and cycle.first.selection[0] not in cycle.prepared:
                self._queue(m,'prepare',run,cycle);return
            cycle.preparing.add(c)
            before = int(getattr(s,'dungeon_run_generation',0) or 0)
            oldroom = SharedRunWorld.room_key(s) if cycle.kind == 'move' else None
        try:
            prefix = []
            if cycle.kind == 'entry':
                if int(getattr(s,'selected_dungeon_id',0) or 0) != run.dungeon_id:
                    prefix,_ = self.server._handle_enter_select_dungeon_000f(struct.pack('<I',run.dungeon_id),session=s)
                packets,native_note = self.server._handle_select_dungeon_0010(cycle.body,session=s)
            else:
                packets,native_note = self.server._handle_move_map_002d(cycle.body,session=s)
            if self.trace_entry_timing:
                native_finished = monotonic()
            keys = {self.packet_key(p) for p in packets}
            accepted = ((0,0x1d) in keys and getattr(s,'in_dungeon_run',False) and
                int(getattr(s,'selected_dungeon_id',0) or 0) == run.dungeon_id and
                ((cycle.kind == 'entry' and (0,0x1c) in keys and s.dungeon_run_generation > before)
                 or (cycle.kind == 'move' and SharedRunWorld.room_key(s) != oldroom)))
            if not accepted:
                # The first native door may legitimately refuse special-map
                # admission. Preserve its native reply and the original room.
                if cycle.kind == 'move' and m is cycle.first and SharedRunWorld.room_key(s) == oldroom:
                    with self._metadata():
                        if run.active and run.cycle is cycle and self._owned(run, m):
                            run.cycle = cycle.previous
                            for target in self._members(run):
                                self._queue(target, 'door_refused', run, run.cycle)
                    for p in packets: client.sendall(p)
                    return
                if cycle.kind == 'entry':
                    # Keep the native refusal (e.g. zero fatigue) visible; no
                    # START_MAP is released while another member is refused.
                    for p in packets:
                        if self.packet_key(p) not in ((0,0x1c),(0,0x1d)):
                            client.sendall(p)
                raise RaidError('native member admission did not commit the shared scene: '+str(native_note))
            room = SharedRunWorld.room_key(s)
            if native_finished is not None:
                profiles_started = monotonic()
            if self.equipment_profile_port is None and self.profile_shadow is None:
                profiles = self.profile_builder(self.server,m)
            else:
                profiles = self.profile_builder(self.server,m,record_equipment_layout=True)
            if profiles_started is not None:
                profiles_finished = monotonic()
            with self._metadata():
                if c in run.departed:
                    return
                run.generations[c] = s.dungeon_run_generation
                if not self._valid(run) or cycle is not run.cycle:
                    self._cancel(run,'scene changed during native preparation');return
                if cycle.room is not None and cycle.room != room:
                    self._cancel(run,'native members committed different shared rooms');return
                cycle.room = room
                cycle.prepared[c] = tuple(prefix)+tuple(packets)
                cycle.profiles[c] = profiles
                if set(cycle.prepared) == self._connections(run):
                    self._commit_prepared(run, cycle)
        finally:
            with self._metadata():
                cycle.preparing.discard(c)
                # Include a partially mutated own session in safe cancellation.
                if getattr(s,'in_dungeon_run',False):
                    run.generations.setdefault(c,getattr(s,'dungeon_run_generation',None))
            logger = getattr(self.server,'log',None)
            if (cycle.kind == 'entry' or self.trace_entry_timing) and callable(logger):
                logger('[PartyRun/Timing] cid=%s dungeon=%s stage=prepare elapsed_ms=%.1f queued_ms=%.1f cycle=%s' %
                       (m.character_id,run.dungeon_id,(monotonic()-preparation_started)*1000,
                        (preparation_started-cycle.queued_at)*1000,cycle.kind))
                if profiles_finished is not None:
                    logger('[PartyRun/Timing] cid=%s dungeon=%s stage=entry_work cycle=%s native_ms=%.1f profile_ms=%.1f' %
                           (m.character_id, run.dungeon_id, cycle.kind, (native_finished-preparation_started)*1000,
                            (profiles_finished-profiles_started)*1000))

    def _send_combat_profile(self, member, run, cycle, client, combat):
        def deliver(native):
            client.sendall(self.server._codec_response(0,2,native))
        if self.equipment_profile_port is not None and self.equipment_profile_port.deliver(
                member,run,cycle,combat,deliver):
            return
        deliver(combat)
        shadow=getattr(self,'profile_shadow',None)
        if shadow is not None:
            shadow.observe(member,run,cycle,combat)

    def _stage_start(self,m,run,cycle,client):
        with self._metadata():
            if m.selection[0] in cycle.staged:return
            if not cycle.committed or not self._valid(run) or not self._scene(run,m):
                self._cancel(run,'shared member expired before entry staging');return
            packets = cycle.prepared[m.selection[0]]
            split = next(i for i,p in enumerate(packets) if self.packet_key(p) == (0,0x1d))
            profiles = tuple(cycle.profiles[p.selection[0]] for p in self._members(run) if p is not m)
            roster = self.parties._roster(run.party)
        for packet in packets[:split]:client.sendall(packet)
        # US 01641AC2/01641B12 reads party actors during START_MAP, then
        # 02972BC0 reads their character binding. Late-only USERINFO cannot
        # supply those objects retroactively. Publish identities, install
        # real slot membership (01E861C0), then bind peer characters.
        for public,_ in profiles:client.sendall(self.server._codec_response(0,2,public))
        client.sendall(self.server._codec_response(0,9,roster))
        for _,combat in profiles:
            self._send_combat_profile(m,run,cycle,client,combat)
        with self._metadata():
            if self._owned(run,m) and run.active and run.cycle is cycle:
                cycle.staged.add(m.selection[0])
                self._advance(run,cycle)

    def _send_start(self,m,run,cycle,client):
        with self._metadata():
            if m.selection[0] in cycle.sent:return
            if (not cycle.committed or cycle.staged != self._connections(run)
                    or not self._valid(run) or not self._scene(run,m)):
                self._cancel(run,'shared member expired before START_MAP delivery');return
            packets = cycle.prepared[m.selection[0]]
            split = next(i for i,p in enumerate(packets) if self.packet_key(p) == (0,0x1d))
        pending=getattr(m.session,'_pending_room',None)
        if getattr(pending,'live',False):
            from game.party_reentry import still_clear
            from game.party_live_checkpoint import ready
            still_clear(pending)
            ready(pending,m.session)
        for packet in packets[split:]:client.sendall(packet)
        logger = getattr(self.server,'log',None)
        if (cycle.kind == 'entry' or self.trace_entry_timing) and callable(logger):
            logger('[PartyRun/Timing] cid=%s dungeon=%s stage=start_map since_queue_ms=%.1f cycle=%s' %
                   (m.character_id,run.dungeon_id,(monotonic()-cycle.queued_at)*1000,cycle.kind))
        with self._metadata():
            if self._owned(run,m) and run.active and run.cycle is cycle:
                cycle.sent.add(m.selection[0])
                self._advance(run,cycle)

    def _loading(self,m,run,cycle,body,client):
        c = m.selection[0]
        with self._metadata():
            if c in cycle.loading_tails:return
            if cycle.sent != self._connections(run):
                self._queue(m,'loading',run,cycle,body);return
            if not self._scene(run,m):return
            timing = cycle.loading_timing.get(c)
        handler_start = monotonic() if timing else None
        packets,_ = self.server._handle_finish_loading_0025(body,session=m.session)
        handler_end = monotonic() if timing else None
        acks = tuple(p for p in packets if self.packet_key(p) == (1,0x25))
        tails = tuple(p for p in packets if self.packet_key(p) != (1,0x25))
        if len(acks) != 1 or not any(self.packet_key(p) == (0,0x1e) for p in tails):
            raise RaidError('native shared loading did not produce its ACK and release')
        with self._metadata():
            if not self._scene(run,m) or run.cycle is not cycle:return
        for packet in acks:client.sendall(packet)
        ack_written = monotonic() if timing else None
        with self._metadata():
            if not self._scene(run,m) or run.cycle is not cycle:return
            cycle.loading_tails[c] = tails
            if timing:
                cycle.loading_timing[c] = (*timing, handler_start, handler_end, ack_written)
            self._advance(run,cycle)

    def _release_loading(self,m,run,cycle,client):
        c = m.selection[0]
        with self._metadata():
            if (c in cycle.loaded or not self._valid(run) or not self._scene(run,m)
                    or cycle.sent != self._connections(run)
                    or set(cycle.loading_tails) != self._connections(run)):return
            packets = cycle.loading_tails[c]
            timing = cycle.loading_timing.get(c)
        for packet in packets:client.sendall(packet)
        logger = getattr(self.server,'log',None)
        if (cycle.kind == 'entry' or self.trace_entry_timing) and callable(logger):
            released = monotonic()
            logger('[PartyRun/Timing] cid=%s dungeon=%s stage=loading_release since_queue_ms=%.1f cycle=%s' %
                   (m.character_id,run.dungeon_id,(released-cycle.queued_at)*1000,cycle.kind))
            if timing:
                frame_at, queued, began, finished, acked = timing
                dispatch = 'unknown' if frame_at is None else '%.1f' % ((queued-frame_at)*1000)
                logger('[PartyRun/Timing] cid=%s dungeon=%s stage=loading_work '
                       'frame_to_queue_ms=%s wait_ms=%.1f handler_ms=%.1f ack_ms=%.1f release_wait_and_write_ms=%.1f cycle=%s' %
                       (m.character_id, run.dungeon_id, dispatch, (began-queued)*1000,
                            (finished-began)*1000, (acked-finished)*1000, (released-acked)*1000, cycle.kind))
        with self._metadata():
            if not self._scene(run,m) or run.cycle is not cycle:return
            cycle.loaded.add(c)
            self._advance(run,cycle)

    def record_member_life(self, session, alive):
        # Only the actor's death report or a committed coin revival calls here.
        with self._metadata():
            run = self._current(session)
            if run is None or not run.active:
                return
            member = next((p for p in self._members(run) if p.session is session), None)
            if member is None or not self._scene(run, member):
                return
            cycle = run.cycle
            connection = member.selection[0]
            if (cycle.previous is not None and connection not in cycle.loaded
                    and connection not in cycle.loading_tails):
                # Reports can still belong to the original room while a door
                # request is pending, including when the native door refuses it.
                cycle = cycle.previous
            if ((connection not in cycle.loaded and connection not in cycle.loading_tails)
                    or SharedRunWorld.room_key(session) != cycle.room):
                return
            revision, previous = cycle.member_life_reports.get(member.character_id, (0, None))
            if previous != alive:
                cycle.member_life_reports[member.character_id] = (revision + 1, alive)

    def _member_life(self, run, cycle, member, *, reconstruct=False):
        # Native skill revival has no target acknowledgement on the game session.
        # Evidence from another visit cannot establish this actor's current pose.
        if reconstruct and (not self._scene(run, member) or SharedRunWorld.room_key(member.session) != cycle.room):
            return 0, None
        return cycle.member_life_reports.get(member.character_id, (0, None))

    def _sync_member_life(self, member, run, client):
        """Publish accepted death/revive changes through the receiving member's codec."""
        connection = member.selection[0]
        with self._metadata():
            cycle = run.cycle
            if (connection not in cycle.projected or not self._valid(run)
                    or not self._scene(run, member)
                    or SharedRunWorld.room_key(member.session) != cycle.room):
                return
            known = cycle.life_revisions.setdefault(connection, {})
            updates = []
            for peer in self._members(run):
                if peer is member or not self._scene(run, peer) or SharedRunWorld.room_key(peer.session) != cycle.room:
                    continue
                revision, alive = self._member_life(run, cycle, peer)
                if revision == known.get(peer.character_id, 0):
                    continue
                updates.append((peer.character_id, revision, alive))
        for cid, revision, alive in updates:
            client.sendall(self.server._codec_response(0, 0x20, struct.pack('<HBB', cid & 0xffff, alive, 0)))
            known[cid] = revision

    def _project(self,m,run,cycle,client):
        recovering=getattr(m.session,'_pending_room',None)
        if recovering:
            from game.party_reentry import finish,committed
            if not finish(recovering,m,client):return
        with self._metadata():
            if (not self._valid(run) or not self._scene(run,m) or
                    cycle.loaded != self._connections(run) or m.selection[0] in cycle.projected):return
            profiles = tuple(cycle.profiles[p.selection[0]] for p in self._members(run) if p is not m)
            roster = self.parties._roster(run.party)
            life = {p.character_id: self._member_life(run, cycle, p, reconstruct=True)
                    for p in self._members(run)}
            revisions = {cid: revision for cid, (revision, _) in life.items() if cid != m.character_id}
            restore_life = tuple((cid, alive) for cid, (_, alive) in life.items()
                                 if alive is not None and (cid != m.character_id or not alive))
        # Keep membership before character binding in both publication phases.
        # Each recipient uses its own codec, never host ciphertext.
        for public,_ in profiles:client.sendall(self.server._codec_response(0,2,public))
        client.sendall(self.server._codec_response(0,9,roster))
        for _,combat in profiles:
            self._send_combat_profile(m,run,cycle,client,combat)
        for cid, alive in restore_life:
            client.sendall(self.server._codec_response(0, 0x20, struct.pack('<HBB', cid & 0xffff, alive, 0)))
        if recovering:committed(recovering)
        with self._metadata():
            if self._scene(run,m) and run.cycle is cycle:
                cycle.life_revisions[m.selection[0]] = revisions
                cycle.projected.add(m.selection[0])
        logger = getattr(self.server,'log',None)
        if callable(logger):
            logger('[PartyRun] cid=%s cycle=%s room=%s peer_profiles_sent=%s' %
                   (m.character_id,cycle.kind,cycle.room,len(profiles)))

    def _restore(self,m,run,client):
        s,c = m.session,m.selection[0]
        with self._metadata():
            generation = run.generations.get(c)
            valid = self._owned(run,m) and (generation is None or generation == getattr(s,'dungeon_run_generation',None))
        try:
            logger = getattr(self.server,'log',None)
            if callable(logger):
                logger('[PartyRun] cid=%s action=restore_town dungeon=%s reason=%s' %
                       (m.character_id,run.dungeon_id,run.failure))
            if valid and (getattr(s,'in_dungeon_run',False) or getattr(s,'in_dungeon_select',False)):
                if run.failure.startswith('license_dungeon_entry_') and not run.cancel_attempts.get(c):
                    client.sendall(self.server._codec_response(1, 0x10, b'\x00\x13\x00'))
                packets,_ = self.server._handle_back_2_village_0084(b'',session=s)
                for p in packets:client.sendall(p)
        finally:
            with self._metadata():
                if self._current(s) is run and not run.active:
                    if valid and (getattr(s,'in_dungeon_run',False) or getattr(s,'in_dungeon_select',False)):
                        attempts = run.cancel_attempts.get(c,0) + 1
                        run.cancel_attempts[c] = attempts
                        if attempts < 3:self._queue(m,'cancel',run)
                    else:
                        self._runs.pop(id(s),None)

    def entry_plan(self,session,dungeon,start,seed,difficulty,entry_option):
        with self._metadata():
            run = self._current(session)
            if run is None:return None
            m = self._member(run,session)
            if not run.active or m.selection[0] not in run.cycle.preparing or dungeon != run.dungeon_id:
                raise RaidError('shared entry plan requires owned native preparation')
            return run.world.entry_plan(session,m.identity,start,seed,difficulty,entry_option)

    def map_actor_index(self,session,default):
        with self._metadata():
            run = self._current(session)
            if run is None:return default
            # Each recipient gets a full START_MAP for its own shared scene.
            # US 01641AC2/01641EFB resolves this slot's character and chooses
            # local loading only for self (or no character). Using the leader
            # here sends followers down the remote-character update branch.
            return self._member(run,session).slot

    def result_context(self, session):
        with self._metadata():
            run = self._current(session)
            if run is None or not self._valid(run):
                return None
            members = self._members(run)
            member = next((row for row in members if row.session is session), None)
            if member is None or not self._scene(run, member):
                return None
            keys = frozenset(row.character_id & 0xFFFF for row in members)
            if 0 in keys or len(keys) != len(members):
                return None
            return run.ticket.run_id, keys

    def settlement_ready(self, session):
        with self._metadata():
            run = self._current(session)
            if run is None:
                return None
            member = next((row for row in self._members(run) if row.session is session), None)
            return (member is not None and self._valid(run) and self._scene(run, member)
                    and self.server.account_id == member.account_id
                    and member.selection[0] in run.cycle.loaded
                    and int(getattr(session, 'dungeon_clear_phase', 0) or 0) == 1)

    def bind_room(self,session):
        with self._metadata():
            run = self._current(session)
            if run is None:return None
            m = self._member(run,session)
            if not run.active or (m.selection[0] not in run.cycle.preparing and not self._scene(run,m)):
                raise RaidError('shared room belongs to another run generation')
            return run.world.bind_room(session,m.identity)

    def room_definition(self,session,x,y,room):
        with self._metadata():
            run = self._current(session)
            if run is None:return room
            self._member(run,session)
            key = (int(getattr(session,'dungeon_maze_index',0) or 0),int(x),int(y),int(room['map_index']))
            if key not in run.room_definitions:run.room_definitions[key] = deepcopy(room)
            return deepcopy(run.room_definitions[key])

    def room_plan(self,session,key):
        with self._metadata():
            run = self._current(session)
            if run is None:return None
            return run.world.room_plan(session,self._member(run,session).identity,key)

    def note_death(self,session,row,*,count_for_adventure=False):
        with self._metadata():
            run = self._current(session)
            if run is None or not run.active:return
            m = self._member(run,session)
            if not self._scene(run,m):return
            # Actors created locally after room publication have no peer row.
            identity = run.world.actor_identity(session, m.identity, row, missing_ok=True)
            if identity is None:
                return
            adventure_key = identity.capability if count_for_adventure else None
            for peer,owner,actual in run.world.owned_actor_views(identity):
                target = next((p for p in self._members(run) if p.session is peer and p.identity == owner),None)
                if target is None or target is m or not self._scene(run,target):continue
                events = run.deaths.setdefault(target.selection[0],{})
                events.setdefault(identity,(target,run.cycle,actual,adventure_key))
            return adventure_key

    def _drain_deaths(self,session,client):
        with self._metadata():
            run = self._current(session)
            if run is None or not run.active:return
            m = self._member(run,session)
            if not self._scene(run,m) or m.selection[0] not in run.cycle.loaded:return
            events = run.deaths.get(m.selection[0], {})
            pending = tuple(events.items())
        for identity, (_, cycle, row, adventure_key) in pending:
            delivered = False
            room = None
            try:
                with self._metadata():
                    if (not run.active or not self._scene(run, m) or run.cycle is not cycle or row.get('killed')
                            or SharedRunWorld.room_key(session) != identity.room_key
                            or run.world.actor_identity(session, m.identity, row) is not identity):
                        continue
                    room = getattr(session, 'dungeon_room_states', {}).get(identity.room_key)
                # The recipient's native handler owns its XP, quests and drops.
                self._scope.death = (session, run, m, row, identity, adventure_key)
                packets, _ = self.server._handle_die_monster_0027(b'', session=session)
                with self._metadata():
                    if not self._same_death_room(run, m, cycle, identity.room_key, room):
                        continue
                    if (not row.get('killed') and row.get('is_blocking', True)
                            and not getattr(session, 'dungeon_clear_phase', 0)
                            and any(actor is row for actor in session.dungeon_room_mons)
                            and run.world.actor_identity(session, m.identity, row, missing_ok=True) is identity):
                        # The callback returned without clearing this owned row.
                        # Its other effects are unknown, so do not replay it.
                        self._cancel(run, 'shared blocking death was not committed')
                        continue
                for packet in packets:
                    client.sendall(packet)
                delivered = True
            except OSError:
                # A partial callback or socket write is never replayed.
                with self._metadata():
                    if room is not None and self._same_death_room(run, m, cycle, identity.room_key, room):
                        try:
                            owned = run.world.actor_identity(session, m.identity, row, missing_ok=True)
                        except RaidError:
                            owned = None
                        if owned is identity:
                            self._cancel(run, 'shared death delivery failed')
                raise
            finally:
                self._scope.death = None
                # Keep the door barrier in place until this delivery finishes.
                with self._metadata():
                    events.pop(identity, None)
                    if delivered and run.move_intent is not None and not any(run.deaths.values()):
                        self._maintain(completed_run=run)

    def _same_death_room(self, run, member, cycle, room_key, room):
        session = member.session
        return (run.active and run.cycle is cycle and self._scene(run, member)
                and SharedRunWorld.room_key(session) == room_key
                and getattr(session, 'dungeon_room_states', {}).get(room_key) is room)

    def death_event(self,session):
        value = getattr(self._scope,'death',None)
        if value is None or value[0] is not session:return None
        _,run,m,row,identity,adventure_key = value
        with self._metadata():
            if (not run.active or not self._scene(run,m) or
                    run.world.actor_identity(session,m.identity,row) is not identity):
                raise RaidError('shared death callback lost its actual row binding')
        return row, adventure_key

    def death_row(self,session):
        event = self.death_event(session)
        return event[0] if event is not None else None


def _service(server):
    return getattr(getattr(server,'normal_parties',None),'runs',None)

def entry_plan_for(server,session,dungeon,start,seed,difficulty,entry_option):
    s=_service(server)
    return s.entry_plan(session,dungeon,start,seed,difficulty,entry_option) if s else None

def map_actor_index_for(server,session,default=0):
    s=_service(server)
    if s is None or s._current(session) is None:
        s=getattr(server,'raid_squad_runs',None)
    return s.map_actor_index(session,default) if s else default

def bind_room(server,session):
    s=_service(server)
    return s.bind_room(session) if s else None

def result_context_for(server, session):
    service = _service(server)
    return service.result_context(session) if service is not None else None


def settlement_ready_for(server, session):
    service = _service(server)
    return service.settlement_ready(session) if service is not None else None


def room_definition_for(server,session,x,y,room):
    s=_service(server)
    if s is None or s._current(session) is None:
        s=getattr(server,'raid_squad_runs',None)
    return s.room_definition(session,x,y,room) if s else room

def room_plan_for(server,session,key):
    s=_service(server)
    return s.room_plan(session,key) if s else None

def record_member_life(server, session, *, alive):
    service = _service(server)
    if service is not None:
        service.record_member_life(session, alive)


def note_actor_death(server,session,row,*,count_for_adventure=False):
    s=_service(server)
    return s.note_death(session,row,count_for_adventure=count_for_adventure) if s else None

def owned_death_event(server,session):
    s=_service(server)
    event = s.death_event(session) if s else None
    if event is not None:
        return event
    hooks = getattr(server, 'raid_transport_hooks', None)
    return (hooks.owned_death_row(session) if hooks is not None else None), None

def owned_death_row(server,session):
    return owned_death_event(server,session)[0]
