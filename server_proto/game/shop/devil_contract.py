"""90US settlement for the eight perks in the CN Devil Contract catalog."""

from dataclasses import dataclass
from functools import lru_cache
import re
import sqlite3
import struct

from game.character.fatigue_flow import RESET_UTC_OFFSET_SECONDS
from pvf import pvf_runtime


GOLD_CARD, DOUBLE_JAR, QUEST_HELPER, SEVEN_BUFF, HP_MP, WEAKNESS, REPAIR, FAST_JAR = range(8)
SLOTS = tuple(range(8))
DAILY_LIMITS = {GOLD_CARD: 10, DOUBLE_JAR: 8, QUEST_HELPER: 1, SEVEN_BUFF: 10, REPAIR: 6}
JAR_DAILY_MAXIMUM = 30
COMMODITIES = frozenset((
    100537, 100538, 100539, 100540, 100541, 100542, 100545, 100546, 100547, 100548,
    100549, 100550, 100625, 100817, 100818, 100882, 100883, 103156,
))
SHOP_PATH = 'etc/(r)cerashop.etc'
OFFER_PATH = 'etc/90us/devil_contract_commodities.etc'
RULES_PATH = 'etc/chn_characpremium.etc'

SCHEMA = (
    """CREATE TABLE IF NOT EXISTS devil_contract_account_services (
        account_id INTEGER NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
        service_slot INTEGER NOT NULL CHECK(service_slot BETWEEN 0 AND 7),
        end_time INTEGER NOT NULL CHECK(end_time >= 0),
        PRIMARY KEY(account_id, service_slot)
    )""",
    """CREATE TABLE IF NOT EXISTS devil_contract_daily_uses (
        character_id INTEGER NOT NULL REFERENCES characters(character_id) ON DELETE CASCADE,
        service_slot INTEGER NOT NULL CHECK(service_slot BETWEEN 0 AND 7),
        day_number INTEGER NOT NULL,
        used INTEGER NOT NULL CHECK(used BETWEEN 0 AND 30),
        PRIMARY KEY(character_id, service_slot)
    )""",
    """CREATE TABLE IF NOT EXISTS devil_contract_jar_daily_cap (
        account_id INTEGER PRIMARY KEY REFERENCES accounts(account_id) ON DELETE CASCADE,
        day_number INTEGER NOT NULL,
        cap INTEGER NOT NULL CHECK(cap BETWEEN 8 AND 30)
    )""",
)


@dataclass(frozen=True)
class Offer:
    item_id: int
    days: int
    price: int
    slots: tuple[int, ...]

    @property
    def shop_display_item_id(self):
        if len(self.slots) != 1:
            return self.item_id
        duration_index = (7, 30).index(self.days)
        return 490796000 + 2 * self.slots[0] + duration_index


@dataclass(frozen=True)
class Catalog:
    offers: dict[int, Offer]
    double_jars: frozenset[int]
    quest_dolls: tuple[int, ...]


TOKEN = re.compile(r"`([^`]+)`|^\s*(-?[0-9]+)\s*$", re.M)


def _fields(text, section):
    opening = f'[{section}]'
    if opening not in text:
        return []
    fields = text.split(opening, 1)[1].split(f'[/{section}]', 1)[0]
    fields = fields.split('\n[', 1)[0]
    return [word or number for word, number in TOKEN.findall(fields)]


def parse_catalog(shop_text, rules_text):
    offers = {}
    for section in ('selectable character premium', 'charac premium package'):
        fields = _fields(shop_text, section)
        if len(fields) % 9:
            raise ValueError(f'invalid Devil Contract rows in {section}')
        for start in range(0, len(fields), 9):
            row = fields[start:start + 9]
            commodity, item = map(int, row[:2])
            if commodity == -1 and section == 'selectable character premium':
                continue
            if section == 'selectable character premium':
                slot, days, price = int(row[2]), int(row[3]), int(row[5])
                if slot not in SLOTS:
                    raise ValueError(f'invalid Devil Contract service {slot}')
                slots = (slot,)
            else:
                days, price = int(row[7]), int(row[2])
                slots = SLOTS
            if commodity <= 0 or item <= 0 or days <= 0 or price <= 0 or commodity in offers:
                raise ValueError(f'invalid Devil Contract offer {commodity}')
            offers[commodity] = Offer(item, days, price, slots)
    if not offers:
        return Catalog({}, frozenset(), ())
    if offers.keys() != COMMODITIES:
        raise ValueError('incomplete Devil Contract merchandise')
    jars = tuple(map(int, _fields(rules_text, 'lottery_onemore')))
    dolls = tuple(map(int, _fields(rules_text, 'quest_helper')))
    if (len(jars) != 189 or jars[1] != DAILY_LIMITS[DOUBLE_JAR]
            or len(dolls) != 8 or set(dolls[4:]) != {2681922, 2681923, 2681924, 2681925}):
        raise ValueError('invalid CN Devil Contract resource rules')
    return Catalog(offers, frozenset(jars[2:]), dolls[4:])


@lru_cache(maxsize=4)
def _catalog_for_pvf(pvf_sha256):
    reader = pvf_runtime.ensure_shared_reader()
    if reader.source_sha256 != pvf_sha256:
        raise RuntimeError('Devil Contract PVF changed during catalog read')
    try:
        shop = reader.read_text(OFFER_PATH)
    except KeyError:
        return Catalog({}, frozenset(), ())
    return parse_catalog(shop, reader.read_text(RULES_PATH))


def live_catalog():
    reader = pvf_runtime.ensure_shared_reader()
    return _catalog_for_pvf(reader.source_sha256)


def prepare_schema(conn):
    if getattr(conn, "dialect", None) == "mysql":
        return
    for statement in SCHEMA:
        conn.execute(statement)
    old = conn.execute(
        "SELECT 1 FROM sqlite_master WHERE type='table' AND name='devil_contract_free_gold_card_usage'"
    ).fetchone()
    if old:
        conn.execute(
            'INSERT OR IGNORE INTO devil_contract_daily_uses (character_id,service_slot,day_number,used) '
            'SELECT character_id,0,day_number,used FROM devil_contract_free_gold_card_usage'
        )


def service_day(now):
    return (int(now) + RESET_UTC_OFFSET_SECONDS) // 86400


def expiry(conn, account_id, slot):
    try:
        row = conn.execute(
            'SELECT end_time FROM devil_contract_account_services WHERE account_id=? AND service_slot=?',
            (account_id, slot),
        ).fetchone()
    except sqlite3.OperationalError as error:
        if str(error) == 'no such table: devil_contract_account_services':
            return 0
        raise
    return int(row[0]) if row else 0


def active(conn, account_id, slot, now):
    return expiry(conn, account_id, slot) > now


def account_service_active(repo, account_id, slot, now):
    with repo.open() as conn:
        return active(conn, account_id, slot, now)


def _jar_limit(conn, account_id, day):
    row = conn.execute(
        'SELECT cap FROM devil_contract_jar_daily_cap WHERE account_id=? AND day_number=?',
        (account_id, day),
    ).fetchone()
    return int(row[0]) if row else DAILY_LIMITS[DOUBLE_JAR]


def _use_count(conn, character_id, slot):
    return conn.execute(
        'SELECT day_number, used FROM devil_contract_daily_uses WHERE character_id=? AND service_slot=?',
        (character_id, slot),
    ).fetchone()


def consume_daily(conn, account_id, character_id, slot, now):
    owner = conn.execute(
        'SELECT account_id FROM characters WHERE character_id=? AND delete_flag=0',
        (character_id,),
    ).fetchone()
    if owner is None or int(owner[0]) != account_id or not active(conn, account_id, slot, now):
        return False
    day = service_day(now)
    remaining_limit = _jar_limit(conn, account_id, day) if slot == DOUBLE_JAR else DAILY_LIMITS[slot]
    row = _use_count(conn, character_id, slot)
    used = int(row[1]) if row and int(row[0]) == day else 0
    if (row and int(row[0]) > day) or used >= remaining_limit:
        return False
    if row is None:
        conn.execute('INSERT INTO devil_contract_daily_uses VALUES(?,?,?,?)', (character_id, slot, day, used + 1))
    else:
        conn.execute('UPDATE devil_contract_daily_uses SET day_number=?,used=? WHERE character_id=? AND service_slot=?',
                     (day, used + 1, character_id, slot))
    return True


def purchase(repo, account_id, character_id, offer, now):
    """Charge once and renew every selected service in the same transaction."""
    with repo.inventory_transaction_scope() as conn:
        prepare_schema(conn)
        owner = conn.execute(
            'SELECT a.cera FROM characters c JOIN accounts a ON a.account_id=c.account_id '
            'WHERE c.character_id=? AND c.account_id=? AND c.delete_flag=0',
            (character_id, account_id),
        ).fetchone()
        if owner is None or int(owner[0]) < offer.price:
            raise ValueError('devil_contract_cera_or_owner')
        mileage_before, mileage_after = repo._settle_cerashop_cera_and_mileage_tx(
            conn, account_id, offer.price, 0,
        )
        mysql = getattr(conn, "dialect", None) == "mysql"
        for slot in offer.slots:
            prior = expiry(conn, account_id, slot)
            end = max(prior, now) + offer.days * 86400
            expiry_upsert = ('ON DUPLICATE KEY UPDATE end_time=new_service.end_time' if mysql
                             else 'ON CONFLICT(account_id,service_slot) DO UPDATE SET end_time=excluded.end_time')
            new_service = ' AS new_service ' if mysql else ' '
            conn.execute('INSERT INTO devil_contract_account_services VALUES(?,?,?)' + new_service + expiry_upsert,
                         (account_id, slot, end))
            if slot == DOUBLE_JAR:
                day = service_day(now)
                cap = DAILY_LIMITS[DOUBLE_JAR]
                if prior > now:
                    cap = min(JAR_DAILY_MAXIMUM, _jar_limit(conn, account_id, day) + cap)
                cap_upsert = ('ON DUPLICATE KEY UPDATE day_number=new_service.day_number,cap=new_service.cap' if mysql
                              else 'ON CONFLICT(account_id) DO UPDATE SET day_number=excluded.day_number,cap=excluded.cap')
                conn.execute('INSERT INTO devil_contract_jar_daily_cap VALUES(?,?,?)' + new_service + cap_upsert,
                             (account_id, day, cap))
        return int(owner[0]) - offer.price, mileage_before, mileage_after


def service_body(conn, account_id, character_id, now):
    """Project eight absolute expiry times and character-day usage counters."""
    day = service_day(now)
    blob = bytearray(74)
    for slot in SLOTS:
        cutoff = expiry(conn, account_id, slot)
        offset = 6 + slot * 9
        struct.pack_into('<I', blob, offset, min(cutoff, 0xFFFFFFFF) if cutoff > now else 0)
        row = _use_count(conn, character_id, slot)
        used = int(row[1]) if slot != QUEST_HELPER and row and int(row[0]) == day else 0
        blob[offset + 4] = used
    return b'\x01\x01\x00' + blob


class _UnsettledFreeCard(Exception):
    pass


def settle_free_gold_card(repo, character_id, ordinary_cost, deliver_without_charge, now):
    if ordinary_cost <= 0:
        return None
    account_id = repo.get_account_id_for_character(character_id)
    with repo.open() as conn:
        if not account_id or not active(conn, account_id, GOLD_CARD, now):
            return None
    outcome = None
    try:
        with repo.inventory_transaction_scope() as conn:
            if not consume_daily(conn, account_id, character_id, GOLD_CARD, now):
                return None
            outcome, delivered = deliver_without_charge()
            if not delivered:
                raise _UnsettledFreeCard()
    except _UnsettledFreeCard:
        pass
    return outcome


def issue_daily_quest_dolls(repo, account_id, character_id, now):
    if not account_service_active(repo, account_id, QUEST_HELPER, now):
        return False
    dolls = live_catalog().quest_dolls
    if not dolls:
        return False
    try:
        with repo.inventory_transaction_scope() as conn:
            if not consume_daily(conn, account_id, character_id, QUEST_HELPER, now):
                return False
            for item in dolls:
                ok, note, _slot = repo.grant_inventory_item(
                    character_id, item, 1, require_full_capacity=True,
                )
                if not ok:
                    raise ValueError(note)
    except ValueError:
        return False
    return True
