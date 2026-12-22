"""Explicit one-shot jar choices for US clients with a slot-only open request."""

from dataclasses import dataclass
from time import monotonic, time

from game.shop import devil_contract


@dataclass(frozen=True)
class JarChoice:
    character_id: int
    generation: int
    expires_at: float
    double: bool = False
    fast: bool = False
    count: int | None = None


def _parse(words):
    if words == [b'double']:
        return True, False, None
    if len(words) not in (2, 3) or words[0] != b'fast':
        return None
    double = len(words) == 3
    if double and words[2] != b'double':
        return None
    if words[1] == b'all':
        return double, True, None
    quantity = words[1]
    if quantity.isdigit() and len(quantity) <= 10 and 0 < int(quantity) <= 0xFFFFFFFF:
        return double, True, int(quantity)
    return None


def take_jar_choice(session, character_id):
    choice = getattr(session, 'devil_jar_choice', None)
    if choice is None:
        return None, None
    session.devil_jar_choice = None
    if (choice.character_id != character_id
            or choice.generation != session.chat_selection_generation):
        return None, None
    if choice.expires_at <= monotonic():
        return None, "jar_choice_expired"
    if session.in_dungeon_run:
        return None, "jar_choice_left_town"
    return choice, None


def handle_jar_chat(server, session, account_id, character_id, argument):
    from game.native_chat import system_notice

    def respond(note):
        return [server._codec_response(1, 0x0011, b'\x01'), system_notice(server, note)], (
            'Devil Contract jar choice'
        )

    words = argument.lower().split()
    if words == [b'cancel']:
        session.devil_jar_choice = None
        return respond('已取消下一次魔王契约开罐。')
    replaces_choice = bool(words and words[0] in (b'double', b'fast'))
    replaced = replaces_choice and getattr(session, 'devil_jar_choice', None) is not None
    if replaces_choice:
        session.devil_jar_choice = None
    previous = '已取消上次选择。' if replaced else ''
    selection = _parse(words)
    if selection is None:
        return respond(previous + '魔王开罐：!contract double 双倍；!contract fast 数量或 all 高效；'
                       '高效指令末尾可加 double；!contract cancel 取消。')
    if not session.enter_seria_settled or session.in_dungeon_run:
        return respond(previous + '请在城镇选择魔王契约开罐模式。')

    double, fast, count = selection
    repo = server._repo()
    now = int(time())
    if fast and not devil_contract.account_service_active(repo, account_id, devil_contract.FAST_JAR, now):
        return respond(previous + '高效开罐契约尚未开通或已到期。')
    if double and not devil_contract.account_service_active(repo, account_id, devil_contract.DOUBLE_JAR, now):
        return respond(previous + '双倍袖珍罐契约尚未开通或已到期。')
    session.devil_jar_choice = JarChoice(
        character_id, session.chat_selection_generation, monotonic() + 120,
        double=double, fast=fast, count=count,
    )
    mode = '高效双倍' if double and fast else '高效' if fast else '双倍'
    quantity = (f'最多 {count} 个' if count is not None else '当前整叠') if fast else '1 个'
    return respond(f'已选择{mode}开启 {quantity}。请在两分钟内右键对应袖珍罐。')
