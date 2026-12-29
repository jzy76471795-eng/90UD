"""Bounded wait for an owned publication already being delivered.

No worker, timer, new request or admission. Only the original host connection
may advance its SELECT, with the original members and exact request bytes.
"""
from dataclasses import dataclass
from os import getenv

from .native_party import NativePublicationPending
from .protocol import encode_raid_modify
from .runtime import RaidError

_PREFLIGHT_ERRORS = (ValueError, TypeError, RuntimeError, OSError)


@dataclass(frozen=True, eq=False)
class _Request:
    host: object
    party: object
    members: tuple
    clients: tuple
    actors: tuple
    battle: tuple
    selecting: bool
    body: bytes
    dungeon: int
    expires: float


def _in_flight(service, party, actors):
    """Require positive evidence, not a general readiness failure."""
    native, lobby = service.native_party, service.native_lobby
    entry = party.entry
    for actor in actors:
        session = actor.session
        if actor in native._clears or getattr(session, '_raid_native_approval_pending', None) is not None:
            return False
    found = False
    for actor in actors:
        session = actor.session
        try:
            own, snapshot = native._snapshot(session)
        except NativePublicationPending:
            batch = service._lobby_pending.get((id(session), actor.epoch))
            if batch is not None:
                roster = encode_raid_modify(entry.domain.raid_key, 3, members=service.members(entry))
                if (batch[0] is not service._raid_sessions.get(id(session))
                        or batch[1] != (entry.domain.leader_id, entry.name_bytes, roster)
                        or len(batch[3]) >= len(batch[2])):
                    return False
                found = True
                continue
            with lobby._lock:
                if not any((delivery := lobby._deliveries.get((actor, peer))) is not None
                           and not delivery.sent and lobby._delivery_valid(delivery)
                           for peer in actors if peer is not actor):
                    return False
            found = True
            continue
        if own is not actor or snapshot is None or snapshot.clearing or snapshot.actors != actors:
            return False
        if native._sent.get(actor) != snapshot:
            pending = native._pending.get(actor)
            if (pending is None or pending.snapshot != snapshot
                    or not 0 <= pending.next_index < len(pending.packets)):
                return False
            found = True
    return found


class EntryWait:
    @classmethod
    def configured(cls, runs):
        delay = {'250': 0.25, '500': 0.5}.get(getenv('USDOF_P1_ENTRY_WAIT_MS', '500'))
        return cls(runs, delay) if delay else None

    def __init__(self, runs, delay):
        self.runs, self.delay = runs, delay
        self.pending = {}

    def forget(self, session):
        with self.runs._metadata():
            self.pending.pop(id(session), None)

    def duplicate(self, session, body):
        with self.runs._metadata():
            plan = self.pending.get(id(session))
            if plan is None:
                return False
            if (not self.runs._live(plan.host)
                    or plan.host.selection[0].client is not plan.clients[plan.members.index(plan.host)]):
                # Treat a new login's SELECT independently of the old one.
                self.pending.pop(id(session))
                return False
            if plan.body != bytes(body) or self.runs.parties.clock() >= plan.expires:
                self.pending.pop(id(session))
                # An explicit click after expiry may start a fresh, fully
                # ready selection. It may never extend or revive this wait.
                if self.delay == 0.5 and plan.body == bytes(body) and self._live(plan):
                    return plan
                raise RaidError('raid selection changed or expired during publication')
            return True

    def _live(self, plan):
        runs, party = self.runs, plan.party
        service = runs.service
        battle = party.entry.domain.battle
        return (service.ordinary_party._parties.get((id(party.entry), party.group)) is party
                and service.raids.get(party.entry.domain.raid_key) is party.entry
                and battle is not None and (battle.instance_id, battle.phase, battle.status) == plan.battle
                and bool(getattr(plan.host.session, 'in_dungeon_select', False)) == plan.selecting
                and all(m.selection[0].client is client and runs._live(m)
                        and service.native_lobby._by_session.get(id(m.session)) is actor
                        and not getattr(m.session, 'in_dungeon_run', False)
                        for m, client, actor in zip(plan.members, plan.clients, plan.actors)))

    def defer(self, session, party, members, raw, dungeon, *, started=None):
        try:
            return self._defer(session, party, members, raw, dungeon, started)
        except _PREFLIGHT_ERRORS:
            return False

    def _defer(self, session, party, members, raw, dungeon, started):
        runs = self.runs
        service, directory = runs.service, runs.service.ordinary_party
        host = next((m for m in members if m.session is session), None)
        if host is None or host.account_id != runs.original.account_id:
            return False
        now = runs.parties.clock()
        expires = (started if started is not None else now) + self.delay
        if now >= expires:
            return False
        with service._lock:
            if directory.current(session, auto=False) is not party:
                return False
            actors = directory._actors(party)
            directory._facts(actors)  # An absent UDP claim or routing key is not a queued write.
            battle = party.entry.domain.battle
            if battle is None or battle.status != 'active':
                return False
            in_flight = _in_flight(service, party, actors)
            if not in_flight and started is None:
                return False
            plan = _Request(host, party, members, tuple(m.selection[0].client for m in members),
                            actors, (battle.instance_id, battle.phase, battle.status),
                            bool(getattr(session, 'in_dungeon_select', False)),
                            raw, dungeon, expires)
            with runs._metadata():
                if (not self._live(plan) or runs.parties.clock() >= expires
                        or any(runs._current(m.session) is not None for m in members)
                        or id(session) in self.pending):
                    return False
                self.pending[id(session)] = plan
            if in_flight:
                return True
            # The final write may have completed after the first ready()
            # check and before this lock was acquired. Never synthesize a
            # pending delivery. Commit once only if all checks now pass.
            try:
                return self._advance(plan, require_ready=True)
            finally:
                with runs._metadata():
                    if self.pending.get(id(session)) is plan:
                        self.pending.pop(id(session))

    def _published(self, plan):
        # A cheap negative test on each pump. Only a complete set of sent
        # snapshots merits the full (owner, address, body) readiness check.
        service = self.runs.service
        native = service.native_party
        key = service.ordinary_party.key(plan.party)
        lobby = service.native_lobby
        with lobby._lock:
            return all((sent := native._sent.get(actor)) is not None and sent.key == key
                       and sent.actors == plan.actors and actor not in native._pending
                       and (id(actor.session), actor.epoch) not in service._lobby_pending
                       and all((d := lobby._deliveries.get((actor, other))) is not None and d.sent
                               for other in plan.actors if other is not actor)
                       for actor in plan.actors)

    def _advance(self, plan, *, require_ready=False):
        runs = self.runs
        session = plan.host.session
        if runs.parties.clock() >= plan.expires or not self._live(plan):
            return False
        if not self._published(plan):
            return not require_ready
        directory = runs.service.ordinary_party
        if directory.current(session, auto=False) is not plan.party or not directory.ready(session):
            return False
        with runs._metadata():
            if self.pending.get(id(session)) is not plan:
                return not require_ready
            if (not self._live(plan) or runs.parties.clock() >= plan.expires
                    or any(runs._current(m.session) is not None for m in plan.members)):
                return False
            runs._reserve_entry(plan.party, plan.members, plan.body, plan.dungeon)
            self.pending.pop(id(session))
            return True

    def pump(self, session, client):
        key, runs = id(session), self.runs
        plan = self.pending.get(key)
        if plan is None:
            return
        if plan.host.selection[0].client is not client and runs._live(plan.host):
            return
        service = runs.service
        try:
            with service._lock:
                if self._advance(plan):
                    return
        except _PREFLIGHT_ERRORS:
            pass
        with runs._metadata():
            if self.pending.get(key) is not plan:
                return
            self.pending.pop(key)
            pos = plan.members.index(plan.host)
            if (runs._current(session) is not None or not runs._live(plan.host)
                    or plan.host.account_id != runs.original.account_id
                    or service.native_lobby._by_session.get(key) is not plan.actors[pos]
                    or bool(getattr(session, 'in_dungeon_select', False)) != plan.selecting
                    or plan.host.selection[0].client is not client
                    or plan.clients[pos] is not client
                    or getattr(session, 'in_dungeon_run', False)):
                return
        # A failed owner lookup must never send a previous actor's rejection.
        # Do the repository read and socket write outside the coordinator lock.
        try:
            service._actor(session)
        except _PREFLIGHT_ERRORS:
            return
        if not runs._live(plan.host) or plan.host.selection[0].client is not client:
            return
        runs._sender(plan.host, client).sendall(runs.original._codec_response(1, 0x10, b'\0\x13\0'))
