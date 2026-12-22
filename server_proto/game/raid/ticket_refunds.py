"""Durable one-time return of the exact ticket debited for an unfinished raid."""
import json,math
from .ledger import LedgerError, _digest

POLICY='unfinished_ticket_refund_v2'
def schema(conn):
    conn.execute('CREATE TABLE IF NOT EXISTS raid_ticket_refunds ('
        'instance_id TEXT NOT NULL,character_id INTEGER NOT NULL,account_id INTEGER NOT NULL,'
        'family TEXT NOT NULL,item_id INTEGER NOT NULL,item_count INTEGER NOT NULL,'
        'reason TEXT NOT NULL,created_at REAL NOT NULL,delivered_at REAL,'
        'PRIMARY KEY(instance_id,character_id))')
    conn.execute('CREATE INDEX IF NOT EXISTS raid_ticket_refund_owner ON raid_ticket_refunds(character_id,account_id,delivered_at)')

def _final_evidence(conn, instance, cid):
    # Check the same instance and character, including any conflicting owner.
    # First-stage rewards do not establish final qualification.
    key = (instance, cid)
    if conn.execute('SELECT 1 FROM raid_character_clears WHERE instance_id=? AND character_id=?',
                    key).fetchone():
        return True
    for table in ('raid_reward_receipts', 'raid_reward_checkpoints', 'raid_pending_rewards'):
        if conn.execute('SELECT 1 FROM ' + table + ' WHERE instance_id=? AND character_id=? AND phase=1 LIMIT 1',
                        key).fetchone():
            return True
    return False


class _ReceiptConflict(LedgerError):
    """One stale admission, owner or queued ticket. Never a database outage."""


class _DeferredReturn(LedgerError):
    """A single inventory return could not complete this round."""


def _admission(row):
    """Validate the admission version and receipt before using any owner or charge."""
    if not row or row[0] not in ('anton','luke') or not row[2]:
        return None
    try:
        data = json.loads(row[2])
        if (not isinstance(data, list) or len(data) != 6 or data[0] != row[0]
                or not isinstance(data[5], dict) or data[5].get(POLICY) is not True
                or _digest(data) != row[1]):
            return None
    except (TypeError, ValueError, RecursionError):
        return None
    for rows, width in ((data[1], 2), (data[2], 3)):
        if (not isinstance(rows, list) or not rows
                or any(not isinstance(r, list) or len(r) != width
                       or any(type(v) is not int or v <= 0 for v in r) for r in rows)
                or len({r[0] for r in rows}) != len(rows)):
            return None
    if {r[0] for r in data[1]} != {r[0] for r in data[2]}:
        return None
    return data


def queue(ledger,instance_id,character_id,account_id,reason,now):
    if reason not in ('abandoned','timed_out','server_restart','unqualified') or not math.isfinite(now) or now<=0:
        raise LedgerError('actual terminal refund reason and server time required')
    ledger.ensure_schema()
    with ledger.repo.inventory_transaction_scope() as conn:
        try:
            ledger._owner(conn,character_id,account_id)
        except LedgerError as exc:
            raise _ReceiptConflict('stale ticket owner') from exc
        row = conn.execute('SELECT family,manifest_sha256,manifest_json FROM raid_admission_receipts '
                           'WHERE instance_id=?', (instance_id,)).fetchone()
        manifest = _admission(row)
        if manifest is None:
            return False
        if [character_id,account_id] not in manifest[1]:
            raise _ReceiptConflict('refund owner differs from the admitted character')
        personal = bool(manifest[5].get('character_clear_limits'))
        if reason == 'unqualified' and not personal:return False
        if _final_evidence(conn, instance_id, character_id):return False
        if not personal and conn.execute('SELECT 1 FROM raid_clear_receipts WHERE instance_id=?',
                                         (instance_id,)).fetchone():return False
        _,iid,count = next(r for r in manifest[2] if r[0] == character_id)
        old = conn.execute('SELECT account_id,item_id,item_count,family FROM raid_ticket_refunds '
                           'WHERE instance_id=? AND character_id=?', (instance_id,character_id)).fetchone()
        if old:
            if tuple(old) != (account_id,iid,count,row[0]):
                raise _ReceiptConflict('refund receipt identity changed')
            return False
        inserted = conn.execute('INSERT INTO raid_ticket_refunds VALUES(?,?,?,?,?,?,?,?,NULL)',
            (instance_id,character_id,account_id,row[0],iid,count,reason,now))
        if inserted.rowcount != 1:
            raise LedgerError('ticket return not queued exactly once')
        return True

def _matches_debit(conn, instance, family, cid, aid, iid, count, reason):
    # Pending rows can outlive the original owner session. Pay only the exact
    # debit that still belongs to this admission. Leave conflicts for review.
    row = conn.execute('SELECT family,manifest_sha256,manifest_json '
                       'FROM raid_admission_receipts WHERE instance_id=?', (instance,)).fetchone()
    data = _admission(row)
    if (data is None or data[0] != family or [cid,aid] not in data[1]
            or [cid,iid,count] not in data[2]):
        return False
    if not data[5].get('character_clear_limits'):
        if reason == 'unqualified' or conn.execute(
                'SELECT 1 FROM raid_clear_receipts WHERE instance_id=?', (instance,)).fetchone():
            return False
    return True


def deliver(ledger,character_id,account_id,now):
    if not math.isfinite(now) or now<=0:
        raise LedgerError('finite server time required for a ticket return')
    ledger.ensure_schema()
    if getattr(ledger.repo, 'mysql_backend', None) is not None:
        # Empty polls are routine. Recheck the owner and pending rows under
        # the write gate before granting anything if this snapshot finds work.
        with ledger.repo.open(read_snapshot=True) as conn:
            ledger._owner(conn, character_id, account_id)
            pending = conn.execute(
                'SELECT 1 FROM raid_ticket_refunds '
                'WHERE character_id=? AND account_id=? AND delivered_at IS NULL LIMIT 1',
                (character_id, account_id),
            ).fetchone()
        if pending is None:
            return ()
    delivered=[]
    with ledger.repo.inventory_transaction_scope() as conn:
        ledger._owner(conn,character_id,account_id)
        rows=conn.execute('SELECT instance_id,item_id,item_count,family,reason FROM raid_ticket_refunds WHERE character_id=? AND account_id=? AND delivered_at IS NULL ORDER BY created_at,instance_id',
                          (character_id,account_id)).fetchall()
        deferred = None
        for instance,iid,count,family,reason in rows:
            if not _matches_debit(conn, instance, family, character_id, account_id, iid, count, reason):
                continue
            if _final_evidence(conn, instance, character_id):
                continue
            # A nested repository write uses the current connection's savepoint.
            # Isolate a refused grant or zero-row marker, never an engine failure.
            try:
                with ledger.repo.inventory_transaction_scope() as tx:
                    if tx is not conn:
                        raise LedgerError('ticket return lost its owner transaction')
                    ok,note,_ = ledger.repo.grant_inventory_item(character_id,iid,count,require_full_capacity=True)
                    if not ok:
                        raise _DeferredReturn('ticket return remains pending: '+str(note))
                    marked = tx.execute('UPDATE raid_ticket_refunds SET delivered_at=? WHERE instance_id=? '
                                        'AND character_id=? AND account_id=? AND family=? AND item_id=? '
                                        'AND item_count=? AND delivered_at IS NULL',
                                        (now,instance,character_id,account_id,family,iid,count))
                    if marked.rowcount != 1:
                        raise _DeferredReturn('ticket return receipt not marked exactly once')
            except _DeferredReturn as exc:
                deferred = exc
            else:
                delivered.append((iid,count))
        if not delivered and deferred is not None:
            raise deferred
    return tuple(delivered)

def recover(ledger,active_instances,now):
    """Only new-policy admissions are eligible; never refund legacy history."""
    ledger.ensure_schema();active=set(active_instances);queued=0
    with ledger.repo.open() as conn:
        rows=conn.execute('SELECT instance_id,family,manifest_sha256,manifest_json FROM raid_admission_receipts').fetchall()
    for instance, family, digest, raw in rows:
        if instance in active:
            continue
        manifest = _admission((family,digest,raw))
        if manifest is None:
            continue
        for cid,aid in manifest[1]:
            try:
                queued += bool(queue(ledger,instance,cid,aid,'server_restart',now))
            except _ReceiptConflict:
                # Preserve the disputed record. Do not lose other valid refunds.
                continue
    return queued
