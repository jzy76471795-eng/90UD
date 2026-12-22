
"""Opt-in profile frames on an authenticated, ordered native-facing adapter.

Stock Game TCP remains outside this lane. Its serializer consumes the complete
native profile exactly once. A real client needs an owned callback before its
native profile decoder before this experimental format can go to a game.
"""
from dataclasses import dataclass
from hashlib import sha256
from struct import Struct, pack, unpack_from
from typing import Mapping

from game.character.native_profile_projection import userinfo1_projection

CAPABILITY = 'equipment-full-profile-v1'
HEADER = Struct('>4sQQ16s32s32sHHBB')
MAX_PROFILE = 64*1024


@dataclass(frozen=True)
class ProfileScope:
    scope: int
    epoch: int
    actor: int
    receiver: int
    pvf_build: str

    def digest(self):
        build = self.pvf_build.encode('ascii')
        if not self.scope or not self.epoch or self.actor == self.receiver or not self.actor or not self.receiver or not 0 < len(build) <= 128:
            raise ValueError('invalid authorized profile context')
        return sha256(pack('>QQII',self.scope,self.epoch,self.actor,self.receiver)+build).digest()[:16]


@dataclass(frozen=True)
class EquipmentFrame:
    native: bool
    body: bytes


def _encoded_rows(rows: Mapping[int,bytes]) -> bytes:
    return bytes((len(rows),))+b''.join(rows[k] for k in sorted(rows))


def _digest(rows):
    return sha256(_encoded_rows(rows)).digest()


def _source_body(profile,scope):
    projection = userinfo1_projection(profile)
    if projection is None or projection.character_id != scope.actor or projection.equipment_section is None:
        return None
    section = projection.equipment_section
    if not 24 < section.start < section.end < len(profile):
        return None
    rows = {}
    next_offset = 1
    for slot,start,end in section.rows:
        if slot in rows or start != next_offset or not start < end <= section.end-section.start:
            return None
        row = bytes(profile[section.start+start:section.start+end])
        if not row or row[0] != slot:
            return None
        rows[slot] = row
        next_offset = end
    if _encoded_rows(rows) != profile[section.start:section.end]:
        return None
    return bytes(profile[:section.start]),rows,bytes(profile[section.end:])


class EquipmentProfileLane:
    """One writer/receiver direction. Dispose it on adapter IO or decode failure."""

    def __init__(self,scope,offer='',echo=''):
        self.scope = scope
        self.context = scope.digest()
        self.negotiated = offer == CAPABILITY and echo == CAPABILITY
        self.sequence = 0
        self.phase = 0
        self.rows = None

    def _set(self,phase,rows):
        self.sequence += 1
        self.phase, self.rows = phase,rows

    def prepare(self,profile,room_phase):
        """Called before the actual Game TCP serializer for this record."""
        if not 0<len(profile)<=MAX_PROFILE or not 0<=room_phase<(1<<64) or room_phase and room_phase<self.phase:
            raise ValueError('invalid native profile or retired room')
        source = _source_body(profile,self.scope) if self.negotiated and room_phase else None
        if source is None:
            self._set(max(room_phase,self.phase),None)
            return EquipmentFrame(True,bytes(profile))
        prefix,rows,suffix = source
        previous = self.rows
        base = b'\0'*32 if previous is None else _digest(previous)
        changes = rows if previous is None else {k:v for k,v in rows.items() if previous.get(k)!=v}
        deleted = () if previous is None else tuple(sorted(previous.keys()-rows.keys()))
        payload = bytearray(HEADER.pack(b'EQP1',self.sequence+1,room_phase,self.context,base,_digest(rows),
                                        len(prefix),len(suffix),len(changes),len(deleted)))
        payload += prefix
        payload += suffix
        for slot,row in changes.items():
            payload += pack('>H',len(row))+row
        payload += bytes(deleted)
        # The full checkpoint for a new cache has necessary row boundaries.
        # If referencing a live cache costs more, return the stock profile and
        # retire the cache on both sides. Every artifact still has one body.
        if len(payload)>MAX_PROFILE or previous is not None and len(payload)>=len(profile):
            self._set(max(room_phase,self.phase),None)
            return EquipmentFrame(True,bytes(profile))
        self._set(room_phase,rows)
        return EquipmentFrame(False,bytes(payload))

    def receive(self,frame,expected_room_phase):
        if not 0<=expected_room_phase<(1<<64) or expected_room_phase and expected_room_phase<self.phase:
            raise ValueError('profile delivered to the wrong room')
        if frame.native:
            if not 0<len(frame.body)<=MAX_PROFILE:
                raise ValueError('invalid native profile length')
            self._set(max(expected_room_phase,self.phase),None)
            return frame.body
        if not self.negotiated or not expected_room_phase or not HEADER.size < len(frame.body) <= MAX_PROFILE:
            raise ValueError('profile registration stream unavailable')
        magic,seq,phase,context,base,result,n_prefix,n_suffix,n_changes,n_removed=HEADER.unpack_from(frame.body)
        if magic!=b'EQP1' or seq!=self.sequence+1 or phase!=expected_room_phase or context!=self.context or not n_prefix or not n_suffix:
            raise ValueError('unauthorized profile generation')
        if base == b'\0'*32:
            if n_removed:
                raise ValueError('full profile checkpoint cannot remove slots')
            prior = {}
        elif self.rows is None or _digest(self.rows)!=base:
            raise ValueError('missing base profile checkpoint')
        else:
            prior = self.rows.copy()
        end = HEADER.size+n_prefix+n_suffix
        if end+n_removed>len(frame.body):
            raise ValueError('truncated profile parts')
        prefix,suffix=frame.body[HEADER.size:HEADER.size+n_prefix],frame.body[HEADER.size+n_prefix:end]
        if len(prefix)<24 or prefix[:3]!=b'\1\1\0' or int.from_bytes(prefix[22:24],'little')!=self.scope.actor:
            raise ValueError('profile identity does not match registered actor')
        tail=memoryview(frame.body)[end:]
        changed=set()
        for _ in range(n_changes):
            if len(tail)<2:
                raise ValueError('truncated profile row')
            size,=unpack_from('>H',tail)
            if not 1<=size<=len(tail)-2:
                raise ValueError('invalid profile row size')
            row,tail=bytes(tail[2:2+size]),tail[2+size:]
            slot=row[0]
            if slot in changed:
                raise ValueError('ambiguous profile row')
            changed.add(slot)
            prior[slot]=row
        if len(tail)!=n_removed or n_removed!=len(set(tail)) or changed&set(tail):
            raise ValueError('incorrect profile removals')
        for slot in tail:
            if slot not in prior:
                raise ValueError('nonexistent equipment slot')
            del prior[slot]
        if len(prior)>255 or _digest(prior)!=result:
            raise ValueError('reconstructed equipment slots differ')
        restored=prefix+_encoded_rows(prior)+suffix
        if len(restored)>MAX_PROFILE:
            raise ValueError('reconstructed profile exceeds native bounds')
        self._set(phase,prior)
        return restored


class OwnedEquipmentProfilePort:
    """Synchronous pre-codec seat on the account-owned game delivery pump.

    Only the adapter that owns the ordered native-facing stream can install
    this port. No stock Game TCP handler, unsigned context, or ordinary relay
    UDP packet calls install_room. A network failure raises and never causes
    an ambiguous second send.
    """

    def __init__(self,lane,recipient,run,exchange):
        self.lane=lane
        self.recipient=recipient
        self.run=run
        self.exchange=exchange
        self._room=None
        self._phase=0
        self._expires=0.0

    def install_room(self,cycle,phase,until):
        from time import monotonic
        now=monotonic()
        if self.run.cycle is not cycle or not 0<phase<(1<<64) or phase<self._phase or not now<until<=now+1:
            return False
        if phase==self._phase and (self._room is not cycle or until<self._expires):
            return False
        self._room,self._phase,self._expires=cycle,phase,until
        return True

    def deliver(self,recipient,run,cycle,profile,write_native):
        from time import monotonic
        if (not self.lane.negotiated or recipient.selection is not self.recipient or run is not self.run
                or cycle is not self._room or run.cycle is not cycle or monotonic()>=self._expires
                or _source_body(profile,self.lane.scope) is None):
            return False
        # In this fixture the adapter reconstructs before the held ordinary
        # writer. Verify exact output and keep the server's factory stamp.
        frame=self.lane.prepare(profile,self._phase)
        restored=self.exchange(frame,self._phase)
        if restored!=profile:
            raise ValueError('owned native-facing profile did not round trip')
        write_native(profile)
        return True
