"""Original 90US rejoin UI. Disabled by default, independently of recovery.
A UI answer only records intent. No client data is an admission receipt.
"""
from struct import pack,unpack
from .raid.runtime import RaidError

NOTICE=0x02a9
JOIN=0x02e0
CANCEL=0x02e1

def fields(c):
    from .normal_party import parse_request
    party=c.run().party
    info=party.header.info_field if c.raid else parse_request(party.request)[3]
    if (type(party.party_id) is not int or not 0<party.party_id<0xffffffff
            or type(info) is not int or not 0<=info<=0xffffffff):
        raise RaidError('native roster unavailable')
    return party.party_id,info

def enabled(server):
    return False

def offer(c,client):
    if not enabled(c.server):raise RaidError('native return disabled')
    # Original window 0x2d requires a visible roster with the actual
    # surviving team. Do not append the returning actor before consent.
    run=c.run()
    party=run.party
    stamp=fields(c)
    roster=c.runs.parties._roster(party) if c.raid else c.p._roster(party)
    if not roster or not party.members:
        raise RaidError('native roster missing')
    write=c.server._codec_response
    from .chain_loader import load_chain
    host=next(v for v in c.runs._members(run) if v.character_id==c.leader)
    state=getattr(host.session,'user_state',None)
    # The original confirm button sends an ordinary request in states 0/6.
    # Never manufacture an active state just to select the rejoin branch.
    if type(state) is not int or not 0<state<=255 or state==6:
        raise RaidError('native host state unavailable')
    c.native_prompt=stamp
    c.native_host=(host,state)
    client.sendall(write(0,9,roster))
    state_body=load_chain('helper-dungeon_payloads.py').build_enter_select_user_state(c.leader,state)
    client.sendall(write(0,3,state_body))
    # The second DWORD has no confirmed semantics. Reserved zero in
    # opt-in lab mode only. Final signed byte selects the normal UI.
    client.sendall(write(0,NOTICE,pack('<IIb',stamp[0],0,0)))

def route(server,opcode,raw,s):
    from .normal_party import NormalParties
    from .party_reentry import current,locked,enabled as recovery_enabled
    c=getattr(s,'_room_offer',None)
    if not c or not getattr(c,'native_prompt',None):
        return None
    def denied():
        return [server._codec_response(1,opcode,b'\x00\x03')],'native return unavailable'
    if (not enabled(server) or not recovery_enabled(server) or c.server is not server
            or opcode not in (JOIN,CANCEL) or c.stage!='offered' or c.owner[0].session is not s
            or server.account_id!=s.account_id or c.p.clock()>=c.expires
            or not c.p._live(c.owner) or c.p._room_claims.get(s.account_id) is not c):
        return denied()
    try:
        join=opcode==JOIN
        body=NormalParties._fixed(raw,8 if join else 4)
        value=unpack('<II' if join else '<I',body)
        if value!=(c.native_prompt if join else c.native_prompt[:1]):return denied()
        with locked(c):
            if c.stage!='offered' or c.p.clock()>=c.expires:return denied()
            if join:
                leader,selections=current(c,c.owner)
                if (leader is not c.native_host[0] or getattr(leader.session,'user_state',None)!=c.native_host[1]
                        or fields(c)!=c.native_prompt or leader.character_id!=c.leader
                        or selections!=c.selections or not c.p.controller.healthy()):return denied()
            c.stage='answered' if join else 'declined'
        packets=[server._codec_response(1,opcode,b'\x01')]
        if not join:
            from .chain_loader import load_chain
            clear=load_chain('helper-party_info.py').build_current_namespace_party_clear
            packets.append(server._codec_response(0,9,clear(party_id=c.native_prompt[0])))
        return packets,'native rejoin intent' if join else 'native rejoin declined'
    except (RaidError,ValueError,TypeError,KeyError,AttributeError,StopIteration):
        return denied()
