"""Recipient-owned scene coordination for a real prepared raid squad.

Reuse ordinary-party staging/loading/peer publication, while all dungeon
handlers stay inside RaidTransportHooks. The raid bridge retains its actual
run ticket, shared actor identities, progression and durable rewards. No
resource factory, admission or socket write runs under this coordinator lock.
"""
from dataclasses import dataclass
from threading import RLock
from time import monotonic
from os import getenv
from types import SimpleNamespace
from uuid import uuid4

from game.chain_loader import load_chain
from game.normal_party_run import NormalPartyRuns, Participant, Run, Cycle, Ticket
from game.normal_party_profiles import build_profiles
from .dungeon_adapter import HatcheryClosed, OwnerIdentity
from .runtime import RaidError
from .squad_entry_wait import EntryWait


class _Server:
    _HANDLERS = {'_handle_enter_select_dungeon_000f': 0x0f,
                 '_handle_select_dungeon_0010': 0x10,
                 '_handle_finish_loading_0025': 0x25,
                 '_handle_move_map_002d': 0x2d,
                 '_handle_back_2_village_0084': 0x84,
                 '_handle_opcode_0048': 0x48}

    def __init__(self, hooks):
        self.hooks, self.original = hooks, hooks.battle.service.server

    def __getattr__(self, name):
        handler = getattr(self.original, name)
        opcode = self._HANDLERS.get(name)
        if opcode is None:
            return handler
        def owned(body, *, session):
            return self.hooks.handle_opcode(opcode, handler, body, session=session,
                                            preserve_hatchery_rejection=opcode == 0x10)
        return owned


@dataclass(eq=False)
class _HatcheryCycle(Cycle):
    source: tuple = ()
    source_run: object = None
    requester: object = None


class _Parties:
    def __init__(self, hooks):
        self.service = hooks.battle.service
        self.server, self._lock, self.clock = _Server(hooks), RLock(), monotonic
        self.returns = SimpleNamespace(pending={})
        self.helper = load_chain('helper-party_info.py')

    def _live(self, selection):
        try:
            return self.service.server.native_game_connections.chat_selection(selection[0].session) == selection
        except RaidError:
            return False

    def _roster(self, party):
        h = party.header
        host = next(seat.slot for seat in party.members if seat.character_id == party.host_character_id)
        return self.helper.build_current_namespace_party_slots(party_id=party.party_id,
            members=tuple((seat.slot, seat.character_id, (0, 0, 1)) for seat in party.members),
            user_max=4, dungeon_id=h.dungeon_id, difficulty=h.difficulty,
            info_field=h.info_field, more=h.more, aux=h.aux, aux2=h.aux2, tail=(0, 0, host, 0))


class _RecipientSender:
    def __init__(self, runs, session, client):
        self.runs, self.session, self.client = runs, session, client

    def sendall(self, packet, *, on_sent=None):
        from .local_bindings import send_game_packet
        send_game_packet(self.runs.original, self.session, self.client, packet, on_sent=on_sent)


@dataclass(eq=False)
class _CompletedReturn:
    run: object
    member: object
    generation: int
    opcode: int
    body: bytes
    followers: tuple = ()
    packets: object = None
    sent: int = 0
    pump_owned: bool = False
    board_return: bool = False


@dataclass(eq=False)
class _ExpiredReturn:
    run: object
    member: object
    generation: int
    packets: tuple = ()
    sent: int = 0


class _ExpiredReturns:
    """Retire a forced exit only after this recipient's original TCP frames."""
    def __init__(self, runs):
        self.runs, self.pending = runs, {}

    def _event(self, outcome):
        from .local_bindings import _raid_event
        _raid_event(getattr(self.runs, 'service', None), 'event=forced_return result=' + outcome)

    def _valid(self, plan, session):
        runs, member = self.runs, plan.member
        return (member.session is session and runs.server.account_id == member.account_id
                and runs._owned(plan.run, member) and runs._valid(plan.run)
                and plan.run.generations.get(member.selection[0]) == plan.generation
                and getattr(session, 'dungeon_run_generation', None) == plan.generation)

    def prepare(self, session):
        runs = self.runs
        if not runs.hooks.bridge.expired_run(session):
            raise RaidError('forced raid return requires an actually expired owned run')
        with runs._metadata():
            run = runs._current(session)
            if run is None:
                return None
            member = runs._member(run, session)
            plan = _ExpiredReturn(run, member, run.generations.get(member.selection[0]))
            if not self._valid(plan, session):
                raise RaidError('forced raid return lost its actual owner or generation')
            self.pending[id(session)] = plan
        try:
            packets, note = runs.server._handle_back_2_village_0084(b'', session=session)
        except BaseException:
            self.pending.pop(id(session), None)
            raise
        retired = runs.hooks.bridge.current(session) is None
        with runs._metadata():
            if (not self._valid(plan, session) or not packets
                    or getattr(session, 'in_dungeon_run', False)
                    or getattr(session, 'in_dungeon_select', False)
                    or not retired):
                self.pending.pop(id(session), None)
                raise RaidError('forced raid return did not produce its original town responses')
            plan.packets = tuple(packets)
        return list(plan.packets), note

    def note_send(self, session, packet):
        runs = self.runs
        with runs._metadata():
            plan = self.pending.get(id(session))
            if plan is None:
                return
            if not self._valid(plan, session):
                self.pending.pop(id(session), None)
                self._event('stale_plan')
                return
            if (plan.sent >= len(plan.packets) or plan.packets[plan.sent] is not packet
                    or getattr(session, 'in_dungeon_run', False)
                    or getattr(session, 'in_dungeon_select', False)):
                return
            plan.sent += 1
            if plan.sent != len(plan.packets):
                return
            self.pending.pop(id(session), None)
            # Metadata only: retain raid membership, admission and all survivors.
            runs.detach(session)
            self._event('squad_frames_written')

    def pump(self, session, client):
        runs = self.runs
        with runs._metadata():
            plan = self.pending.get(id(session))
            if plan is None:
                return
            if not self._valid(plan, session) or plan.member.selection[0].client is not client:
                self.pending.pop(id(session), None)
                self._event('stale_plan_or_socket')
                return
            packets = plan.packets[plan.sent:]
        sender = runs._sender(plan.member, client)
        for packet in packets:
            sender.sendall(packet, on_sent=lambda sent: self.note_send(session, sent))


class _CompletedReturns:
    """Squad returns committed only by exact ordered recipient TCP receipts."""
    def __init__(self, runs):
        self.runs = runs
        self.pending, self.jobs, self.waiting = {}, {}, {}

    def _valid(self, plan, *, completed=False):
        runs, member = self.runs, plan.member
        session = member.session
        return (runs._owned(plan.run, member) and runs._valid(plan.run)
                and runs._current(session) is plan.run
                and plan.run.generations.get(member.selection[0]) == plan.generation
                and getattr(session, 'dungeon_run_generation', None) == plan.generation
                and (not completed or (getattr(session, 'in_dungeon_run', False)
                     and (plan.board_return or int(getattr(session, 'dungeon_clear_phase', 0) or 0) >= 2))))

    def forget(self, session):
        with self.runs._metadata():
            self.pending.pop(id(session), None)
            self.jobs.pop(id(session), None)
            self.waiting.pop(id(session), None)

    def _handler(self, opcode):
        server = self.runs.server
        return server._handle_opcode_0048 if opcode == 0x48 else server._handle_back_2_village_0084

    def route(self, opcode, body, session):
        if opcode not in (0x48, 0x84):
            return None
        raw = bytes(body)
        board_return = False
        if opcode == 0x48:
            from game.chain_loader import load_chain
            state, option = load_chain('opcode0048-eplp_command.py')._parse_eplp(raw)
            if state != 1 or option not in (0, 1, 2):
                return None
            # The battle board's return button is C0048(1,2) while the
            # dungeon is still active. Menu giveup/0084 keeps its own path.
            board_return = option == 2 and int(getattr(session, 'dungeon_clear_phase', 0) or 0) < 2
        runs = self.runs
        with runs._metadata():
            run = runs._current(session)
            prior = self.pending.get(id(session))
            if prior is not None and self._valid(prior):
                return ([] if prior.packets is None else list(prior.packets[prior.sent:])), 'raid squad return awaits exact send receipts'
            if (run is None or not getattr(session, 'in_dungeon_run', False)
                    or not board_return and int(getattr(session, 'dungeon_clear_phase', 0) or 0) < 2):
                return None
            member = runs._member(run, session)
            if not board_return and run.party.host_character_id != member.character_id:
                return None  # Individual/menu/settlement return retains its own path.
            if runs.server.account_id != member.account_id:
                raise RaidError('completed raid return requires its owning account thread')
            waiting = self.waiting.get(id(session))
            if waiting is not None:
                if self._valid(waiting, completed=True):
                    return [], 'completed raid squad return already queued'
                self.waiting.pop(id(session), None)
            members = runs._members(run)
            plans = tuple(_CompletedReturn(run, peer, run.generations.get(peer.selection[0]),
                0x84 if board_return and peer is not member else opcode,
                b'' if board_return and peer is not member else bytes((state, option)) if opcode == 0x48 else b'',
                pump_owned=peer is not member, board_return=board_return) for peer in members)
            if not all(self._valid(plan) for plan in plans):
                raise RaidError('completed raid squad return lost its actual member or generation')
            plan = next(plan for plan in plans if plan.member is member)
            plan.body = raw
            plan.followers = tuple(peer for peer in plans if peer is not plan)
            if not all(self._valid(peer, completed=True) for peer in plans):
                if not board_return and all(getattr(peer.member.session, 'in_dungeon_run', False)
                                           for peer in plans):
                    # The host has committed in the native result UI. Hold
                    # its exact request until the actual recipients settle.
                    self.waiting[id(session)] = plan
                    return [], 'completed raid squad return queued until every actual member result'
                raise RaidError('completed raid squad return awaits every actual member result')
            self.pending[id(session)] = plan
        try:
            if board_return:
                packets, note = self._handler(0x84)(b'', session=session)
                if packets:
                    packets = [runs.original._codec_response(1, 0x48, b'\x01\x01\x02'), *packets]
                note = 'native raid board whole-squad return; ' + note
            else:
                packets, note = self._handler(opcode)(raw, session=session)
        except BaseException:
            self.forget(session)
            raise
        with runs._metadata():
            empty_committed = (not packets and not getattr(session, 'in_dungeon_run', False)
                and not getattr(session, 'in_dungeon_select', False))
            accepted = (self.pending.get(id(session)) is plan and self._valid(plan)
                and not getattr(session, 'in_dungeon_run', False)
                and not getattr(session, 'in_dungeon_select', False) and bool(packets))
            if accepted:
                plan.packets = tuple(packets)
            elif self.pending.get(id(session)) is plan:
                self.pending.pop(id(session), None)
        if empty_committed:
            raise RaidError('native completed return changed scene without wire responses; squad return not committed')
        return packets, note + '; completed squad return waits for original recipient TCP receipts'

    def note_send(self, session, packet):
        runs = self.runs
        finished = False
        with runs._metadata():
            plan = self.pending.get(id(session))
            if (plan is None or plan.pump_owned or plan.member.session is not session or plan.packets is None
                    or runs.server.account_id != plan.member.account_id):
                return
            if not self._valid(plan):
                self.pending.pop(id(session), None)
                return
            if plan.packets[plan.sent] is not packet:
                return
            plan.sent += 1
            if plan.sent != len(plan.packets):
                return
            self.pending.pop(id(session), None)
            for follower in plan.followers:
                if self._valid(follower, completed=True):
                    self.jobs.setdefault(id(follower.member.session), follower)
            finished = True
        if finished:
            # Do not acquire the transport/bridge locks while holding scene metadata.
            runs.confirm_town(session)

    def _follower_sent(self, plan, session, packet):
        """Direct callback at this recipient's successful TCP write boundary."""
        runs = self.runs
        with runs._metadata():
            if (not plan.pump_owned or self.jobs.get(id(session)) is not plan
                    or self.pending.get(id(session)) is not plan
                    or plan.member.session is not session
                    or runs.server.account_id != plan.member.account_id
                    or not self._valid(plan) or plan.packets is None
                    or plan.sent >= len(plan.packets)
                    or plan.packets[plan.sent] is not packet):
                return
            plan.sent += 1

    def pump(self, session, client):
        runs = self.runs
        with runs._metadata():
            waiting = self.waiting.get(id(session))
            if waiting is not None:
                member = waiting.member
                if (member.selection[0].client is not client
                        or runs.server.account_id != member.account_id):
                    return
                if not self._valid(waiting, completed=True):
                    self.waiting.pop(id(session), None)
                    return
                members = runs._members(waiting.run)
                retained = (p for p in (waiting, *waiting.followers) if p.member in members)
                if any(not self._valid(p) or not getattr(p.member.session, 'in_dungeon_run', False)
                       for p in retained):
                    self.waiting.pop(id(session), None)
                    return
                if any(int(getattr(peer.session, 'dungeon_clear_phase', 0) or 0) < 2 for peer in members):
                    return
                self.waiting.pop(id(session), None)
        if waiting is not None:
            # Reuse the route's ordinary rejection handling if membership
            # changes after the metadata lock has been released.
            response = route(runs.original, waiting.opcode, waiting.body, session)
            if response is not None:
                sender = runs._sender(waiting.member, client)
                for packet in response[0]:
                    sender.sendall(packet)
            return
        with runs._metadata():
            plan = self.jobs.get(id(session))
            if plan is None:
                return
            member = plan.member
            if (member.session is not session or member.selection[0].client is not client
                    or runs.server.account_id != member.account_id
                    or not self._valid(plan, completed=plan.packets is None)):
                self.jobs.pop(id(session), None)
                if self.pending.get(id(session)) is plan:
                    self.pending.pop(id(session), None)
                return
            self.pending[id(session)] = plan
        if plan.packets is None:
            try:
                packets, _note = self._handler(plan.opcode)(plan.body, session=session)
            except BaseException:
                self.forget(session)
                raise
            with runs._metadata():
                empty_committed = (not packets and not getattr(session, 'in_dungeon_run', False)
                    and not getattr(session, 'in_dungeon_select', False))
                if (not self._valid(plan) or getattr(session, 'in_dungeon_run', False)
                        or getattr(session, 'in_dungeon_select', False) or not packets):
                    self.forget(session)
                    if empty_committed:
                        raise RaidError('native follower return changed scene without wire responses; recipient return not committed')
                    return
                plan.packets = tuple(packets)
        # Each original frame retains its identity through a partial-send retry.
        sender = runs._sender(member, client)
        for packet in plan.packets[plan.sent:]:
            sender.sendall(packet, on_sent=lambda sent: self._follower_sent(plan, session, sent))
        finished = False
        with runs._metadata():
            if plan.sent == len(plan.packets) and self.jobs.get(id(session)) is plan:
                self.jobs.pop(id(session), None)
                if self.pending.get(id(session)) is plan:
                    self.pending.pop(id(session), None)
                finished = True
        if finished:
            runs.confirm_town(session)


class RaidSquadRuns(NormalPartyRuns):
    inline_raid_handoffs = True
    _entry_wait = None
    _close_events = False
    _close_phases = False

    def __init__(self, hooks):
        self.hooks, self.service = hooks, hooks.battle.service
        self.original = self.service.server
        super().__init__(_Parties(hooks))
        self.completed_returns = _CompletedReturns(self)
        self.expired_returns = _ExpiredReturns(self)
        self._entry_replays = {}
        self._entry_wait = EntryWait.configured(self)
        self._party_updates = {}
        self._guard_close = getenv('USDOF_P4_RAID_CLOSE_GUARD', '1') == '1'
        self._close_events = self._guard_close and getenv('USDOF_P4_CLOSE_EVENT', '1') == '1'
        self._close_phases = self._close_events and getenv('USDOF_P4_CLOSE_PHASES', '1') == '1'
        self.parties.returns = self.completed_returns
        if getattr(self.service.native_lobby, '_squad_returns', None) is not None:
            raise RaidError('raid squad return receipt observer already installed')
        self.service.native_lobby._squad_returns = self.completed_returns
        self.profile_builder = lambda _server, member: build_profiles(self.original, member)

    def _member_life(self, run, cycle, member, *, reconstruct=False):
        revision, alive = getattr(member.session, 'dungeon_life_event', (0, 1))
        if reconstruct:
            dead = (getattr(member.session, 'dungeon_death_pending', False)
                    and getattr(member.session, 'dungeon_death_actor_id', None) == (member.character_id & 0xffff))
            alive = 0 if dead else None
        return revision, alive

    def _scene_jobs(self, session, connection, jobs):
        # A job may have been popped immediately before the close observer
        # starts. Mark execution, or return the original job to its owner.
        source = super()._scene_jobs(session, connection, jobs)
        if not self._close_phases or not jobs:
            yield from source
            return
        for job in source:
            member, kind, run, cycle, body = job
            if kind not in ('prepare', 'stage', 'send', 'loading', 'release_loading', 'project'):
                yield job
                continue
            with self._metadata():
                if not run.active or run.cycle is not cycle or not self._owned(run, member):
                    continue
                guard = getattr(run, '_close_guard', None)
                if (getattr(run, '_closing_room', None) is not None
                        or (guard and guard[0] not in run.departed and self.parties.clock() < guard[1])):
                    self._queue(member, kind, run, cycle, body)
                    continue
                run._phase_busy = getattr(run, '_phase_busy', 0) + 1
            try:
                yield job
            finally:
                with self._metadata():
                    run._phase_busy -= 1

    def _closing_cleanup_pending(self, run):
        # Never confer validity. Only postpone maintenance cancellation while
        # one verified closed socket awaits cleanup in a fully projected idle room.
        if not self._guard_close:
            return False
        try:
            event = getattr(run, '_closing_room', None)
            if event is not None:
                return event.matches(self)
            return self._single_close_in_room(run)
        except (AttributeError, TypeError, IndexError, KeyError, ValueError, OSError, RaidError):
            return False

    def _single_close_in_room(self, run):
        from .native_connection import NativeConnectionDirectory, _Connection
        from .shared_world import SharedRunWorld
        from .dungeon_adapter import RaidRunBridge, _Group, _Record, RunBinding
        from .runtime import RunTicket
        cycle, party = run.cycle, run.party
        if (type(cycle) is not Cycle or cycle.kind not in ('entry', 'move')
                or run.move_intent is not None or run.move_waiters or any(run.deaths.values())):
            return False
        phase = None
        if (not cycle.committed or cycle.projected != self._connections(run)
                or cycle.loaded != cycle.projected):
            if not self._close_phases:
                return False
            from .squad_close_phase import ClosePhase
            phase = ClosePhase.capture(self, run)
            if phase is None:
                return False
        room = phase.room if phase else cycle.room
        ordinary = self.service.ordinary_party
        if (ordinary._parties.get((id(party.entry), party.group)) is not party
                or self.service.raids.get(party.entry.domain.raid_key) is not party.entry):
            return False
        directory = self.original.native_game_connections
        bridge = self.hooks.bridge
        if type(directory) is not NativeConnectionDirectory or type(bridge) is not RaidRunBridge:
            return False
        closing, shared = None, None
        for m in self._members(run):
            c, s = m.selection[0], m.session
            key = id(s)
            frozen = self.service._raid_sessions.get(key)
            record = bridge._records.get(key)
            if type(record) is not _Record or record.retired or record.session is not s:
                return False
            binding = record.binding
            ticket = binding.ticket
            group = bridge._groups.get(ticket.run_id)
            battle = party.entry.domain._battle
            if (type(c) is not _Connection or type(group) is not _Group
                    or type(binding) is not RunBinding or type(ticket) is not RunTicket
                    or not group.accepted or group.cleared or group.ticket is not ticket
                    or group.raid is not party.entry.domain or record.raid is not group.raid
                    or group.records.get(m.character_id) is not record
                    or (shared is not None and group is not shared)
                    or ticket.instance_id != battle.instance_id or ticket.phase != battle.phase
                    or battle.status != 'active' or ticket.dungeon_id != run.dungeon_id
                    or s.selected_dungeon_id != ticket.dungeon_id or binding.owner != m.identity
                    or binding.run_generation != run.generations.get(c)
                    or SharedRunWorld.room_key(s) != room or room not in record.entered_rooms
                    or (phase is None and self._jobs.get(c)) or self._current(s) is not run
                    or frozen is None or frozen[0] is not s or frozen[1] is not party.entry
                    or frozen[2:4] != (m.character_id, m.account_id)
                    or frozen[4] is not m.identity.generation
                    or self.service.current(m.character_id) is not party.entry
                    or getattr(s, '_raid_selected_epoch', None) is not frozen[4]
                    or getattr(s, 'selected_character_id', None) != m.character_id
                    or getattr(s, 'account_id', None) != m.account_id
                    or getattr(s, 'login_session_id', None) != c.login_session_id
                    or getattr(s, 'selected_channel_id', None) != m.selection[3]
                    or getattr(s, 'chat_selection_generation', 0) != m.selection[5]
                    or getattr(s, 'dungeon_run_generation', None) != run.generations.get(c)
                    or not getattr(s, 'in_dungeon_run', False)
                    or not any(seat.session is s and seat.slot == m.slot and seat.epoch is frozen[4]
                               for seat in party.members)):
                return False
            shared = group
            if self._live(m):
                continue
            if (closing is not None or directory._retired.get(key) is not c
                    or directory._connections.get(key) is not None):
                return False
            if c.closing is not True:
                fd = c.client.fileno()
                if (c.closing is not False or type(fd) is not int or fd >= 0
                        or getattr(s, '_native_close_pending', None) is not c.owner):
                    return False
            closing = c
        if closing is None or len(self._members(run)) < 2:
            return False
        now = self.parties.clock()
        previous = getattr(run, '_close_guard', None)
        if previous is None or previous[0] is not closing:
            # The original 250 ms path is retained for standalone guard users.
            # One deadline spans fd retirement, callback and final recheck.
            run._close_guard = (closing, now + (1.0 if self._close_events else 0.25))
        return now < run._close_guard[1]

    def _valid(self, run):
        if self._close_events and getattr(run, '_closing_room', None) is not None:
            # Maintenance can defer cancellation but cannot grant any new rights.
            return False
        directory = getattr(self.service, 'ordinary_party', None)
        entry, party = run.party.entry, run.party
        current = directory._parties.get((id(entry), party.group)) if directory is not None else None
        if (not run.active or current is None or self.service.raids.get(entry.domain.raid_key) is not entry
                or current.generation != party.generation or current.party_id != party.party_id):
            return False
        survivors = self._members(run)
        if current is not party:
            if not run.departed:
                return False
            if len(current.members) != len(survivors):
                return False
        valid = all(self._live(m) and self.service.current(m.character_id) is entry
            and getattr(m.session, '_raid_selected_epoch', None) is m.identity.generation
            and any(seat.session is m.session and seat.slot == m.slot
                and seat.epoch is m.identity.generation for seat in current.members) for m in survivors)
        if valid:
            run.party = current
            if current is not party:
                for member in survivors:
                    key = id(member.session)
                    pending = self._party_updates.get(key)
                    host_changed = current.host_character_id != party.host_character_id
                    if pending is not None and pending[0] is run:
                        host_changed = host_changed or pending[2]
                    self._party_updates[key] = (run, current, host_changed)
        return valid

    def _start(self, body, session, *, returning=False):
        # The 500 ms budget includes readiness checks. A ready party is never
        # delayed or timed out by this optional publication wait.
        started = (self.parties.clock() if self._entry_wait and not returning
                   and self._entry_wait.delay == 0.5 else None)
        retry = None
        if self._entry_wait and not returning:
            retry = self._entry_wait.duplicate(session, body)
            if retry is True:
                return [], 'raid squad entry already waiting for publication'
        if getattr(session, 'selected_channel_id', None) not in (23, 32):
            return None
        with self._metadata():
            current = self._current(session)
        if current is not None:
            if current.active and current.dungeon_id == 218:
                target = self.hooks.native_entry_target(session)
                if target in range(221, 225):
                    return self._start_hatchery(body, session, current)
                if target is None and self.hooks.has_native_entry_intent(session):
                    # Let native SELECT reject an unconfirmed portal and
                    # release the client's waiting UI, as on the solo path.
                    return None
            if getattr(session, 'in_dungeon_run', False) or current.active:
                return [], 'raid squad entry already queued or active'
            return [], 'raid squad cancellation pending'
        ordinary = getattr(self.service, 'ordinary_party', None)
        if ordinary is None:
            return None
        party = ordinary.current(session, auto=False)
        if party is None or len(party.members) < 2:
            return None
        if party.host_character_id != session.selected_character_id:
            raise RaidError('only the actual raid squad host may choose its dungeon')
        raw = bytes(body)
        parsed = load_chain('flow-dungeon_enter.py').parse_0010_plain(raw)
        dungeon = parsed['dungeon_id']
        if type(dungeon) is not int or not 1 <= dungeon <= 65535 or parsed['difficulty'] not in range(6):
            raise RaidError('invalid raid squad dungeon selection')
        if party.entry.domain.battle is None:
            raise RaidError('raid admission must finish before squad dungeon entry')
        connections = self.original.native_game_connections
        members = tuple(Participant(connections.chat_selection(seat.session), seat.slot,
            seat.character_id, seat.account_id,
            OwnerIdentity(seat.character_id, str(seat.account_id),
                seat.session.selected_channel_id, seat.epoch)) for seat in party.members)
        if any(getattr(m.session, 'in_dungeon_run', False) for m in members):
            waiting = [m for m in members if getattr(m.session, 'in_dungeon_run', False)]
            if all((plan := self.completed_returns.jobs.get(id(m.session))) is not None
                   and plan.run.party is party for m in waiting):
                old = self._entry_replays.get(id(session))
                replay = (session, party, connections.chat_selection(session), raw)
                if old is not None and old[:4] != replay:
                    raise RaidError('raid retry changed while waiting for actual squad departure')
                if old is None:
                    queued_at = monotonic()
                    self._entry_replays[id(session)] = replay + (queued_at + 30, queued_at)
                return [], 'raid retry waits for every actual completed departure'
            raise RaidError('every raid squad member must leave its previous dungeon first')
        if retry:
            with self.service._lock:
                if (party is not retry.party or not self._entry_wait._live(retry)
                        or not ordinary.ready(session) or not self._entry_wait._published(retry)):
                    raise RaidError('expired selection cannot resume an unfinished publication')
                return self._reserve_entry(party, members, raw, dungeon)
        if not ordinary.ready(session):
            if (self._entry_wait and not returning and id(session) not in self._entry_replays
                    and self._entry_wait.defer(session, party, members, raw, dungeon, started=started)):
                return [], 'raid squad entry waits for pending peer publication'
            raise RaidError('raid squad peer publication is not ready')
        return self._reserve_entry(party, members, raw, dungeon)

    def _reserve_entry(self, party, members, raw, dungeon):
        cycle = Cycle('entry', raw, monotonic()+30, first=members[0])
        run = Run(party, members, dungeon, None, Ticket(uuid4().hex, dungeon, members), cycle)
        # Serialize the final roster check and reservation with a manager edit.
        with self.service._lock, self._metadata():
            if not self._valid(run) or any(self._current(m.session) is not None for m in members):
                raise RaidError('raid squad membership changed during entry preflight')
            # Reserve atomically on every path, including a fresh click just
            # after expiry. No consumer can take a job until both locks exit.
            sizes = {m.selection[0]: len(self._jobs.get(m.selection[0], ())) for m in members}
            try:
                for member in members:
                    self._runs[id(member.session)] = (member.session, run)
                    self._queue(member, 'prepare', run, cycle)
            except Exception:
                for member in members:
                    if self._current(member.session) is run:
                        self._runs.pop(id(member.session))
                    conn = member.selection[0]
                    rows = self._jobs.get(conn)
                    if rows is not None and len(rows) > sizes[conn]:
                        del rows[sizes[conn]:]
                        if not rows:
                            self._jobs.pop(conn)
                raise
        return [], 'raid squad entry queued on each actual account connection'

    def _start_hatchery(self, body, session, current):
        with self._metadata():
            if not self._valid(current):
                raise RaidError('raid squad membership changed before hatchery entry')
            first = self._member(current, session)
            if current.party.host_character_id != first.character_id:
                return [], 'raid hatchery entry waits for the squad host'
            members = self._members(current)
            old_cycle = current.cycle
            if current.move_intent is not None or old_cycle.projected != self._connections(current):
                raise RaidError('raid squad must finish loading the Energy entrance first')
        source = self.hooks.squad_hatchery_source(session, tuple(m.session for m in members))
        _, dungeon, room = source
        raw = bytes(body)
        parsed = load_chain('flow-dungeon_enter.py').parse_0010_plain(raw)
        requested = parsed['dungeon_id']
        if (parsed['difficulty'] not in range(6)
                or requested not in (0, dungeon) and not (requested and requested > 0x1000)):
            raise RaidError('raid squad SELECT disagrees with its hatchery entrance')
        cycle = _HatcheryCycle('entry', raw, self.parties.clock() + 30, first=first, source=source,
                               source_run=current, requester=first)
        run = Run(current.party, members, dungeon, None, Ticket(uuid4().hex, dungeon, members), cycle)
        with self._metadata():
            if (current.cycle is not old_cycle or old_cycle.room != room or not self._valid(current)
                    or current.move_intent is not None or self._members(current) != members
                    or any(not self._scene(current, member) for member in members)):
                raise RaidError('raid squad room changed before hatchery entry')
            current.active = False
            for member in members:
                self._jobs.pop(member.selection[0], None)
                self._runs[id(member.session)] = (member.session, run)
                self._queue(member, 'prepare', run, cycle)
        return [], 'raid squad hatchery entry queued on each actual account connection'

    def route(self, opcode, body, session):
        if self._entry_wait and opcode in (0x0f, 0x84):
            self._entry_wait.forget(session)
        if opcode in (0x07, 0x57f):
            self.forget(session)
            return None
        if opcode == 0x2d and len(body) >= 2:
            with self._metadata():
                run = self._current(session)
                cells = getattr(session, 'dungeon_required_cells', ())
                if run is not None and cells and tuple(bytes(body)[:2]) not in cells:
                    self._member(run, session)
                    return [self.server._codec_response(1, 0x2d, b'\0')], 'raid door destination outside actual maze; native wait released'
        result = self.completed_returns.route(opcode, body, session)
        if result is not None:
            return result
        if self._close_phases and opcode == 0x25:
            with self._metadata():
                run = self._current(session)
                event = getattr(run, '_closing_room', None)
                if event is not None and event.phase is not None:
                    member = self._member(run, session)
                    if event.phase.moving or member.selection[0] in run.cycle.loading_tails:
                        return [], 'raid close ignores duplicate or previous room loading'
                return super().route(opcode, body, session)
        if self._close_events and opcode == 0x2d:
            # Make this check atomic with insertion into move_waiters. Never
            # replay a door request against a different roster.
            with self._metadata():
                run = self._current(session)
                if getattr(run, '_closing_room', None) is not None:
                    self._member(run, session)
                    return [self.server._codec_response(1, 0x2d, b'\0')], 'raid close in progress; native wait released'
                return super().route(opcode, body, session)
        return super().route(opcode, body, session)

    def forget(self, session):
        if self._entry_wait:
            self._entry_wait.forget(session)
        self._entry_replays.pop(id(session), None)
        if self.expired_returns.pending.pop(id(session), None) is not None:
            self.expired_returns._event('session_forgotten')
        self.completed_returns.forget(session)
        return super().forget(session)

    def pump(self, session, client):
        if self.original.account_id != getattr(session, 'account_id', None):
            return
        self.expired_returns.pump(session, client)
        self.completed_returns.pump(session, client)
        if self._entry_wait:
            self._entry_wait.pump(session, client)
        replay = self._entry_replays.get(id(session))
        if replay is not None:
            owner, party, selection, raw, deadline, queued_at = replay
            ordinary = self.service.ordinary_party
            if (owner is not session or monotonic() >= deadline
                    or self.original.native_game_connections.chat_selection(session) != selection
                    or ordinary.current(session, auto=False) is not party):
                self._entry_replays.pop(id(session), None)
                self._log_retry_wait(session, queued_at, 'expired_or_changed')
            elif (not any(getattr(seat.session, 'in_dungeon_run', False) for seat in party.members)
                    and ordinary.ready(session)):
                self._entry_replays.pop(id(session), None)
                self._log_retry_wait(session, queued_at, 'ready')
                packets, _note = self._start(raw, session, returning=True)
                for packet in packets:self._sender(self._member(self._current(session),session),client).sendall(packet)
        context = self.hatchery_departures(session)
        if context is not None:
            for packet in self.hooks.refresh_hatchery_entry(session, *context):
                self._sender(self._member(self._current(session), session), client).sendall(packet)
        result = super().pump(session, client)
        self._publish_active_party(session, client)
        return result

    def _log_retry_wait(self, session, queued_at, result):
        if self.trace_entry_timing and callable(log := getattr(self.original, 'log', None)):
            log('[PartyRun/Timing] cid=%s stage=raid_retry_wait elapsed_ms=%.1f result=%s' %
                (session.selected_character_id, (monotonic() - queued_at) * 1000, result))

    def _publish_active_party(self, session, client):
        key = id(session)
        with self._metadata():
            pending = self._party_updates.get(key)
            if pending is None:
                return
            run, party, host_changed = pending
            if self._current(session) is not run or not run.active:
                self._party_updates.pop(key, None)
                return
            member = self._member(run, session)
            if (member.selection[0].client is not client or not self._scene(run, member)
                    or member.selection[0] not in run.cycle.projected or run.party is not party):
                return
            roster = self.parties._roster(party)
            host_slot = next(seat.slot for seat in party.members if seat.character_id == party.host_character_id)
        sender = self._sender(member, client)
        sender.sendall(self.original._codec_response(0, 9, roster))
        if host_changed:
            sender.sendall(self.original._codec_response(0, 0x1a, bytes((host_slot,))))
        with self._metadata():
            if self._party_updates.get(key) is pending:
                self._party_updates.pop(key, None)

    def detach(self, session):
        # A portal handoff can retain its current Energy survivors. Normal
        # first entry still requires every member of the frozen roster.
        with self._metadata():
            self._party_updates.pop(id(session), None)
            run = self._current(session)
            if run is not None and isinstance(run.cycle, _HatcheryCycle):
                return super().detach(session, continue_entry=True)
            if run is not None and run.active:
                records = [self.hooks.bridge._records.get(id(m.session)) for m in self._members(run)]
                if any(r is not None and not self.hooks.bridge._groups[r.binding.ticket.run_id].accepted
                       for r in records):
                    self._cancel(run, 'raid member left before initial loading acceptance')
            return super().detach(session, continue_move=True)

    def hatchery_departures(self, session):
        with self._metadata():
            run = self._current(session)
            if (run is None or not run.active or not run.departed
                    or not isinstance(run.cycle, _HatcheryCycle)):
                return None
            source, destination, _ = run.cycle.source
            return source, destination, tuple(m.character_id for m in run.participants
                                              if m.selection[0] in run.departed)

    def confirm_town(self, session):
        if self.hooks.bridge.current(session) is None and not getattr(session, 'in_dungeon_run', False):
            self.detach(session)

    def _sender(self, member, client):
        return _RecipientSender(self, member.session, client)

    def _prepare(self, member, run, cycle, client):
        if isinstance(cycle, _HatcheryCycle):
            with self._metadata():
                if (not self._owned(run, member) or member.selection[0] in cycle.prepared
                        or member.selection[0] in cycle.preparing):
                    return
                if member is not cycle.first and cycle.first.selection[0] not in cycle.prepared:
                    self._queue(member, 'prepare', run, cycle)
                    return
            try:
                self.hooks.arm_squad_hatchery(member.session, cycle.source)
                return super()._prepare(member, run, cycle, client)
            except HatcheryClosed:
                if not self._restore_energy_before_handoff(run, cycle):
                    raise
                if member is cycle.requester:
                    self._sender(member, client).sendall(self.original._codec_response(1, 0x10, b'\0\x13\0'))
                return
        return super()._prepare(member, run, cycle, client)

    def _commit_prepared(self, run, cycle):
        if isinstance(cycle, _HatcheryCycle):
            # The first prepared connection may leave before its peers begin.
            # Preserve the Energy run until every remaining connection moves.
            cycle.source_run = None
        super()._commit_prepared(run, cycle)

    def _restore_energy_before_handoff(self, run, cycle):
        with self._metadata():
            source = cycle.source_run
            members = self._members(run)
            if (source is None or not run.active or run.cycle is not cycle or cycle.preparing
                    or cycle.prepared or cycle.committed or not members
                    or any(self._current(m.session) is not run
                           or getattr(m.session, 'selected_dungeon_id', None) != source.dungeon_id
                           or source.generations.get(m.selection[0]) != getattr(m.session, 'dungeon_run_generation', None)
                           for m in members)):
                return False
            if any(self._current(m.session) is not None for m in run.participants if m.selection[0] in run.departed):
                return False
            run.active = False
            source.active = True
            for member in run.participants:
                self._runs[id(member.session)] = (member.session, source)
                if member.selection[0] in run.departed:
                    super().detach(member.session)
                else:
                    self._jobs.pop(member.selection[0], None)
            return True

    def _stage_start(self, m, run, cycle, client):
        return super()._stage_start(m, run, cycle, self._sender(m, client))

    def _send_start(self, m, run, cycle, client):
        return super()._send_start(m, run, cycle, self._sender(m, client))

    def _loading(self, m, run, cycle, body, client):
        return super()._loading(m, run, cycle, body, self._sender(m, client))

    def _release_loading(self, m, run, cycle, client):
        return super()._release_loading(m, run, cycle, self._sender(m, client))

    def _project(self, m, run, cycle, client):
        return super()._project(m, run, cycle, self._sender(m, client))

    def _restore(self, m, run, client):
        return super()._restore(m, run, self._sender(m, client))

    def _drain_deaths(self, session, client):
        # RaidTransportHooks drains typed shared deaths on the recipient loop.
        return


def route(server, opcode, body, session):
    runs = getattr(server, 'raid_squad_runs', None)
    if runs is None or session is None:
        return None
    try:
        return runs.route(opcode, body, session)
    except (RaidError, ValueError) as exc:
        packets = [server._codec_response(1, 0x10, b'\0\x13\0')] if opcode == 0x10 else []
        return packets, 'raid squad rejected: ' + str(exc)
