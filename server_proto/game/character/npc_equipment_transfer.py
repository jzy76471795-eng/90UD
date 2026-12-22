"""歌兰蒂斯的灵魂跨界。资格和价格取自当前 PVF，附件保存原装备实例。"""
from collections import Counter
from functools import lru_cache
import json
import re

from game import npc_gift, player_mail
from game.character.epic_book import build_account_epic_piece_balance_sync_047e
from game.character.item_metadata import resolve_item_metadata
from game.native_mailbox import identity, store_for
from game.player_assist import _batch_notice
from pvf.epic_piece_index import get_epic_piece_index
from pvf.pvf_runtime import read_text


class TransferDenied(ValueError):
    pass


CATEGORIES = (("weapon",), ("coat", "shoulder", "pants", "shoes", "waist"),
              ("amulet", "wrist", "ring"), ("support", "magic stone", "earring"))


@lru_cache(maxsize=1)
def _prices():
    blocks = re.findall(r"(?ms)^\[stone type\]\s*\n(.*?)^\[/stone type\]", read_text("etc/cargotransportstone.etc"))
    block = next(b for b in blocks if b.split(maxsplit=1)[0] == "7")
    # Two scalar PVF fields have no explicit closing tag.
    fields = re.findall(r"(?ms)^\[cargo transport stone ([^\]\n]+)\]\s*\n(.*?)(?=^\[|\Z)", block)
    return {name: text.split() for name, text in fields}


def costs(meta):
    fields = _prices()
    def numbers(key):
        return tuple(map(int, fields[key]))
    def rows(key, width):
        data = numbers(key)
        return zip(*[iter(data)] * width, strict=True)

    equip_type = meta.equipment_type.strip("[]").lower()
    category = next((i for i, group in enumerate(CATEGORIES) if equip_type in group), -1)
    # The words "magic stone" occur inside a single PVF string.
    allowed = re.findall(r"\x60\[([^\]]+)\]\x60", " ".join(fields["enable equip type"]))
    if (category < 0 or equip_type not in allowed or meta.item_id in numbers("except index")
            or not meta.is_equipment or meta.is_avatar or meta.usable_period_days or meta.expiration_timestamp
            or meta.daily_delete or meta.item_id in (0, 1)):
        raise TransferDenied("该装备不符合歌兰蒂斯的跨界条件。")
    script = read_text(meta.source_path)
    if not script or re.search(r"(?im)^\[(?:grow(?:th)?(?: type| equipment| level)?|growtype|growthtype)\]", script):
        raise TransferDenied("该装备不能跨界。")
    level, rarity = meta.minimum_level, meta.rarity
    level_weight = next((weight for lo, hi, weight in rows("grade", 3) if lo <= level <= hi), 0)
    base = level_weight * dict(rows("rarity weight", 2)).get(rarity, 0)
    if base <= 0:
        raise TransferDenied("该装备等级或品质不能跨界。")
    souls = {r: weights for r, *weights in rows("soul weight", 5)}
    soul = dict(rows("soul index", 2))[rarity]
    soul_cost = numbers("chronicle cost")[0] if rarity == 5 else base * souls[rarity][category]
    if soul_cost <= 0:
        raise ValueError("invalid cargo transport soul price")
    materials = Counter({soul: soul_cost})
    crystal, *weights = numbers("element crystals cost weight")
    table = {r: values for r, *values in zip(*[iter(weights)] * 5, strict=True)}
    materials[crystal] += base * table[rarity][category]
    for r, required_level, item, count in rows("particular cost", 4):
        if (r, required_level) == (rarity, level):
            materials[item] += count
    piece, quantity = 0, 0
    if rarity == 4 and level > 65:
        piece = get_epic_piece_index().piece_for_equipment(meta.item_id)
        quantity = base * numbers("epic piece cost weight")[category]
        if piece <= 0 or quantity <= 0:
            raise TransferDenied("当前装备缺少对应的史诗碎片配置。")
    return materials, piece, quantity


@lru_cache(maxsize=256)
def _offers_transfer(npc):
    path = npc_gift._npc_paths().get(npc)
    try:
        return bool(path and "`[trans using soul]`" in read_text("npc/" + path).lower())
    except KeyError:
        return False


def handle_npc_transfer(server, session, stone_slot, equip_slot, recipient_index):
    from game.character.cargo_transport import ACK, OPCODE
    repo = server._repo()
    try:
        try:
            nearby = npc_gift._area_npcs(getattr(session, "cur_town_id", None), getattr(session, "cur_area_id", None))
        except KeyError:
            nearby = ()
        if (not getattr(session, "selected_character_id", None) or not getattr(session, "account_id", None)
                or stone_slot != 0 or equip_slot <= 0 or getattr(session, "in_dungeon_run", False)
                or getattr(session, "in_dungeon_select", False)
                or not any(_offers_transfer(n) for n in nearby)):
            raise TransferDenied("请在歌兰蒂斯处选择要跨界的装备。")
        with repo.inventory_transaction_scope() as conn:
            cid = identity(server, session, conn)
            aid = session.account_id
            roster = repo.list_by_account(aid, maintain_inventory=False)
            if recipient_index >= len(roster) or roster[recipient_index].character_id == cid:
                raise TransferDenied("请选择本账号的其他角色接收装备。")
            recipient = roster[recipient_index].character_id
            row = conn.execute("SELECT * FROM character_items WHERE owner_scope='character' AND owner_id=? AND character_id=? AND list_type=0 AND slot_index=?", (cid, cid, equip_slot)).fetchone()
            if (row is None or row["item_kind"] != "equipment" or row["stack_count"] != 1
                    or row["equipment_lock_id"] or row["sort_lock_flag"] or row["pet_serial_or_handle"] or row["expire_time"]):
                raise TransferDenied("该装备为空、已锁定或属于期限装备。")
            meta = resolve_item_metadata(row["item_template_id"])
            materials, piece, count = costs(meta)
            for item, required in materials.items():
                if required <= 0:
                    raise ValueError("invalid transfer cost")
                ok, _, _ = repo.consume_inventory_by_template(cid, item, required)
                if not ok:
                    name = resolve_item_metadata(item).name or str(item)
                    raise TransferDenied(f"跨界材料不足，需要{name} × {required}。")
            if piece and conn.execute(
                "UPDATE account_epic_piece_balances SET balance=balance-?, updated_at=CURRENT_TIMESTAMP WHERE account_id=? AND piece_id=? AND balance>=?",
                (count, aid, piece, count)).rowcount != 1:
                raise TransferDenied(f"对应的史诗碎片不足，需要 {count} 个。")
            player_mail.ensure_schema(conn)
            mid = store_for(server).send_mail({"characterId": recipient, "title": "装备跨界", "body": "歌兰蒂斯已送达跨界装备，请领取附件。"}, conn)
            attachment = conn.execute("INSERT INTO gmkit_mail_items(mail_id,position,item_id,quantity,item_name) VALUES(?,0,?,1,?)", (mid, meta.item_id, meta.name)).lastrowid
            if max(mid, attachment) >= player_mail.ITEM_ID_BASE:
                raise TransferDenied("邮件编号超出范围，装备与材料均已保留。")
            conn.execute("INSERT INTO gmkit_player_mails VALUES(?,?,?,?,1)", (mid, cid, "歌兰蒂斯", 0))
            conn.execute("INSERT INTO gmkit_player_mail_items VALUES(?,?)", (attachment, json.dumps(dict(row), ensure_ascii=False)))
            conn.execute("DELETE FROM character_items WHERE item_uid=?", (row["item_uid"],))
            packets = [server._codec_response(1, OPCODE, ACK.pack(1, stone_slot, equip_slot, 0, 0, 2))]
            packets.extend(player_mail.inventory_packets(server, session))
            if piece:
                packets.append(server._codec_response(0, 0x047E, build_account_epic_piece_balance_sync_047e(repo, aid)))
        return packets, "cargo_transport npc_ok"
    except TransferDenied as exc:
        return [_batch_notice(server, str(exc))], "cargo_transport npc_rejected: " + str(exc)
