"""Optional game-engine interface for restoring a running encounter.

Owned by the authoritative engine, never populated by party/board messages.
The engine publishes under the shared world lock and owns the per-session
loader. A loader must hold new player input until committed and atomically
join the live update stream after applying the snapshot. No network I/O
while holding game locks. An absent publisher/loader keeps the legacy flow.
"""
from dataclasses import dataclass
from .raid.runtime import RaidError


def check(ok):
    if not ok:
        raise RaidError('live checkpoint unavailable')


@dataclass(frozen=True,slots=True)
class Actor:
    seq:int
    code:int
    hp:int
    maximum:int
    phase:int
    ai:bytes
    cooldowns:tuple
    state:bytes


@dataclass(frozen=True,slots=True)
class Frame:
    tick:int
    actors:tuple
    simulation:bytes
    sampled:float


class Timeline:
    def __init__(self,world,run,clock,loader):
        self.world,self.cycle,self.clock=world,run.cycle,clock
        self.room=self.cycle.room
        self.loader=loader
        self.latest=None
        self.retired=False

    def publish(self,tick,actors,simulation):
        # A failed update invalidates the previous frame. A stale frame
        # must never become current in a later visit to the same map.
        with self.world._lock:
            prior=self.latest
            self.latest=None
            check(not self.retired and type(tick) is int and 0<tick<2**63
                  and tick>getattr(self,'high',0) and (prior is None or tick>prior.tick))
            self.high=tick
            check(type(simulation) is bytes and 0<len(simulation)<=65536)
            check(type(actors) is tuple and 1<=len(actors)<=255)
            for a in actors:
                check(type(a) is Actor and all(type(i) is int for i in
                      (a.seq,a.code,a.hp,a.maximum,a.phase)))
                check(0<=a.seq<=65535 and 0<a.code<2**32 and 0<a.hp<=a.maximum<2**63
                      and 0<=a.phase<2**31 and type(a.ai) is bytes and 0<len(a.ai)<=1024
                      and type(a.state) is bytes and 0<len(a.state)<=4096
                      and type(a.cooldowns) is tuple and len(a.cooldowns)<=64
                      and all(type(t) is int and 0<=t<2**31 for t in a.cooldowns))
            check(len({a.seq for a in actors})==len(actors))
            self.latest=Frame(tick,actors,simulation,self.clock())
            return self.latest

    def retire(self):
        with self.world._lock:
            self.retired=True
            self.latest=None

    def read(self,c):
        check(self is getattr(c.world,'combat_timeline',None) and self.world is c.world
              and self.cycle is c.cycle and self.room==c.room and not self.retired)
        f=self.latest
        check(f and 0<=self.clock()-f.sampled<=.5)
        check(tuple((a.seq,a.code) for a in f.actors)==tuple(
            (row['seq'],row['code']) for row in c.state['dungeon_room_mons'] if not row.get('killed')))
        return f


def ready(c,s):
    stream=c.stream
    check(stream is not None and stream.loader.supports(s) is True)
    frame=stream.read(c)
    if c.stage=='loading':
        check(c.loader_session is s and frame.tick>=c.initial.tick)
    return frame


def prepare(c,s):
    frame=ready(c,s)
    check(callable(getattr(c.stream.loader,"readback",None)))
    c.loader_session=s
    c.initial=frame
    c.handle=object()
    check(c.stream.loader.stage(s,c.handle,frame) is True)


def applied(c,s):
    # Ask the authoritative adapter for the applied version AND an
    # independent state readback. Neither a tick nor a map read is enough.
    frame=ready(c,s)
    loader=c.stream.loader
    if loader.applied(s,c.handle) is not frame:return False
    observed=loader.readback(s,c.handle)
    if type(observed) is not Frame or observed is frame:return False
    return (type(observed.actors) is tuple and observed.actors is not frame.actors
            and type(observed.simulation) is bytes and type(observed.tick) is int
            and all(type(a) is Actor for a in observed.actors)
            and (observed.tick,observed.actors,observed.simulation)==
                (frame.tick,frame.actors,frame.simulation)
            and frame is c.stream.latest and not c.stream.retired)


def release(c,success):
    handle=getattr(c,'handle',None)
    if handle is not None:
        try:c.stream.loader.finish(c.loader_session,handle,success)
        finally:c.handle=None
