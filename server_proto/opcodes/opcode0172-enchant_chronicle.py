"""Dispatch native Chronicle essence application from settled town."""

from functools import lru_cache
import os
from pathlib import Path
from struct import Struct

from config import PVF_PATH
from game.character.adventure_group_features import build_main_inventory_refresh_packet
from game.character.chronicle_first_apply import (
    ChronicleApplyRequest,
    ChronicleRejected,
    VerifiedChronicleCatalog,
    apply_chronicle_first,
)
from game.character.chronicle_projection import read_chronicle_options
from game.character.chronicle_wire import build_0172_result
from game.native_chat import system_notice
from game.player_assist import _town_target
from pvf.pvf_runtime import source_sha256


_OPCODE = 0x0172
_BACKPACK = 0
_REQUEST = Struct("<HIBHIB")
_FAILURE_NOTICES = {
    "chronicle_disabled": "当前频道未开放异界气息施加。",
    "town_required": "请回到城镇并完成角色加载后再施加异界气息。",
    "backpack_required": "请从主背包选择气息和装备，并确认是两个不同槽位。",
    "unsupported_target_equipment": "这件装备没有可核对的异界气息配方，或不属于支持的装备部位。",
    "unsupported_essence_option": "所选气息和技能组合尚待验证。",
    "unsupported_recipe": "这件装备、气息和技能的组合尚待验证。",
    "ambiguous_chronicle_recipe": "这个气息选项在当前装备上存在重复配方，本次未消耗气息。",
    "duplicate_chronicle_option": "这件装备已有相同气息和技能。",
    "chronicle_option_limit": "这件装备已有两条气息，已达到上限。",
    "unverified_stage_probability": "所选气息在当前施加阶段的成功率尚待验证。",
    "target_option_incompatible": "装备已有的气息资料与当前职业、转职或部位不匹配。",
    "target_extra_invalid": "这件装备的气息资料无法核对。",
    "target_already_has_chronicle_state": "这件装备已有气息记录，本次施加未通过校验。",
    "target_slot_unavailable": "所选装备的背包位置或状态已变化，请重新选择。",
    "essence_slot_unavailable": "请确认所选背包槽还有可使用的异界气息。",
}


@lru_cache(maxsize=1)
def _verified_catalog(path: Path, source_digest: str) -> VerifiedChronicleCatalog:
    return VerifiedChronicleCatalog(path, source_digest)


def _active_catalog() -> VerifiedChronicleCatalog:
    path = Path(PVF_PATH).resolve()
    return _verified_catalog(path, source_sha256(path))


def _refuse(server, reason: str, code: int = 0x13):
    packets = [server._codec_response(1, _OPCODE, bytes((0, code)))]
    notice = _FAILURE_NOTICES.get(reason)
    if notice:
        packets.append(system_notice(server, notice))
    return packets, f"C1/0172 reject={reason}"


def handle(server, body: bytes, *, session):
    if os.environ.get("USDOF_CHRONICLE_REFINE") == "0":
        return _refuse(server, "chronicle_disabled")
    if len(body) != _REQUEST.size:
        return _refuse(server, "request_size")
    if session is None or not _town_target(session):
        return _refuse(server, "town_required")

    account = int(session.account_id or 0)
    cid = int(session.selected_character_id or 0)
    if account <= 0 or cid <= 0 or account != int(server.account_id or 0):
        return _refuse(server, "character_owner")

    essence_slot, essence_template, target_list, target_slot, target_template, option_no = _REQUEST.unpack(body)
    if target_list != _BACKPACK or min(essence_slot, target_slot) < 3 or essence_slot == target_slot:
        return _refuse(server, "backpack_required")

    try:
        catalog = _active_catalog()
        repo = server._repo()
        # Build both outgoing packets before the outer commit so a snapshot
        # or encode error rolls back the inner inventory change as well.
        with repo.inventory_transaction_scope():
            if repo.get_account_id_for_character(cid) != account:
                return _refuse(server, "character_owner")
            essence = repo.get_inventory_item_at(cid, list_type=_BACKPACK, slot_index=essence_slot)
            target = repo.get_inventory_item_at(cid, list_type=_BACKPACK, slot_index=target_slot)
            if essence is None or essence.get("item_template_id") != essence_template:
                raise ChronicleRejected("essence_slot_unavailable")
            if target is None or target.get("item_template_id") != target_template:
                raise ChronicleRejected("target_slot_unavailable")
            result = apply_chronicle_first(
                repo, catalog,
                ChronicleApplyRequest(
                    account_id=account, character_id=cid, essence_slot=essence_slot,
                    essence_uid=essence["item_uid"], essence_template=essence_template,
                    target_list=target_list, target_slot=target_slot, target_uid=target["item_uid"],
                    target_template=target_template, option_no=option_no,
                ),
            )
            refresh, _ = build_main_inventory_refresh_packet(server, repo, cid)
            ack = server._codec_response(
                1, _OPCODE, build_0172_result(
                    essence_slot=essence_slot, essence_remaining=result.essence_remaining,
                    target_container=target_list, target_slot=result.target_slot, succeeded=True,
                ),
            )
    except ChronicleRejected as exc:
        reason = str(exc)
        code = {"essence_slot_unavailable": 4, "target_needs_repair": 7}.get(reason, 0x13)
        return _refuse(server, reason, code)
    except Exception as exc:
        return _refuse(server, f"operation_error_{type(exc).__name__}")
    count = len(read_chronicle_options(result.target_extra_json))
    return [refresh, ack], f"C1/0172 application=committed options={count} reply=000D,0172"
