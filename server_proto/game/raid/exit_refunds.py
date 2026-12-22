"""Retry exact persisted ticket returns independently of departed sessions.

The admission ledger remains the durable amount/owner authority. Runtime keys
freeze instance and owner before cleanup; restart recovery uses the same ledger.
"""
from time import monotonic


class ExitRefunds:
    def __init__(self, service):
        self.service = service
        self.pending = {}
        self.next_retry = 0

    def _log(self, exc):
        log = getattr(self.service.server, 'log', None)
        if callable(log):
            try:
                log('[Raid] departed member ticket return deferred: %s' % exc)
            except Exception:
                pass

    def depart(self, entry, character_id):
        with self.service._lock:
            adapter = self.service.battle_adapter
            battle = entry.domain.battle
            if adapter is None or battle is None:
                return
            # Only after the domain actually removed this admitted member.
            # A retained offline seat or a failed removal is not an exit.
            if any(m.character_id == character_id for m in entry.domain.members):
                return
            final = battle.status == 'completed' and (entry.domain.single or battle.phase == 1)
            if final:
                raid = entry.domain
                if (raid.single or raid.family not in ('anton', 'luke')
                        or getattr(adapter, 'clear_quota', None) is not True):
                    return
                # A frozen recipient is protected even while the transaction
                # containing its personal clear and checkpoints is in flight.
                minimum = raid._configuration.minimum_clears[1]
                clears = dict(battle.member_clears).get(character_id, 0)
                if (type(minimum) is not int or minimum <= 0
                        or type(clears) is not int or not 0 <= clears < minimum
                        or (1, character_id) in raid._recipients
                        or any(k[:2] == (1, character_id) for keys in (
                            raid._entitlements, raid._committed_rewards, raid._deferred_rewards)
                            for k in keys)):
                    return
            member = entry.domain._admitted.get(character_id)
            if member is None:
                return
            key = (battle.instance_id, character_id)
            request = (adapter.ledger, int(member.account_id),
                       'unqualified' if final else 'timed_out' if battle.status == 'timed_out' else 'abandoned')
            # Save the exact instance before the live directory can be removed
            # or its numeric raid key reused by a different admission.
            self.pending.setdefault(key, request)
            try:
                if final:
                    from .ticket_refunds import queue
                    queue(request[0], key[0], character_id, request[1], request[2],
                          self.service._recovery_clock())
                else:
                    adapter.refund_unfinished(entry, character_id)
            except Exception as exc:
                self.next_retry = monotonic() + 2
                self._log(exc)
            else:
                self.pending.pop(key, None)

    def retry(self, *, force=False):
        with self.service._lock:
            if not self.pending or not force and monotonic() < self.next_retry:
                return
            self.next_retry = monotonic() + 2
            try:
                now = self.service._recovery_clock()
            except Exception as exc:
                self.next_retry = monotonic() + 10
                self._log(exc)
                return
            from .ticket_refunds import queue
            for key, (ledger, account_id, reason) in tuple(self.pending.items()):
                try:
                    queue(ledger, key[0], key[1], account_id, reason, now)
                except Exception as exc:
                    self.next_retry = monotonic() + 10
                    self._log(exc)
                else:
                    self.pending.pop(key, None)
