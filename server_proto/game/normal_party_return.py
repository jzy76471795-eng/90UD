"""Retire an ordinary mid-run leaver after an accepted town-side request.

The existing native return and town handlers run on this account's socket
thread with no party lock held. Sending a town transition is only an intent;
the same live selection must later report an accepted town position or area.
Completion returns and selector cancellation retain their existing handlers.
"""
from dataclasses import dataclass

@dataclass(frozen=True)
class ReturnTicket:
    owner: tuple
    party: object
    generation: int
    keep_party: bool = False


class PartyReturns:
    def __init__(self, parties):
        self.parties = parties
        self.pending = {}
        self.jobs = {}
        self.waiting = {}

    def _current(self, ticket):
        session = ticket.owner[0].session
        return (self.parties._live(ticket.owner)
                and self.parties._parties.get(id(session)) is ticket.party
                and ticket.owner in ticket.party.members.values()
                and int(getattr(session, 'dungeon_run_generation', 0) or 0) == ticket.generation)

    def forget(self, session):
        self.pending.pop(id(session), None)
        self.jobs.pop(id(session), None)
        self.waiting.pop(id(session), None)

    def _remaining_return_members(self, wait, owner):
        members, roster, _, _ = wait
        leader = roster[0]
        current = tuple(leader.party.members.values())
        if (leader.owner != owner or leader.party.owner != owner
                or not all(member in members for member in current)):
            return None
        retained = tuple(ticket for ticket in roster if ticket.owner in current)
        if (not retained or retained[0] is not leader
                or not all(self._current(t) and getattr(t.owner[0].session, 'in_dungeon_run', False)
                           for t in retained)):
            return None
        return retained

    def _handler(self, opcode):
        if opcode == 0x48:
            return self.parties.server._handle_opcode_0048
        return (self.parties.server._handle_giveup_game_002a if opcode == 42
                else self.parties.server._handle_back_2_village_0084)

    def leave(self, opcode, body, session, *, explicit_party_leave=False, expected=None):
        parties = self.parties
        follow_up = False
        if opcode == 0x48:
            from game.chain_loader import load_chain
            eplp = load_chain('opcode0048-eplp_command.py')
            state, option = eplp._parse_eplp(body)
            # Only a committed settlement choice may release the shared scene.
            # Option 0 still invokes the native linked-dungeon path per account.
            follow_up = option in (0, 1)
            if (state != 1 or option not in (0, 1, 2)
                    or getattr(session, 'altar_final_clear_pending', False)
                    or getattr(session, 'dungeon_tournament_completed', False)
                    or int(getattr(session, 'dungeon_clear_phase', 0) or 0) < 2):
                return None
        with parties._lock:
            if not getattr(session, 'in_dungeon_run', False):
                return None
            owner = parties._owner(session, town=False)
            party = parties._parties.get(id(session))
            generation = int(getattr(session, 'dungeon_run_generation', 0) or 0)
            if party is None or owner not in party.members.values() or generation <= 0:
                return None
            if follow_up:
                if len(party.members) < 2:
                    return None
                if party.owner != owner:
                    return [], 'ordinary group continuation requires its current leader'
                run = parties.runs._current(session)
                if (run is None or not run.active or run.party is not party
                        or not run.cycle.committed or parties.server.account_id != owner[2]
                        or any(parties.runs._current(t[0].session) is not run
                               or not parties._live(t)
                               or not getattr(t[0].session, 'in_dungeon_run', False)
                               or run.generations.get(t[0]) != getattr(t[0].session, 'dungeon_run_generation', None)
                               for t in party.members.values())):
                    return [], 'ordinary group continuation lost its shared scene'
            if expected is not None:
                if self.waiting.get(id(session)) is not expected:
                    return None
                retained = self._remaining_return_members(expected, owner)
                if retained is None:
                    self.waiting.pop(id(session), None)
                    return None
                if any(int(getattr(t.owner[0].session, 'dungeon_clear_phase', 0) or 0) < 2 for t in retained):
                    return None
            completed = int(getattr(session, 'dungeon_clear_phase', 0) or 0) >= 2
            keep_party = completed and party.owner == owner and not explicit_party_leave
            followers = []
            if expected is not None:
                followers = retained[1:]
            elif keep_party:
                for member in party.members.values():
                    peer = member[0].session
                    if member != owner and getattr(peer, 'in_dungeon_run', False):
                        followers.append(ReturnTicket(member, party,
                            int(getattr(peer, 'dungeon_run_generation', 0) or 0), True))
            ticket = ReturnTicket(owner, party, generation, keep_party)
            if keep_party and any(int(getattr(f.owner[0].session, 'dungeon_clear_phase', 0) or 0) < 2 for f in followers):
                self.waiting.setdefault(id(session), (tuple(party.members.values()),
                    (ticket, *followers), opcode, bytes(body)))
                return [], 'completed group return queued until every member result'
            self.waiting.pop(id(session), None)
            self.pending[id(session)] = ticket
            revision = party.revision if follow_up else None
            cause = 'opcode_000d' if explicit_party_leave else {
                42:'opcode_002a', 72:'opcode_0048', 132:'opcode_0084'}.get(opcode,'other')
            parties._note_exit(owner, 'return_group' if keep_party else 'return_individual', cause)
        handler = self._handler(opcode)
        try:
            # Existing account-owned handler may read resources, save or send.
            result = handler(body, session=session)
        finally:
            with parties._lock:
                if (self.pending.get(id(session)) is ticket
                        and (not self._current(ticket) or getattr(session, 'in_dungeon_run', False)
                             or getattr(session, 'in_dungeon_select', False))):
                    self.pending.pop(id(session), None)
        with parties._lock:
            if self.pending.get(id(session)) is ticket and self._current(ticket):
                if follow_up:
                    if (party.revision != revision or party.owner != owner
                            or not all(self._current(f) for f in followers)):
                        return result
                    parties.selectors.remember_return(party, (ticket, *followers))
                for follower in followers:
                    if self._current(follower):
                        # Rebuild only the native state and option on each owner thread.
                        intent = bytes((1, option)) if opcode == 0x48 else b''
                        self.jobs[id(follower.owner[0].session)] = (follower, opcode, intent)
        return result

    def pump(self, owner, client):
        """Run each completed return on its authenticated account socket thread."""
        parties = self.parties
        session = owner[0].session
        resume = False
        with parties._lock:
            wait = self.waiting.get(id(session))
            if wait is not None:
                _, _, opcode, body = wait
                if owner[0].client is not client or parties.server.account_id != owner[2]:
                    return
                retained = self._remaining_return_members(wait, owner)
                if retained is None:
                    self.waiting.pop(id(session), None)
                elif all(int(getattr(t.owner[0].session, 'dungeon_clear_phase', 0) or 0) >= 2 for t in retained):
                    resume = True
        if resume:
            result = self.leave(opcode, body, session, expected=wait)
            if result:
                for packet in result[0]:
                    client.sendall(packet)
            return
        with parties._lock:
            if owner[0].client is not client or parties.server.account_id != owner[2]:
                return
            job = self.jobs.pop(id(owner[0].session), None)
            if job is None:
                return
            ticket, opcode, body = job
            session = owner[0].session
            if (ticket.owner != owner or owner[0].client is not client
                    or parties.server.account_id != owner[2] or not self._current(ticket)
                    or not getattr(session, 'in_dungeon_run', False)
                    or int(getattr(session, 'dungeon_clear_phase', 0) or 0) < 2):
                return
            self.pending[id(session)] = ticket
        handler = self._handler(opcode)
        try:
            packets, _ = handler(body, session=session)
            for packet in packets:
                client.sendall(packet)
        finally:
            with parties._lock:
                if (not self._current(ticket) or getattr(session, 'in_dungeon_run', False)
                        or getattr(session, 'in_dungeon_select', False)):
                    if self.pending.get(id(session)) is ticket:
                        self.pending.pop(id(session), None)

    def confirm_town(self, opcode, session):
        """Called only by an accepted native town position/area handler."""
        parties = self.parties
        with parties._lock:
            ticket = self.pending.get(id(session))
            if ticket is None:
                return None
            if not self._current(ticket):
                self.pending.pop(id(session), None)
                return None
            if (getattr(session, 'in_dungeon_run', False) or getattr(session, 'in_dungeon_select', False)
                    or not 1 <= int(getattr(session, 'cur_town_id', 0) or 0) <= 254
                    or not 0 <= int(getattr(session, 'cur_area_id', 255)) <= 254):
                return None
            self.pending.pop(id(session), None)
            # Survivors retain their run and native slots. Replaying op11
            # would reset a healthy peer transport during this roster update.
            if ticket.keep_party:
                parties.runs.detach(session)
                cards = getattr(parties, 'cards', None)
                if cards is not None:
                    cards.forget(session)
            else:
                parties._remove(ticket.owner, refresh_peers=False, exit_reason='individual_return_confirmed')
        from game.normal_party import _log_route
        _log_route(parties.server, session, opcode,
            'ordinary completed group return confirmed; membership preserved' if ticket.keep_party
            else 'ordinary individual return confirmed; own membership retired')
