"""Measure USERINFO1 at source. Does not write, authorize or suppress a game packet."""
from collections import Counter
from threading import Lock
from weakref import WeakKeyDictionary
from game.character.native_profile_projection import userinfo1_projection
from game.character.equipment_profile_lane import CAPABILITY, EquipmentProfileLane, ProfileScope, HEADER

class ProfileShadow:
    def __init__(self):
        self.runs=WeakKeyDictionary()
        self.lock=Lock()
        self.counts=Counter()

    def snapshot(self):
        with self.lock:
            return dict(self.counts)

    def observe(self, member, run, cycle, profile):
        with self.lock:
            try:
                if not run.active or run.cycle is not cycle or not cycle.committed:
                    self.counts['stale']+=1
                    return
                projection=userinfo1_projection(profile)
                if projection is None or projection.equipment_section is None:
                    self.counts['unmarked']+=1
                    return
                actor=projection.character_id
                recipient=member.character_id
                if actor==recipient:
                    return
                key=(actor,recipient)
                # This is an in-memory estimate per active run only. No data
                # from this object can grant permission to send a delta.
                peers=self.runs.setdefault(run,{})
                if key not in peers:
                    if len(peers)>=12:
                        self.counts['capacity']+=1
                        return
                    scope=ProfileScope(1,1,actor,recipient,'in-process-only')
                    peers[key]=[EquipmentProfileLane(scope,CAPABILITY,CAPABILITY) for _ in range(2)]
                tx,rx=peers[key]
                seq=tx.sequence+1
                frame=tx.prepare(profile,seq)
                restored=rx.receive(frame,seq)
                if restored!=profile:
                    raise ValueError('profile round trip')
                self.counts['records']+=1
                self.counts['stock_body_bytes']+=len(profile)
                self.counts['candidate_body_bytes']+=len(frame.body)
                if frame.native:
                    self.counts['full_fallback']+=1
                else:
                    _,_,_,_,base,_,_,_,changed,removed=HEADER.unpack_from(frame.body)
                    self.counts['checkpoints' if not any(base) else 'deltas']+=1
                    self.counts['changed_slots']+=changed
                    self.counts['removed_slots']+=removed
            except Exception:
                self.runs.clear()
                self.counts['unavailable']+=1
