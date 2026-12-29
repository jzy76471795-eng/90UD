"""Complete public peer snapshots built by the existing frozen-US factories."""
from dataclasses import replace
from threading import Lock
from game.chain_loader import load_chain
from game.character.payloads import build_userinfo_subtype0_min, build_userinfo_subtype1_min
from game.character.native_profile_projection import userinfo0_projection, _stamp_userinfo0
from game.character.adventure_group import calculate_adventure_group_for_character
from game.guild.guild_repository import GuildRepository
from game.raid.runtime import RaidError


class _ProfileEquipment:
    """Keep a successful live read local to one pair of packets."""

    def __init__(self, repo, cid):
        self.repo, self.cid = repo, cid
        self.loaded = False

    def list_equipped_items(self, cid):
        if cid != self.cid:
            raise RaidError('peer equipment owner changed')
        rows = self.repo.list_equipped_items(cid)
        self.loaded = rows is not None
        return rows


def _profile_guilds(server, repo):
    """Reuse only the verified schema binding. Each guild read opens its own session."""
    def matching():
        binding = getattr(server, '_party_profile_guilds', None)
        if binding is not None and binding[0] is repo:
            try:
                return GuildRepository.for_character_repository(repo, cached=binding[1])
            except ValueError:
                # A changed database binding must pass a fresh schema check.
                return None

    guilds = matching()
    if guilds is None:
        # Only cold initialization is serialized, independently per GameServer.
        with vars(server).setdefault('_party_profile_guild_lock', Lock()):
            guilds = matching()
            if guilds is None:
                guilds = GuildRepository.for_character_repository(repo)
                server._party_profile_guilds = (repo, guilds)
    return guilds


def build_profiles(server, member, *, record_equipment_layout=False):
    """Run on the profile owner's account thread, outside coordinator locks."""
    selection = member.selection
    if server.account_id != member.account_id:
        raise RaidError('peer snapshot requires its actual account thread')
    if selection[2] != member.account_id or selection[4] != member.character_id:
        raise RaidError('peer snapshot selection changed')
    # Both packets describe the same actor in this room. Never enumerate the
    # account roster or pull an appearance cached from a previous room.
    repo = server._repo()
    helper = load_chain('helper-dungeon_preselect_weapon_avatar_userinfo1.py')
    record = helper.load_owned_character(repo, member.account_id, member.character_id)
    if (record is None or record.account_id != member.account_id
            or record.character_id != member.character_id):
        raise RaidError('peer public snapshot is not account owned')
    resolve = load_chain('helper-userinfo_equipment.py').resolve_enter_room_equipment
    source = _ProfileEquipment(repo, member.character_id)
    equipment, _ = resolve(record, enabled=True, backfill_from_pvf=False,
                           repo=source, prefer_live_db=True)
    guilds = _profile_guilds(server, repo)
    guild = guilds.get_guild_for_character(member.character_id)
    town = build_userinfo_subtype0_min(record, equipment,
        guild_id=int(guild.guild_id) if guild else 0, guild_name=guild.display_name if guild else '')
    projection = userinfo0_projection(town)
    if projection is None or projection.character_id != member.character_id:
        raise RaidError('peer public snapshot factory ownership mismatch')
    raw = bytearray(town)
    if len(raw) < 43 or raw[:4] != b'\0\1\0\0':
        raise RaidError('peer public snapshot has an unsupported namespace')
    state_offset = 43 + int.from_bytes(raw[39:43], 'little') + 5
    if state_offset >= len(raw):
        raise RaidError('peer public snapshot state is truncated')
    # Frozen018D0780 ->018D0AD3 ->00A94114: town state would overwrite
    # actor+34. Keep the original stamped factory body with dungeon state1.
    raw[state_offset] = 1
    public = _stamp_userinfo0(bytes(raw), character_id=member.character_id,
                             weakness_offset=projection.weakness_offset)
    level, exp, expertise = repo.get_character_progression(member.character_id)
    record = replace(record, level=int(level), exp=int(exp), expertise_exp=int(expertise))
    if not source.loaded:
        # Appearance may have fallen back after a transient DB error. Keep
        # the combat packet's independent chance to obtain the live rows.
        equipment, _ = resolve(record, enabled=True, backfill_from_pvf=False,
                               repo=repo, prefer_live_db=True)
    skills, _ = helper._load_skill_page(repo, record)
    from game.character.collectbox_buff_panel import project_dungeon_peer_skills
    skills = project_dungeon_peer_skills(repo, (member.character_id, member.account_id), skills)
    quests = load_chain('helper-quest_completion_snapshot.py').load_finished_quest_snapshot(
        repo, member.character_id)
    adventure = calculate_adventure_group_for_character(repo, record)
    combat = build_userinfo_subtype1_min(record, exp=int(exp), skills=skills,
        entry_flag=0, equipment=equipment, finished_quest_ids=quests.finished_quest_ids,
        adventure_group_level=int(adventure.adventure_level),
        guild_membership_active=guilds.is_character_in_guild(member.character_id),
        record_equipment_layout=record_equipment_layout)
    # Frozen018D3A70 reads the target UID here; it is not an own-only message.
    if combat[:4] != b'\1\1\0\0' or int.from_bytes(combat[22:24], 'little') != member.character_id:
        raise RaidError('peer combat snapshot factory ownership mismatch')
    return public, combat
