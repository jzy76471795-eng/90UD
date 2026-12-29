"""A close observer scoped to one accepted raid room.

The observer never admits a member or changes the ticket. An exact connection
has already been retired when this starts. Metadata locks protect the marker,
not the cleanup itself; no waiter sleeps and no worker or timer is created.
"""
from dataclasses import dataclass

from .shared_world import SharedRunWorld


@dataclass(frozen=True, eq=False)
class ClosingRoom:
    run: object
    cycle: object
    party: object
    connection: object
    closing_record: object
    survivors: tuple
    group: object
    ticket: object
    room: tuple
    deadline: float
    phase: object = None

    @classmethod
    def begin(cls, runs, connection):
        with runs._metadata():
            run = runs._current(connection.session)
            if (not run or not run.active or getattr(run, '_closing_room', None) is not None
                    or not runs._single_close_in_room(run)
                    or run._close_guard[0] is not connection):
                return None
            bridge = runs.hooks.bridge
            closing = bridge._records[id(connection.session)]
            ticket = closing.binding.ticket
            group = bridge._groups[ticket.run_id]
            survivors = tuple((m, bridge._records[id(m.session)])
                              for m in runs._members(run) if m.selection[0] is not connection)
            phase = None
            if runs._close_phases and run.cycle.projected != runs._connections(run):
                from .squad_close_phase import ClosePhase
                phase = ClosePhase.capture(runs, run)
                if phase is None:
                    return None
            event = cls(run, run.cycle, run.party, connection, closing, survivors,
                        group, ticket, phase.room if phase else run.cycle.room,
                        run._close_guard[1], phase)
            if not event.matches(runs):
                return None
            run._closing_room = event
            return event

    def matches(self, runs, *, complete=False):
        """Do not depend on the departing player's bridge during teardown."""
        run, cycle, entry = self.run, self.cycle, self.party.entry
        service, bridge = runs.service, runs.hooks.bridge
        raid = entry.domain
        battle = raid._battle
        c = self.connection
        network = runs.original.native_game_connections
        key = id(c.session)
        if (runs.parties.clock() >= self.deadline or not run.active or run.cycle is not cycle
                or (self.phase is None and cycle.room != self.room)
                or (self.phase is not None and not self.phase.valid(runs, run, c))
                or run.move_intent or run.move_waiters or any(run.deaths.values())
                or service.raids.get(raid.raid_key) is not entry or battle is None
                or battle.status != 'active' or battle.instance_id != self.ticket.instance_id
                or battle.phase != self.ticket.phase or self.ticket.dungeon_id != run.dungeon_id
                or bridge._groups.get(self.ticket.run_id) is not self.group
                or self.group.ticket is not self.ticket or self.group.raid is not raid
                or not self.group.accepted or self.group.cleared
                or network._retired.get(key) is not c or network._connections.get(key) is not None
                or not c.closing or self.closing_record.session is not c.session
                or self.closing_record.binding.ticket is not self.ticket):
            return False
        # A replacement seat or changed scene is never made valid by a close.
        current = service.ordinary_party._parties.get((id(entry), self.party.group))
        if (current is None or current.entry is not entry or current.generation != self.party.generation
                or current.party_id != self.party.party_id):
            return False
        if current is not self.party:
            # _replace_members keeps the surviving Seat objects, re-elects
            # the first remaining slot only when the old host left, and
            # increments revision once. Reject any intervening roster edit.
            expected = sorted((seat for seat in self.party.members if seat.session is not c.session),
                              key=lambda seat: seat.slot)
            host = self.party.host_character_id
            if expected and all(seat.character_id != host for seat in expected):
                host = expected[0].character_id
            if (current.revision != self.party.revision + 1 or current.host_character_id != host
                    or len(current.members) != len(expected)
                    or any(a is not b for a, b in zip(current.members, expected))):
                return False
        if complete or current is not self.party:
            if (len(current.members) != len(self.survivors)
                    or c not in run.departed or runs._current(c.session) is not None
                    or key in service._raid_sessions or key in bridge._records
                    or not self.closing_record.retired):
                return False
        if complete and (current is self.party or c in cycle.loaded or c in cycle.projected):
            return False
        for m, record in self.survivors:
            s, peer = m.session, m.selection[0]
            frozen = service._raid_sessions.get(id(s))
            admitted = next((member for member in self.ticket.participants
                             if member.character_id == m.character_id), None)
            if (peer in run.departed or (self.phase is None and (
                    peer not in cycle.projected or peer not in cycle.loaded or runs._jobs.get(peer)))
                    or not runs._scene(run, m)
                    or s.selected_dungeon_id != run.dungeon_id or s.selected_character_id != m.character_id
                    or s.account_id != m.account_id or s.selected_channel_id != m.selection[3]
                    or SharedRunWorld.room_key(s) != self.room or self.room not in record.entered_rooms
                    or frozen is None or frozen[0] is not s or frozen[1] is not entry
                    or frozen[2:4] != (m.character_id, m.account_id)
                    or frozen[4] is not m.identity.generation or s._raid_selected_epoch is not frozen[4]
                    or admitted is None or admitted.account_id != str(m.account_id)
                    or raid._members.get(m.character_id) != admitted
                    or service.current(m.character_id) is not entry
                    or not any(seat.session is s and seat.slot == m.slot and seat.epoch is frozen[4]
                               and seat.character_id == m.character_id and seat.account_id == m.account_id
                               for seat in current.members)
                    or record.retired or record.session is not s or record.raid is not raid
                    or bridge._records.get(id(s)) is not record
                    or self.group.records.get(m.character_id) is not record
                    or record.binding.ticket is not self.ticket or record.binding.owner != m.identity
                    or record.binding.run_generation != run.generations.get(peer)):
                return False
        return True

    def finish(self, runs, succeeded):
        # Only the close callback that installed this marker may consume it.
        with runs._metadata():
            run = self.run
            if getattr(run, '_closing_room', None) is not self:
                return
            del run._closing_room
            run._close_guard = None
            if not run.active or run.cycle is not self.cycle:
                return
            confirmed = False
            try:
                confirmed = succeeded and self.matches(runs, complete=True) and runs._valid(run)
            finally:
                if not confirmed:
                    runs._cancel(run, 'raid close cleanup could not confirm surviving seats')
