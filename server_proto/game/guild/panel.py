"""Authenticated actions for the native guild panel."""

import struct
from time import time

from game.native_chat import _end, _string, dstring, service_for
from game.chain_loader import load_chain
from game.guild.guild_benefits import pack_guild_membership_status_rows
from game.raid.runtime import RaidError

REFRESH = 0x0153
BOARD = 0x0154
POST = 0x0155
DELETE_POST = 0x0156
DONATE_GOLD = 0x015A
CHANGE_INTRODUCTION = 0x02E3
NOTICE = 0x009A
LEAVE = 0x0099
DELEGATE = 0x009B
CONTRIBUTION = 0x0329
ATTENDANCE_DETAIL = 0x02E9
BUY_CONTENT = 0x02F8
CHANGE_MARK = 0x0312
SET_RECOMMENDED_CHANNEL = 0x033D
GRADE_PERMISSIONS = 0x02EB
GRADE_NAME = 0x02EC
ASSIGN_GRADE = 0x007E
MEMBER_BOARD_POST = 0
MEMBER_BOARD_MESSAGE_MAX_BYTES = 119
TEXT_REQUESTS = {
    NOTICE: (100, True), POST: (MEMBER_BOARD_MESSAGE_MAX_BYTES, False), DELEGATE: (30, False),
    CHANGE_INTRODUCTION: (80, True), GRADE_NAME: (20, False), ASSIGN_GRADE: (30, False),
}


def handle_mark_command(server, session, account_id: int, character_id: int, argument: bytes):
    """A private chat command for clients where the mark-selector window is hidden."""
    panel = server.guild_member_list_0043
    try:
        index = argument.strip()
        if not 1 <= len(index) <= 3 or not index.isdigit() or not 1 <= int(index) <= 100:
            raise ValueError("invalid built-in guild mark")
        panel._repository().set_guild_mark(account_id, character_id, int(index))
    except ValueError as exc:
        packets = []
        message = ("用法：!guildmark 1–100" if str(exc) == "invalid built-in guild mark"
                   else "只有会长可以更换公会图标。")
    else:
        packets, _ = panel.handle_guild_member_list_0043(b"", session=session)
        message = f"已应用公会图标 {int(index)}。"
    packets.append(server._codec_response(1, 0x0011, b"\1"))
    notification = b"\0\0" + dstring("系统".encode("utf-8")) + b"\0" + dstring(message.encode("utf-8"))
    packets.append(server._codec_response(0, 0x0041, notification))
    return packets, "private guild mark command"


def _text(body: bytes, *, limit: int, allow_empty: bool = False) -> bytes:
    text, end = _string(body, 0, limit * 4, empty=allow_empty)
    _end(body, end)
    try:
        value = text.decode("utf-8")
    except UnicodeDecodeError:
        value = text.decode("cp936")
    raw = value.strip().encode("utf-8")
    if len(value) > limit or (not raw and not allow_empty):
        raise ValueError("invalid guild text")
    return raw


def is_compact_text_request(opcode: int, body: bytes) -> bool:
    """Recognize stock guild text writers that send a direct compact body."""
    config = TEXT_REQUESTS.get(opcode)
    if opcode == GRADE_NAME:
        if body[:1] not in (b'\1', b'\2', b'\3', b'\4'):
            return False
        body = body[1:]
    elif opcode == ASSIGN_GRADE:
        if body[-1:] not in (b'\2', b'\3', b'\4', b'\5'):
            return False
        body = body[:-1]
    if config is None or len(body) < 4 or int.from_bytes(body[:4], 'little') != len(body) - 4:
        return False
    limit, allow_empty = config
    try:
        value = _text(body, limit=limit, allow_empty=allow_empty)
    except ValueError:
        return False
    return opcode != POST or len(value) <= MEMBER_BOARD_MESSAGE_MAX_BYTES


def _board_body(posts) -> bytes:
    body = bytearray((1, 0, len(posts)))
    now = int(time())
    for row in posts:
        # Entry kinds 15 and up are rendered in the separate history pane.
        body += bytes((0, MEMBER_BOARD_POST, 0))
        body += dstring(row["author_name"])
        elapsed = max(0, min(now - row["posted_at"], 0xFFFFFFFF))
        body += struct.pack("<II", row["post_id"], elapsed)
        body += dstring(row["message"])
    return bytes(body)


def _contribution_body(rows) -> bytes:
    data = bytearray()
    for points, timestamp, name, kind in rows:
        # S1/0329 is copied as 50 native records. The UI reads the timestamp
        # with localtime32 and treats the character name as an ANSI C string.
        name_bytes = name.encode("cp936", "replace")[:31].decode("cp936", "ignore").encode("cp936")
        data += struct.pack(
            "<I32sII", min(timestamp, 0x7FFFFFFF), name_bytes,
            min(points, 0xFFFFFFFF), kind,
        )
    return bytes((1,)) + data.ljust(0x898, b"\0")


def route(server, opcode, raw, session):
    def packet(flag, code, body):
        return server._codec_response(flag, code, body)

    try:
        chat = service_for(server)
        sender = chat._directory().chat_selection(session, sender=True)
        _, _, account_id, _, character_id, *_ = sender
        panel = server.guild_member_list_0043
        repo = panel._repository()
        guild_id = repo.get_active_guild_id(account_id, character_id)
        body = bytes(raw)
        if opcode == SET_RECOMMENDED_CHANNEL:
            _end(body, 0)
            raise ValueError("guild recommended channel unavailable")
        if opcode == LEAVE:
            if not any(body[:4]) and len(body) >= 4:
                _end(body, 4)
            else:
                raise ValueError("self withdrawal requires the native zero target")
            left = repo.leave_guild(account_id, character_id)
            if left is None:
                return [packet(1, LEAVE, b"\0\x04")], "guild leader has remaining members"
            name, guild_name = left
            ack = b"\1\1" + dstring(guild_name.encode("utf-8")) + dstring(name)
            packets = [packet(1, LEAVE, ack), packet(0, 0x97, b"")]
            packets.extend(payload for payload, _ in pack_guild_membership_status_rows(server, False, session=session))
            return packets, "guild membership removed"
        if opcode == NOTICE:
            message = _text(body, limit=100, allow_empty=True)
            repo.set_guild_notice(account_id, character_id, message)
            chat.publish_guild_notice(sender, guild_id, message)
            return [packet(1, NOTICE, b"\1"), packet(0, 0x8D, dstring(message))], "guild notice saved"
        if opcode == CHANGE_INTRODUCTION:
            message = _text(body, limit=TEXT_REQUESTS[CHANGE_INTRODUCTION][0], allow_empty=True)
            repo.set_guild_introduction(account_id, character_id, message)
            snapshot, _ = panel.handle_guild_member_list_0043(b"", session=session)
            return snapshot, "guild introduction saved"
        if opcode == DELEGATE:
            target = _text(body, limit=30).decode("utf-8")
            target_id = repo.delegate_guild_leadership(account_id, character_id, target)
            if target_id is None:
                return [packet(1, DELEGATE, b"\0\x22")], "guild delegation target is not eligible"
            snapshot, _ = panel.handle_guild_member_list_0043(b"", session=session)
            return [packet(1, DELEGATE, b"\1"), *snapshot], f"guild leadership delegated to character={target_id}"
        if opcode == DONATE_GOLD:
            _end(body, 4)
            amount, = struct.unpack_from("<I", body)
            total = repo.donate_gold(server._repo(), account_id, character_id, amount, time())
            snapshot, _ = panel.handle_guild_member_list_0043(b"", session=session)
            wallet = load_chain("helper-dungeon_payloads.py").build_wallet_gold_update_000e(total)
            return [packet(0, 0x000E, wallet), *snapshot, packet(1, DONATE_GOLD, b"\1")], (
                "guild gold donation recorded"
            )
        if opcode in (GRADE_PERMISSIONS, GRADE_NAME, ASSIGN_GRADE):
            if opcode == GRADE_PERMISSIONS:
                _end(body, 5)
                grade, mask = struct.unpack_from('<BI', body)
                repo.set_guild_grade_permissions(account_id, character_id, grade, mask)
            elif opcode == GRADE_NAME:
                if not body:
                    raise ValueError('missing guild grade')
                name = _text(body[1:], limit=20).decode('utf-8')
                repo.set_guild_grade_name(account_id, character_id, body[0], name)
            else:
                _, end = _string(body, 0, 120)
                if end >= len(body):
                    raise ValueError('missing target guild grade')
                _end(body, end + 1)
                name = _text(body[:end], limit=30).decode('utf-8')
                repo.assign_guild_grade(account_id, character_id, name, body[end])
            snapshot, _ = panel.handle_guild_member_list_0043(b'', session=session)
            return snapshot, f'guild grade settings saved opcode={opcode:04X}'
        if opcode in (REFRESH, ATTENDANCE_DETAIL, BUY_CONTENT, CHANGE_MARK):
            now = time()
            size = {REFRESH: 0, ATTENDANCE_DETAIL: 0, BUY_CONTENT: 4, CHANGE_MARK: 1}[opcode]
            _end(body, size)
            if opcode == ATTENDANCE_DETAIL:
                names = repo.attendance_names(account_id, character_id, now)
                payload = struct.pack("<BH", 1, len(names))
                payload += b"".join(dstring(name.encode("utf-8")) for name in names)
                return [packet(1, opcode, payload)], "guild daily attendance list loaded"
            if opcode == REFRESH:
                members = repo.get_member_list_for_character(character_id)
                if members is None:
                    raise ValueError("guild no longer available")
                return [packet(0, 0x46, panel.info_body(members, session))], "guild information refreshed"
            if opcode == BUY_CONTENT:
                repo.buy_guild_content(account_id, character_id, struct.unpack_from("<I", body)[0], now)
            else:
                repo.set_guild_mark(account_id, character_id, body[0])
            # The 0046 reader initializes the guild ID and also refreshes UI
            # state. Follow it with the roster to restore the true member count.
            snapshot, _ = panel.handle_guild_member_list_0043(b"", session=session)
            return [*snapshot, packet(1, opcode, b"\1")], f"guild panel state refreshed opcode={opcode:04X}"
        if opcode == CONTRIBUTION:
            _end(body, 0)
            rows = repo.guild_contribution_history(account_id, character_id)
            return [packet(1, CONTRIBUTION, _contribution_body(rows))], "guild contribution history loaded"
        if opcode == BOARD:
            # The initial Stage3 tab request is bodyless. Its refresh buttons
            # can also send a single selector byte.
            if body:
                if body[0] not in (0, 1):
                    raise ValueError("invalid guild board request")
                _end(body, 1)
        elif opcode == POST:
            message = _text(body, limit=MEMBER_BOARD_MESSAGE_MAX_BYTES)
            if len(message) > MEMBER_BOARD_MESSAGE_MAX_BYTES:
                raise ValueError("guild post exceeds client display capacity")
            repo.post_guild_board(account_id, character_id, message)
        elif opcode == DELETE_POST:
            if len(body) < 4:
                raise ValueError("invalid guild post ID")
            _end(body, 4)
            repo.delete_guild_board_post(account_id, character_id, int.from_bytes(body[:4], "little"))
        posts = repo.guild_board(account_id, character_id)
        response = POST if opcode == POST else BOARD
        return [packet(1, response, _board_body(posts))], "guild board loaded"
    except (RaidError, ValueError) as exc:
        if opcode == REFRESH:
            return [], "guild refresh rejected: " + str(exc)
        error_code = 1 if opcode in (BOARD, POST) else 0x24
        failure = []
        if opcode == DONATE_GOLD:
            message = {
                "active guild membership required": "加入公会后才可捐赠金币。",
                "invalid guild gold donation": "请按 1,000 金币的整数倍捐赠，单次最多 1,000,000 金币。",
                "guild gold donation already made today": "今天已经捐赠过金币。每日 06:00 可再次捐赠。",
                "insufficient gold for guild donation": "金币不足，捐赠未完成。",
            }.get(str(exc), "公会金币捐赠未完成。")
            notification = b"\0\0" + dstring("系统".encode("utf-8")) + b"\0" + dstring(message.encode("utf-8"))
            failure.append(packet(0, 0x0041, notification))
        if opcode == SET_RECOMMENDED_CHANNEL:
            error_code = {"guild recommendation requires the guild leader": 0x13,
                          "guild recommended channel unavailable": 7}.get(str(exc), error_code)
        if opcode == BUY_CONTENT:
            error_code = {
                "insufficient guild mileage": 0x16,
                "guild content is already active": 0x09,
                "guild member limits must be expanded in order": 0x09,
                "guild content is currently unavailable": 0x14,
            }.get(str(exc), error_code)
        return [*failure, packet(1, opcode, bytes((0, error_code)))], (
            "guild panel request rejected: " + str(exc)
        )
