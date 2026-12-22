"""Idempotency for same-run returns. Never grants items, XP or currency.

One connection per operation. Local tests use a file-backed SQLite database.
MySQL requires explicit schema provisioning on a dedicated connection factory.
An uncertain settlement stays blocked until reconciled with the owned results.
"""
from contextlib import contextmanager
from hashlib import sha256
import os
import secrets
import time
from threading import RLock

SCHEMA = (
    """CREATE TABLE IF NOT EXISTS party_return_actor (
        actor_key CHAR(64) PRIMARY KEY, state VARCHAR(16) NOT NULL,
        current_ticket CHAR(64) NOT NULL, touched BIGINT NOT NULL)""",
    """CREATE TABLE IF NOT EXISTS party_return_event (
        event_key CHAR(64) PRIMARY KEY, ticket CHAR(64) NOT NULL UNIQUE,
        actor_key CHAR(64) NOT NULL, outcome VARCHAR(16) NOT NULL,
        deadline BIGINT NOT NULL, touched BIGINT NOT NULL)""",
)

def _pack(value):
    if type(value) is int:
        data=b'i'+str(value).encode('ascii')
    elif type(value) is bytes and value:
        data=b'b'+value
    elif type(value) is str and value:
        data=b's'+value.encode('utf8')
    elif type(value) is tuple and value:
        data=b't'+b''.join(map(_pack,value))
    else:
        raise ValueError('stable nonempty identifier required')
    return len(data).to_bytes(4,'big')+data

def _key(*parts):
    return sha256(_pack(parts)).hexdigest()

def run_key(run):
    # Ticket.run_id is the original UUID minted by NormalPartyRuns / RaidSquadRuns.
    return bytes.fromhex(_key('owned-run-v1',run.ticket.run_id,run.dungeon_id))

class ReentryLedger:
    def __init__(self, connect, *, mysql=False, clock=time.time):
        self.connect=connect
        self.mysql=mysql
        self.clock=clock

    @classmethod
    def local(cls,path,**kwargs):
        import sqlite3
        path=os.path.abspath(os.fspath(path))
        obj=cls(lambda:sqlite3.connect(path,timeout=1),**kwargs)
        with obj._tx() as sql:
            for cmd in SCHEMA:sql(cmd)
        return obj

    @classmethod
    def mysql(cls,connect):
        # No DDL during play. The caller supplies dedicated DB-API connections.
        return cls(connect,mysql=True)

    @contextmanager
    def _tx(self):
        db=self.connect()
        try:
            c=db.cursor()
            try:
                c.execute('START TRANSACTION' if self.mysql else 'BEGIN IMMEDIATE')
                def sql(cmd,args=()):
                    c.execute(cmd.replace('?','%s') if self.mysql else cmd,args)
                    return c
                yield sql
                db.commit()
            except BaseException:
                db.rollback()
                raise
            finally:
                c.close()
        finally:
            db.close()

    def _state(self,sql,k):
        cmd='SELECT state,current_ticket FROM party_return_actor WHERE actor_key=?'
        return sql(cmd+(' FOR UPDATE' if self.mysql else ''),(k,)).fetchone()

    def reserve(self,run_id,actor,room,generation):
        k=_key(run_id,actor)
        event=_key('restore',k,room,generation)
        now=int(self.clock()*1000)
        ticket=secrets.token_bytes(32)
        with self._tx() as sql:
            cmd='INSERT INTO party_return_actor VALUES (?,?,?,?)'
            cmd+=(' ON DUPLICATE KEY UPDATE actor_key=actor_key' if self.mysql else
                  ' ON CONFLICT(actor_key) DO NOTHING')
            sql(cmd,(k,'open','',now))
            state,old=self._state(sql,k)
            if state=='loading':
                if not sql("UPDATE party_return_event SET outcome='expired', touched=? WHERE ticket=? AND outcome='loading' AND deadline<=?",(now,old,now)).rowcount:
                    return None
                sql("UPDATE party_return_actor SET state='open', current_ticket='', touched=? WHERE actor_key=?",(now,k))
            elif state!='open':
                return None
            if sql('SELECT 1 FROM party_return_event WHERE event_key=?',(event,)).fetchone():
                return None
            sql('INSERT INTO party_return_event VALUES (?,?,?,?,?,?)',(event,ticket.hex(),k,'loading',now+120000,now))
            sql("UPDATE party_return_actor SET state='loading', current_ticket=?, touched=? WHERE actor_key=?",(ticket.hex(),now,k))
        return ticket

    def _finish(self,ticket,outcome):
        if type(ticket) is not bytes or len(ticket)!=32:return False
        token=ticket.hex()
        with self._tx() as sql:
            row=sql('SELECT actor_key FROM party_return_event WHERE ticket=?',(token,)).fetchone()
            if not row or tuple(self._state(sql,row[0]) or ())!=('loading',token):return False
            now=int(self.clock()*1000)
            cmd="UPDATE party_return_event SET outcome=?,touched=? WHERE ticket=? AND outcome='loading'"
            if outcome=='restored':cmd+=' AND deadline>?'
            args=(outcome,now,token)+((now,) if outcome=='restored' else ())
            if sql(cmd,args).rowcount!=1:return False
            sql("UPDATE party_return_actor SET state='open',current_ticket='',touched=? WHERE actor_key=?",(now,row[0]))
        return True

    def commit(self,ticket):return self._finish(ticket,'restored')
    def abort(self,ticket):return self._finish(ticket,'aborted')

    def summary(self):
        """Counts only. Never expose a player, ticket, item or session."""
        with self._tx() as sql:
            actors=dict(sql("SELECT state, COUNT(*) FROM party_return_actor GROUP BY state").fetchall())
            events=dict(sql("SELECT outcome, COUNT(*) FROM party_return_event GROUP BY outcome").fetchall())
        return dict(actors=actors,events=events,needs_review=actors.get('uncertain',0)+actors.get('paying',0))

    def settled(self,run_id,actor):
        with self._tx() as sql:
            row=self._state(sql,_key(run_id,actor))
            return bool(row and row[0] in ('paying','settled','uncertain'))

    def claim_result(self,run_id,actor):
        k=_key(run_id,actor)
        now=int(self.clock()*1000)
        with self._tx() as sql:
            state=self._state(sql,k)
            if not state:return 'ordinary'
            if state[0]!='open':return 'blocked'
            if not sql("SELECT 1 FROM party_return_event WHERE actor_key=? AND outcome='restored'",(k,)).fetchone():
                return 'ordinary'
            sql("UPDATE party_return_actor SET state='paying',touched=? WHERE actor_key=?",(now,k))
            return 'claimed'

    def finish_result(self,run_id,actor,ok):
        with self._tx() as sql:
            return sql("UPDATE party_return_actor SET state=?,touched=? WHERE actor_key=? AND state='paying'",
                       ('settled' if ok else 'uncertain',int(self.clock()*1000),_key(run_id,actor))).rowcount==1

_lock=RLock()
def ledger_for(server):
    with _lock:
        current=getattr(server,'party_reentry_ledger',None)
        if current is not None:return current
        factory=getattr(server,'party_reentry_connect',None)
        if callable(factory):
            current=ReentryLedger.mysql(factory)
        else:
            path=os.environ.get('NINETYUS_LOCAL_REENTRY_SQLITE','')
            if not path or not os.path.isabs(path):return None
            current=ReentryLedger.local(path)
        server.party_reentry_ledger=current
        return current
