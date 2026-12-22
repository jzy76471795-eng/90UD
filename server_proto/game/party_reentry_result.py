"""Guard only 002E for actors actually restored into the same run.
The owned service remains the only source of progression and rewards.
"""
from game.party_reentry_ledger import ledger_for,run_key

class ReentryResult:
    def __init__(self,server,handler):
        self.server=server
        self.handler=handler

    def __getattr__(self,name):
        return getattr(self.handler,name)

    def handle(self,body,*,session=None):
        marker=getattr(session,'_party_restored_run',None)
        if marker is None or not getattr(session,'in_dungeon_run',False):
            return self.handler.handle(body,session=session)
        phase=int(getattr(session,'dungeon_clear_phase',0) or 0)
        if phase>=2:
            # Existing handler explicitly ignores duplicates after completion.
            return self.handler.handle(body,session=session)
        normal=getattr(getattr(self.server,'normal_parties',None),'runs',None)
        raid=getattr(self.server,'raid_squad_runs',None)
        active=[]
        for runs in (normal,raid):
            if runs is None:continue
            with runs._metadata():
                run=runs._current(session)
                if run is not None:active.append((runs,run))
        if len(active)>1:
            return [],'ambiguous restored owner'
        if not active or run_key(active[0][1])!=marker[0]:
            # A reused connection may now be playing a completely new ticket.
            return self.handler.handle(body,session=session)
        runs,run=active[0]
        key,actor=marker
        if (phase!=1 or not run.active or
                getattr(session,'selected_character_id',None)!=actor or
                not any(m.session is session and m.character_id==actor for m in run.participants) or
                (runs is normal and runs.settlement_ready(session) is not True)):
            return [],'restored settlement not ready'
        try:
            ledger=ledger_for(self.server)
            if ledger is None or ledger.claim_result(key,actor)!='claimed':
                return [],'restored result already claimed or not confirmed'
        except Exception:
            return [],'restored result ledger unavailable'
        # Never hold DB, party or scene locks around the native result handler.
        try:
            result=self.handler.handle(body,session=session)
        except BaseException:
            try:ledger.finish_result(key,actor,False)
            except Exception:pass
            raise
        ok=getattr(session,'dungeon_clear_phase',0)==2
        try:
            recorded=ledger.finish_result(key,actor,ok)
        except Exception:
            recorded=False
        if not recorded or not ok:
            log=getattr(self.server,'log',None)
            if callable(log):
                try:log('[PartyReturn] 002E outcome requires reconciliation')
                except Exception:pass
        return result
