"""Optional Game-only TLS adapter. The stock authenticated game protocol inside is unchanged."""
import os, ssl, time, socket, select
from collections import OrderedDict, Counter
from hashlib import sha256
from struct import Struct, pack, unpack
from threading import RLock

ALPN = 'us90-profile-1'
LIMIT = 65535
HEAD = Struct('>BIIH16s')  # bounded slot, sequence, base, complete size, digest
MAX_CHUNK = 65536


def segments(base, record):
    """Bounded linear matching on exact stock byte ranges. No game decode."""
    where = {}
    for off in range(0,len(base)-15,16):
        where.setdefault(base[off:off+16],off)
    parts = bytearray()
    start = i = 0
    while i+16 <= len(record):
        here = record[i:i+16]
        off = i if base[i:i+16] == here else where.get(here)
        if off is None:
            i += 16
            continue
        end = 16
        while end+16 <= min(len(base)-off,len(record)-i) and base[off+end:off+end+16] == record[i+end:i+end+16]:
            end += 16
        if start<i:
            parts += pack('>BH',0,i-start)+record[start:i]
        parts += pack('>BHH',1,end,off)
        i += end
        start = i
    if start<len(record):
        parts += pack('>BH',0,len(record)-start)+record[start:]
    return bytes(parts)


class ProfileWriter:
    def __init__(self):
        self.slots = OrderedDict()
        self.sent = self.ack = 0
        self.stats = Counter()
        self.lock = RLock()

    def acknowledge(self, seq):
        with self.lock:
            if not self.ack <= seq <= self.sent:
                raise OSError('invalid profile acknowledgement')
            self.ack = seq

    def frame(self, packet):
        from game.character.native_profile_projection import encoded_profile, Userinfo1Projection
        descriptor = encoded_profile(packet)
        if not descriptor or type(descriptor.projection) is not Userinfo1Projection or not 128 <= len(packet) <= LIMIT:
            return None
        p = descriptor.projection
        ident = p.namespace, p.character_id
        # Four opaque slots per proved connection. No account/profile metadata on wire.
        old = self.slots.pop(ident,None)
        if old is None:
            slot = len(self.slots) if len(self.slots)<4 else self.slots.popitem(last=False)[1][0]
        else:
            slot = old[0]
        if self.sent>=0xffffffff:
            raise OSError('profile stream exhausted')
        self.sent += 1
        now = time.monotonic()
        record = bytes(packet)
        base,body = 0,record
        if old is not None and old[1]<=self.ack and now-old[3]<60:
            change = segments(old[2],record)
            if len(change)<len(record):
                base,body = old[1],change
        self.slots[ident]=(slot,self.sent,record,now)
        capsule=HEAD.pack(slot,self.sent,base,len(record),sha256(record).digest()[:16])+body
        self.stats['delta' if base else 'full']+=1
        self.stats['native']+=len(record)
        self.stats['framed']+=len(capsule)+4
        return pack('>I',0x80000000|len(capsule))+capsule


class ProfileSocket(ssl.SSLSocket):
    _profiles=None

    def start_records(self):
        if self._profiles is not None or self.selected_alpn_protocol()!=ALPN:
            raise OSError('invalid Game profile negotiation')
        self._profiles=ProfileWriter()
        self._rx=bytearray()
        self._tail=b''
        self._fault=False

    def sendall(self, data, flags=0):
        writer=self._profiles
        if writer is None:
            return super().sendall(data,flags)
        if flags or self._fault:
            raise OSError('profile stream unavailable')
        with writer.lock:
            if self._fault:
                raise OSError('profile stream closed')
            try:
                framed=writer.frame(data)
                if framed is not None:
                    return super().sendall(framed)
                for off in range(0,len(data),MAX_CHUNK):
                    block=bytes(data[off:off+MAX_CHUNK])
                    super().sendall(pack('>I',len(block))+block)
            except Exception as exc:
                self._fault=True
                self.close()
                raise OSError('Game framed write aborted') from exc

    def profile_pending(self):
        return bool(self._tail or self.pending())

    def poll_game(self, timeout):
        if self._tail or self.pending() or select.select([self],[],[],timeout)[0]:
            return self.recv(4096)
        raise socket.timeout('Game receive poll elapsed')

    def recv(self,n=4096,flags=0):
        if self._profiles is None:
            return super().recv(n,flags)
        if flags or self._fault:
            raise OSError('invalid framed receive')
        if not n:return b''
        if self._tail:
            data,self._tail=self._tail[:n],self._tail[n:]
            return data
        # Retain partial records across socket timeouts. Limit reads to this frame.
        target=2
        while True:
            while len(self._rx)<target:
                data=super().recv(target-len(self._rx))
                if not data:
                    if self._rx:raise OSError('truncated Game uplink')
                    return b''
                self._rx.extend(data)
            h,=unpack('>H',self._rx[:2])
            size=h&32767
            if not 1<=size<=4096:raise OSError('invalid Game uplink length')
            offset=6 if h&32768 else 2
            target=offset+size
            if len(self._rx)==target:break
        if offset==6:self._profiles.acknowledge(unpack('>I',self._rx[2:6])[0])
        body=bytes(self._rx[offset:])
        self._rx.clear()
        self._tail=body[n:]
        return body[:n]


def wrap_game(client):
    # Only a separately configured Game port may opt in. Legacy and channel
    # listeners keep their existing handshake. No opportunistic downgrade.
    ports=os.environ.get('NINETYUS_PROFILE_PORTS','').split(',')
    if ports==[''] or client.getsockname()[1]==7001 or str(client.getsockname()[1]) not in ports:return client
    ctx=ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    ctx.minimum_version=ssl.TLSVersion.TLSv1_2
    ctx.set_alpn_protocols([ALPN])
    ctx.sslsocket_class=ProfileSocket
    ctx.load_cert_chain(os.environ['NINETYUS_PROFILE_CERT'],os.environ['NINETYUS_PROFILE_KEY'])
    old=client.gettimeout()
    client.settimeout(5)
    wrapped=ctx.wrap_socket(client,server_side=True,suppress_ragged_eofs=False)
    wrapped.settimeout(old)
    if wrapped.selected_alpn_protocol()!=ALPN:
        wrapped.close()
        raise OSError('missing Game profile capability')
    return wrapped
