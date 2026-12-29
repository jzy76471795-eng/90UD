"""Optional close checkpoints. No synthetic loading receipt, ticket or room."""
from dataclasses import dataclass
from game.normal_party_run import Cycle
from .dungeon_adapter import _ENTRY, _LOADING


@dataclass(frozen=True)
class ClosePhase:
    source: Cycle
    room: tuple
    moving: bool
    visits: tuple

    @classmethod
    def capture(cls, runs, run):
        cycle = run.cycle
        moving = not cycle.committed
        source = cycle.previous if moving else cycle
        if type(source) is not Cycle or source.room is None:
            return None
        bridge = runs.hooks.bridge
        visits = []
        for m in runs._members(run):
            record = bridge._records.get(id(m.session))
            if record is None:
                return None
            visits.append((m.selection[0], record.loading_cycle, record.loading_room))
        phase = cls(source, source.room, moving, tuple(visits))
        return phase if phase.valid(runs, run) else None

    def valid(self, runs, run, closing=None):
        cycle = run.cycle
        room = self.source
        if (type(cycle) is not Cycle or cycle.kind not in ('move', 'entry')
                or (cycle.kind == 'move' and type(cycle.previous) is not Cycle)
                or not runs.parties.clock() < cycle.expires or cycle.preparing
                or getattr(run, '_phase_busy', 0) or not room.committed or room.room != self.room):
            return False
        if self.moving:
            # Before the first native door handler, all players still own the
            # old room. Never resume partially prepared or mixed-room moves.
            if (cycle.kind != 'move' or cycle.previous is not room or cycle.committed
                    or cycle.room is not None or cycle.prepared or cycle.profiles
                    or cycle.staged or cycle.sent or cycle.loading_tails or cycle.loaded
                    or cycle.projected or cycle.first not in runs._members(run)):
                return False
        elif cycle is not room:
            return False
        live = runs._connections(run)
        if (not live or room.staged != live or room.sent != live
                or not room.projected <= room.loaded <= set(room.loading_tails) <= live
                or (room.loaded and set(room.loading_tails) != live)
                or (room.projected and room.loaded != live)
                or ((self.moving or cycle.kind == 'entry') and room.loaded != live)
                or (self.moving and room.projected != live)):
            return False
        for m in runs._members(run):
            c, s = m.selection[0], m.session
            if c is closing:
                continue
            if (getattr(s, '_pending_room', None) or id(s) in runs.parties.returns.pending
                    or getattr(s, 'dungeon_clear_phase', None) != 0):
                return False
            record = runs.hooks.bridge._records.get(id(s))
            if (record is None or record.retired or record.session is not s
                    or record.clear_gate is not None or record.settlement_guarded
                    or record.settlement_prepared or record.settlement_sent or record.proof is not None
                    or record.entry_sent != _ENTRY or self.room not in record.sent_rooms
                    or self.room not in record.entered_rooms or record.loading_cycle < 1
                    or not any(peer is c and visit == record.loading_cycle and state is record.loading_room
                               for peer, visit, state in self.visits)
                    or runs.hooks.bridge._room(s, record.loading_room) != self.room):
                return False
            # These are actual bridge write receipts, not client loading flags.
            tails = c in room.loading_tails
            expected = _LOADING if c in room.loaded else {(1, 0x25)} if tails else set()
            if (record.loading_requested != tails or record.loading_sent != expected
                    or (tails and not room.loading_tails[c])):
                return False
            if self.moving:
                allowed = {'prepare'}
            elif c in room.projected:
                allowed = set()
            elif c in room.loaded:
                allowed = {'project'} if room.loaded == live else set()
            elif tails:
                allowed = {'release_loading'} if set(room.loading_tails) == live else set()
            else:
                allowed = {'loading'}
            jobs = runs._jobs.get(c, ())
            if (len(jobs) > 1 or any(owner is not m or kind not in allowed
                    or actual is not run or target is not cycle for owner,kind,actual,target,_ in jobs)):
                return False
        return True
