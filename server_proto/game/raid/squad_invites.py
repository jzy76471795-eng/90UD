"""Mode0 invitations between current members of one raid, in town.

Raid admission remains NativeJoin mode10. This flow creates/joins an owned
ordinary squad only after the recipient receives and accepts its invitation.
"""
from dataclasses import dataclass
from collections import deque
from time import monotonic
import struct
from .runtime import RaidError

@dataclass(eq=False)
class Invitation:
    sender: object
    recipient: object
    entry: object
    party: object
    expires: float
    notice: bytes
    packet: object = None
    sent: bool = False
    application: bool = False
    warming: bool = False
    recovery: object = None
    applicant_pause: object = None
    applicant_party: object = None
    applicant_group: int | None = None

@dataclass(eq=False)
class Reply:
    body: bytes
    expires: float
    packet: object = None
    target: int = 0
    entry: object = None

class SquadInvites:
    def __init__(self, service):
        self.service = service
        self.clock = monotonic
        self.pending = {}
        # One visible notice per client. Extra applications stay bound to
        # their original sender, host and party generation until promoted.
        self.waiting = {}
        self.replies = {}
        self.returns = {}

    def _same_return(self, entry, party, snapshot):
        # Historical recovery offers can never become current manual invites.
        return False

    def _event(self, outcome):
        from .local_bindings import _raid_event
        _raid_event(self.service,'event=squad_invite result='+outcome)

    def directory(self):
        value = getattr(self.service, 'ordinary_party', None)
        if value is None:
            raise RaidError('owned raid squads are unavailable')
        return value

    def actor(self, session):
        return self.service.native_lobby.lookup(session, session.selected_character_id)

    def current(self, invite, *, owners=None):
        lobby, entry = self.service.native_lobby, invite.entry
        if self.clock() >= invite.expires:
            raise RaidError('raid squad invitation expired')
        for actor in (invite.sender, invite.recipient):
            if owners is None:
                selected = lobby.lookup(actor.session, actor.character_id)
            else:
                # This is a self lookup, never a lookup of a remote UID.
                # Require the same live actor, town, epoch and namespace.
                with lobby._lock:
                    selected = lobby._own(actor.session, owners=owners)
            if selected is not actor or self.service.current(actor.character_id) is not entry:
                raise RaidError('raid squad invitation selection or membership changed')
            self.service.require_session(entry, actor.session, actor.character_id, actor.account_id)
            member = entry.domain.member(actor.character_id)
            if entry.domain.battle is not None and entry.domain._admitted.get(actor.character_id) != member:
                raise RaidError('post-start squad requires this raid\'s admitted members')
        if invite.sender.channel_id != invite.recipient.channel_id:
            raise RaidError('raid squad invitation channel changed')
        if invite.application and not self._same_applicant(invite):
            raise RaidError('squad applicant left or was reassigned')
        host = invite.recipient if invite.application else invite.sender
        joiner = invite.sender if invite.application else invite.recipient
        verified = entry if owners is not None else None
        party = self.actual_party(host, verified=verified)
        if invite.recovery and not self._same_return(entry,party,invite.recovery):
            raise RaidError('recovery squad or battle changed')
        if (not self.same_party(party, invite.party)
                or party is not None and (party.host_character_id != host.character_id or len(party.members) >= 4)
                or self.recipient_in_squad(joiner, verified=verified)):
            raise RaidError('raid squad invitation actual membership changed')
        return invite

    @staticmethod
    def same_party(first, second):
        return (first is second or first is not None and second is not None
            and first.entry is second.entry and (first.group, first.generation, first.party_id, first.host_character_id)
            == (second.group, second.generation, second.party_id, second.host_character_id))

    def _party(self, actor, verified):
        # prune() verified every seat under this same lock. Fresh lookups
        # outside the batch must still validate the entire directory.
        if verified is not None:
            return self.directory()._existing(verified, actor.session)
        return self.directory().current(actor.session, auto=False)

    def actual_party(self, actor, *, verified=None):
        party = self._party(actor, verified)
        return party if party is not None and party.group > 0 else None

    def recipient_in_squad(self, actor, *, verified=None):
        # A numbered one-member party is still alone. Only acceptance may
        # move that owner; a notice or decline retains its existing party.
        party = self._party(actor, verified)
        return party is not None and len(party.members) > 1

    def _pause(self, actor):
        return getattr(self.directory(), '_paused', {}).get(id(actor.session))

    def _same_applicant(self, invite):
        # Reject obsolete requests before counting reserved seats or sending
        # a prompt. Use immutable party identity, including "no party". The
        # normal owner/visibility checks still run on promotion and approval.
        sender, entry = invite.sender, invite.entry
        if (self._pause(sender) is not invite.applicant_pause
                or getattr(sender.session, '_raid_selected_epoch', None) is not sender.epoch
                or self.service.current(sender.character_id) is not entry
                or not any(m.character_id == sender.character_id and m.group == invite.applicant_group
                           for m in entry.domain.members)):
            return False
        current = next((p for p in self.directory()._parties.values()
                        if p.entry is entry and p.group > 0 and
                        any(seat.session is sender.session for seat in p.members)), None)
        return current is invite.applicant_party

    def _decline_unsent(self, invite, outcome):
        sender = invite.sender
        if (not invite.sent and sum(map(len, self.replies.values())) < 256
                and self.service.native_lobby._by_session.get(id(sender.session)) is sender
                and getattr(sender.session, '_raid_selected_epoch', None) is sender.epoch
                and self.service.current(sender.character_id) is invite.entry):
            self._event(outcome)
            self.replies.setdefault(sender, deque()).append(Reply(
                struct.pack('<HBI', invite.recipient.character_id, 0, 1), self.clock()+30,
                target=invite.recipient.character_id, entry=invite.entry))

    def prune(self):
        # Never share this snapshot with note_send or accept. Each of these
        # rechecks its own invitation before changing visible/approved state.
        owners = None
        if self.pending or self.waiting:
            invites = (*self.pending.values(), *self.waiting.values())
            owners = self.directory()._prune(extra_sessions=(
                actor.session for invite in invites for actor in (invite.sender, invite.recipient)))
        for actor, invite in tuple(self.pending.items()):
            try:self.current(invite, owners=owners)
            except RaidError:
                self.pending.pop(actor, None)
                # A mode0 notice can remain unsent while transports warm.
                # Complete the original request via the native decline layout.
                if self.clock() >= invite.expires:
                    self._decline_unsent(invite, 'expired_unsent')
        for key, invite in tuple(self.waiting.items()):
            recipient = invite.recipient
            if recipient in self.pending:
                if self.clock() < invite.expires and self._same_applicant(invite):
                    continue
                self.waiting.pop(key)
                self._decline_unsent(invite, 'queued_application_invalidated')
                continue
            self.waiting.pop(key)
            try:
                self.current(invite, owners=owners)
                self._activate(invite)
            except RaidError:
                self._decline_unsent(invite, 'queued_application_invalidated')
        for actor, replies in tuple(self.replies.items()):
            if (self.service.native_lobby._by_session.get(id(actor.session)) is not actor
                    or getattr(actor.session, '_raid_selected_epoch', None) is not actor.epoch):
                self.replies.pop(actor, None)
            else:
                retained = deque(reply for reply in replies if self.clock() < reply.expires
                                 and self.service.current(actor.character_id) is reply.entry)
                if retained:self.replies[actor] = retained
                else:self.replies.pop(actor, None)

    def _activate(self, invite):
        sender, recipient = invite.sender, invite.recipient
        self.service.native_lobby.queue_peer(recipient.session, sender.session)
        self.pending[recipient] = invite
        directory = self.directory()
        controller = getattr(directory, 'controller', None)
        if controller is not None:
            try:
                relay_invitation = directory._relay_mode((sender, recipient))
            except RaidError:
                relay_invitation = False
            if relay_invitation:
                controller.notify_squad_invitation()

    def request(self, session, body):
        from game.normal_party import NormalParties
        raw = NormalParties._fixed(body, 13)
        target, mode, value, aux, value2 = struct.unpack('<HBIHI', raw)
        if mode != 0:
            raise RaidError('raid squad invitation requires mode0')
        with self.service._lock:
            self.prune()
            sender = self.actor(session)
            recipient = self.service.native_lobby.lookup(session, target)
            if getattr(recipient.session,'_room_offer',None):
                raise RaidError('room return prompt pending')
            entry = self.service.current(sender.character_id)
            if sender is recipient or entry is None or self.service.current(target) is not entry:
                raise RaidError('squad invitation requires two different members of the same raid')
            directory = self.directory()
            directory._prune()
            party = sender_party = self.actual_party(sender)
            target_party = self.actual_party(recipient)
            application = (target_party is not None and
                (len(target_party.members) > 1 or party is None))
            if application:
                if (self.recipient_in_squad(sender) or target_party.host_character_id != recipient.character_id
                        or len(target_party.members) >= 4):
                    raise RaidError('join request requires an unassigned applicant and a host with a free slot')
                party = target_party
            if party is not None and (party.host_character_id != sender.character_id or len(party.members) >= 4):
                if not application:
                    raise RaidError('squad leader and a free four-member slot are required')
            if not application and self.recipient_in_squad(recipient):
                raise RaidError('invited raid member already belongs to a squad')
            directory._town(session, party, additional_sessions=(recipient.session,))
            old = self.pending.get(recipient)
            queued = False
            if old is not None:
                try:self.current(old)
                except RaidError:self.pending.pop(recipient, None)
                else:
                    if old.sender is sender or (recipient, sender) in self.waiting:
                        return [self.service._packet(1, 10, b'\1')], 'raid squad invitation remains pending'
                    if not (application and old.application and self.same_party(old.party, party)):
                        raise RaidError('raid member already has a pending squad invitation')
                    reserved = 1 + sum(host is recipient for host, _ in self.waiting)
                    if len(party.members) + reserved >= 4:
                        raise RaidError('no unreserved squad application slot')
                    queued = True
            if len(self.pending) + len(self.waiting) >= 256:
                raise RaidError('raid squad invitation queue is full')
            notice = struct.pack('<HBIHHHI', sender.character_id, 0, value, aux, 0, 0, value2)
            invite = Invitation(sender, recipient, entry, party, self.clock()+30, notice, application=application)
            if application:
                invite.applicant_pause = self._pause(sender)
                invite.applicant_party = sender_party
                invite.applicant_group = entry.domain.member(sender.character_id).group
            self.current(invite)
            if queued:
                self.waiting[recipient, sender] = invite
                self._event('application_queued_behind_notice')
            else:
                self._activate(invite)
            # Old timeout and explicit decline replies have no generation on the wire.
            if sender in self.replies:
                rows=deque(r for r in self.replies[sender] if r.target!=target)
                if len(rows)!=len(self.replies[sender]):self._event('queued_decline_superseded')
                if rows:self.replies[sender]=rows
                else:self.replies.pop(sender,None)
            return [self.service._packet(1, 10, b'\1')], 'raid squad invitation queued for its owned recipient'

    def pending_packets(self, session):
        with self.service._lock:
            self.prune()
            if self.returns:self.returns.clear()
            packets = []
            for actor, invite in tuple(self.pending.items()):
                # prune() has validated every visible or promoted invitation
                # under this same service lock. Revalidate at send and reply.
                if actor.session is session and not invite.sent:
                    if not self.service.native_lobby.visible(session, invite.sender.session):
                        if not getattr(invite,'visibility_wait',False):
                            self._event('visibility_wait')
                            invite.visibility_wait=True
                        continue
                    self.service._actor(session)
                    # An accepted mode0 reply cannot create a squad on sleeping
                    # endpoints. Wait before delivering the notice, without
                    # changing expiry or accepting a response ahead of its send.
                    directory=self.directory()
                    controller=getattr(directory,'controller',None)
                    if controller is not None:
                        from login.party_relay_client import RelayUnavailable
                        pair=(invite.sender,invite.recipient)
                        try:
                            if directory._relay_mode(pair):
                                controller.endpoints(directory._selections(pair),invitation=True)
                        except (RelayUnavailable,RaidError):
                            if not invite.warming:
                                invite.warming=True
                                self._event('waiting_transport')
                            continue
                    if invite.packet is None:
                        invite.packet = self.service._packet(0, 7, invite.notice)
                    packets.append(invite.packet)
            # Old replies have no generation. Finish a previous outgoing
            # request before opening the reverse-direction incoming notice.
            notices,packets=packets,[]
            for actor, replies in tuple(self.replies.items()):
                if actor.session is not session:
                    continue
                try:
                    if self.actor(session) is not actor:raise RaidError('expired reply actor')
                except RaidError:self.replies.pop(actor, None);continue
                self.service._actor(session)
                for reply in replies:
                    if reply.packet is None:
                        reply.packet = self.service._packet(0, 8, reply.body)
                    packets.append(reply.packet)
            return packets+notices

    def note_send(self, session, packet):
        if packet is None:
            return
        for actor, invite in tuple(self.pending.items()):
            if actor.session is session and invite.packet is packet:
                try:self.current(invite)
                except RaidError:self.pending.pop(actor, None);continue
                self.service._actor(session)
                if invite.warming and not invite.sent:self._event('notice_written_after_warm')
                elif not invite.sent:self._event('application_written' if invite.application else 'notice_written')
                invite.sent = True
        for actor, replies in tuple(self.replies.items()):
            if actor.session is session and any(reply.packet is packet for reply in replies):
                self.service._actor(session)
                remaining = deque(reply for reply in replies if reply.packet is not packet)
                if remaining:self.replies[actor] = remaining
                else:self.replies.pop(actor, None)

    def owns_response(self, session):
        with self.service._lock:
            return any(actor.session is session for actor in self.pending)

    def accept(self, session, body):
        if getattr(session,'_room_offer',None):
            from game.party_reentry import answer
            return answer(self.service.server,session,body)
        from game.normal_party import NormalParties
        sender_id, mode, reason = struct.unpack('<HBI', NormalParties._fixed(body, 7))
        with self.service._lock:
            self.prune()
            recipient = self.actor(session)
            invite = self.pending.get(recipient)
            if mode == 0 and invite is None and reason == 0:
                # A repeated accepted response may refresh an existing seat;
                # it must never create membership without a live invitation.
                sender = self.service.native_lobby.lookup(session, sender_id)
                directory = self.directory()
                party = self.actual_party(recipient)
                if (sender is recipient or party is None
                        or not self.same_party(party, self.actual_party(sender))):
                    raise RaidError('squad response has no matching delivered invitation')
                self.service._actor(session)
                return directory.join(session, struct.pack('<HBI', sender_id, 0, 0))
            if (mode != 0 or invite is None or not invite.sent
                    or invite.sender.character_id != sender_id):
                raise RaidError('squad response has no matching delivered invitation')
            self.current(invite)
            directory = self.directory()
            party = self.actual_party(invite.recipient if invite.application else invite.sender)
            if not self.same_party(party, invite.party):
                raise RaidError('invited squad or squad leader changed')
            directory._town(session, party, additional_sessions=(invite.sender.session,))
            if reason:
                if sum(len(replies) for replies in self.replies.values()) >= 256:
                    raise RaidError('raid squad reply queue is full')
                self.pending.pop(recipient, None)
                self.replies.setdefault(invite.sender, deque()).append(
                    Reply(struct.pack('<HBI', recipient.character_id, 0, reason), self.clock()+30,
                          target=recipient.character_id,entry=invite.entry))
                return [self.service._packet(1, 11, b'\1'+struct.pack('<HB', sender_id, 0))], 'raid squad invitation declined'
            if invite.application:
                ack = self.service._packet(1, 11, b'\1'+struct.pack('<HB', sender_id, 0))
                packets = directory.accept_application(session, invite.sender.session)
                self.pending.pop(recipient, None)
                return packets + [ack], 'raid squad join application accepted by its current host'
            with directory._transaction():
                if self.recipient_in_squad(recipient):
                    raise RaidError('recipient already joined another squad')
                if party is None:
                    old = directory.current(invite.sender.session, auto=False)
                    if old is not None:
                        if len(old.members) != 1:raise RaidError('sender already owns a squad')
                        directory._replace_members(old, ())
                    group = directory.free_group(invite.entry, creating_character_id=invite.sender.character_id)
                    party = directory._new(invite.entry, group, (invite.sender.session,), enforce_group=False)
                    directory._parties[(id(invite.entry), group)] = party
                    directory._history[id(invite.entry)] = invite.entry
                    directory._paused.pop(id(invite.sender.session), None)
                if len(party.members) >= 4:raise RaidError('raid squad is full')
                packets, note = directory.join(session, struct.pack('<HBI', sender_id, 0, 0))
            # Other invitations from this same not-yet-created squad bind to
            # its first accepted generation; later revisions keep that ID.
            for pending in self.pending.values():
                if pending.sender is invite.sender and pending.entry is invite.entry and pending.party is None:
                    pending.party = party
            self.pending.pop(recipient, None)
            return packets, 'raid squad invitation accepted; '+note
