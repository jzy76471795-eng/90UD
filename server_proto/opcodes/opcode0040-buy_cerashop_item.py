# -*- coding: utf-8 -*-
"""C1/0040 Cera-shop purchase with PVF catalog and atomic inventory grant."""
from __future__ import annotations

from functools import partial
from game.shop.purchase_limits import execute_purchase,notice
from game.chain_loader import load_chain

build_item_list_clear_slot_000e = load_chain("helper-dungeon_payloads.py").build_item_list_clear_slot_000e

import struct
import sqlite3
import time

from dataclasses import dataclass
from typing import Any

from game.character.inventory_item_view import InventoryItemView
from game.character.character_db import InventoryGrantSpec
from game.character.seria_luck_index import resolve_seria_purchase_bonus
from game.character.avatar_closet import expansion_unlocked_set_count
from game.character.item_metadata import resolve_item_metadata
from game.character.revive_coin import is_revive_coin_grant_item_id
from game.character.payloads import (
    build_avatar_closet_set_noti,
    build_avatar_item_list_mode0,
    build_guild_medal_item_list_mode0,
    build_item_list_mode0,
    build_item_list_update_000e,
    build_pet_item_list_mode0,
)
from game.cera_notifications import CERA_BALANCE_OPCODE, build_cera_balance
from game.quest.adventure_season1 import ADVANCED_SHOP_IDS
from game.shop.cerashop_index import (
    CerashopProduct,
    MILEAGE_RARE_VOUCHER,
    get_mileage_shop_index,
    resolve_account_purchase_limit,
    resolve_cerashop_product,
    resolve_cerashop_bonus_items,
    resolve_purchase_expire_time,
)
from game.shop.cera_booster_wrapper import (
    build_cera_booster_wrapper_grant,
    resolve_deterministic_cera_booster_wrapper,
)
from game.shop.cube_contract import (
    CUBE_CONTRACT_STATE_OPCODE,
    resolve_cube_contract_state,
)
from game.shop.mileage import (
    MILEAGE_AWARD_OPCODE,
    MILEAGE_BALANCE_OPCODE,
    build_mileage_award,
    build_mileage_balance,
)
from game.shop.name_decoration import (
    NAME_DECORATION_ITEM_IDS,
    NAME_DECORATION_OFFERS,
    match_name_decoration_offer,
    purchase_name_decoration,
)
from game.shop.premium_contract_index import PREMIUM_TYPE_CUBE, resolve_premium_contract
from game.shop.avatar_exchange_ticket import ticket_only_catalog,purchase_with_avatar_ticket
from game.shop.daily_gift_policy import daily_gift_level_range, settle_daily_gift
from game.native_chat import system_notice
from game.shop.fate_purchase_gate import GATES as FATE_PURCHASE_GATES, settle_fate_purchase
from game.shop import cargo_shop, devil_contract
from game.shop.festival_purchase import active_festival_offer, settle_festival_purchase
from game.shop.new_year_gift import NEW_YEAR_PACKAGE_ITEM_IDS, new_year_gift_quota, settle_new_year_gift
from game.character.class_change_books import resolve_class_change_book_id, settle_class_change_book
from game.character.buff_skill_levels import avatar_select_ability_ids

_new_year_activation_packets = load_chain(
    "helper-system_reward_activation.py"
).build_system_reward_activation_packets

# These catalog templates have explicit item-level checkout options.
DIRECT_AVATAR_OPTION_ITEMS = frozenset((*range(501500241, 501500245), *range(501510241, 501510245),
                                        *range(513500164, 513500168)))
DIRECT_AVATAR_OPTION_ITEMS |= frozenset((
    41872, 41873, 41874, 41875, 43076, 43077, 43078, 43079,
    43832, 43833, 43834, 43835, 44262, 44263, 44264, 44265,
    45432, 45433, 45434, 45435, 51542, 51543, 51544, 51545,
    57017, 57018, 57019, 57020,
))

DIRECT_AVATAR_OPTION_ITEMS |= frozenset((
    42201, 42202, 42203, 42204, 42205, 42206, 42207, 42208, 42209, 42211,
    42212, 42213, 42214, 42215, 42216, 42217, 42218, 42221, 42222, 42223,
    42224, 42228, 42229, 42230, 42231, 42232, 42233, 42234, 42235, 42236,
    42237, 42238, 42239, 42240, 42241, 42242, 42243, 42244, 42245, 46201,
    46202, 46203, 46204, 46205, 46206, 46207, 46208, 46209, 46210, 46211,
    46212, 46213, 46214, 46215, 46216, 46217, 46220, 46221, 46222, 46223,
    46227, 46228, 46229, 46230, 46231, 46232, 46233, 46234, 46235, 46236,
    46237, 46238, 46239, 46240, 46241, 46242, 46243, 46244, 50201, 50202,
    50203, 50204, 50205, 50206, 50210, 50211, 50212, 50213, 50214, 50215,
    50216, 50217, 50220, 50221, 50222, 50223, 50227, 50228, 50229, 50230,
    50231, 50232, 50233, 50234, 50235, 50236, 50243, 50244, 54201, 54202,
    54203, 54204, 54205, 54206, 54207, 54208, 54209, 54210, 54211, 54212,
    54213, 54214, 54215, 54216, 54217, 54220, 54221, 54222, 54223, 54227,
    54228, 54229, 54230, 54231, 54232, 54233, 54234, 54235, 54236, 54237,
    54238, 54239, 54240, 54241, 54242, 54243, 58201, 58202, 58203, 58204,
    58205, 58206, 58207, 58208, 58212, 58213, 58214, 58215, 58216, 58217,
    58220, 58221, 58222, 58223, 58227, 58228, 58229, 58230, 58231, 58232,
    58233, 58234, 58235, 58236, 58237, 58238, 58239, 58240, 58241, 58242,
    58243, 58244, 58245, 58246, 58247, 1680001, 1680002, 1680003, 1680004, 1680005,
    1680006, 1680007, 1680008, 1680009, 1680010, 1680011, 1680012, 1680013, 1680014, 1680015,
    1680025, 1680026, 1680027, 1680028, 1680029, 1680030, 1680031, 1680032, 1680033, 1680034,
    1680035, 1680036, 1680037, 1680038, 1680039, 1680040, 1680041, 1800001, 1800002, 1800003,
    1800004, 1800005, 1800006, 1800007, 1800008, 1800009, 1800010, 1800011, 1800015, 1800016,
    1800017, 1800018, 1800019, 1800020, 1800021, 1800022, 1800023, 1800024, 1800025, 1800026,
    1800027, 1800028, 1800029, 1800030, 1800031, 2040001, 2040002, 2040003, 2040004, 2040005,
    2040006, 2040007, 2040008, 2040009, 2040010, 2040011, 2040012, 2040013, 2040014, 2040015,
    2040016, 2040017, 2160002, 2160006, 2160007, 2160008, 2160009, 2160016, 2160017, 2160018,
    101580179, 101580180, 101580183, 101580184, 101580185, 101580186, 101580187, 101580188, 101580197, 101580200,
    101580201, 101580204, 101580205, 101580206, 101580218, 101580434, 101580435, 101580436, 101580437, 101580449,
    101580450, 101580451, 101580452, 101580453, 101580454, 101580467, 101580468, 101580469, 101580470, 101580479,
    101580480, 101580483, 101580484, 101580494, 101580495, 101580496, 101580502, 101580503, 101580504, 101580511,
    101580514, 101580523, 101580524, 101580527, 101580531, 101580823, 101580825, 101580826, 101580827, 101580829,
    101580830, 101580831, 101580848, 101580849, 101580856, 102580173, 102580176, 102580177, 102580178, 102580179,
    102580180, 102580181, 102580190, 102580195, 102580197, 102580198, 102580199, 102580215, 102580408, 102580409,
    102580410, 102580411, 102580423, 102580424, 102580425, 102580426, 102580430, 102580431, 102580440, 102580441,
    102580444, 102580445, 102580452, 102580453, 102580454, 102580455, 102580465, 102580466, 102580467, 102580473,
    102580474, 102580475, 102580490, 102580491, 102580496, 102580500, 102580787, 102580810, 102580811, 102580816,
    103580164, 103580165, 103580168, 103580169, 103580170, 103580172, 103580180, 103580182, 103580187, 103580188,
    103580189, 103580190, 103580204, 103580398, 103580399, 103580400, 103580401, 103580413, 103580414, 103580415,
    103580416, 103580431, 103580432, 103580435, 103580436, 103580443, 103580444, 103580445, 103580446, 103580458,
    103580459, 103580460, 103580466, 103580467, 103580468, 103580481, 103580482, 103580780, 103580803, 103580804,
    103580809, 103581550, 103581551, 103581555, 104580082, 104580181, 104580182, 104580186, 104580187, 104580188,
    104580189, 104580190, 104580199, 104580201, 104580206, 104580207, 104580418, 104580419, 104580420, 104580421,
    104580433, 104580434, 104580435, 104580436, 104580437, 104580438, 104580450, 104580451, 104580452, 104580453,
    104580462, 104580463, 104580464, 104580465, 104580477, 104580478, 104580479, 104580485, 104580486, 104580487,
    104580504, 104580505, 104580827, 104580828, 104581187, 104581188, 104581189, 104581190, 104581193, 104581627,
    104581630, 105580108, 105580179, 105580182, 105580183, 105580184, 105580185, 105580187, 105580195, 105580202,
    105580203, 105580204, 105580217, 105580414, 105580415, 105580429, 105580430, 105580431, 105580432, 105580433,
    105580434, 105580446, 105580447, 105580448, 105580449, 105580458, 105580459, 105580462, 105580463, 105580471,
    105580472, 105580473, 105580479, 105580480, 105580481, 105580496, 105580497, 105580502, 105580506, 105580793,
    105580816, 105580817, 105580822, 105581567, 105581568, 106580107, 106580176, 106580177, 106580179, 106580181,
    106580182, 106580192, 106580199, 106580200, 106580213, 106580215, 106580421, 106580422, 106580423, 106580424,
    106580438, 106580439, 106580455, 106580456, 106580457, 106580458, 106580467, 106580468, 106580469, 106580470,
    106580480, 106580481, 106580482, 106580488, 106580489, 106580490, 106580503, 106580504, 106580800, 106580823,
    106580824, 106580826, 106580829, 106581623, 106581624, 106581625, 107580029, 107580162, 107580163, 107580167,
    107580168, 107580169, 107580170, 107580171, 107580172, 107580179, 107580181, 107580186, 107580187, 107580188,
    107580206, 107580375, 107580376, 107580377, 107580378, 107580402, 107580403, 107580406, 107580407, 107580419,
    107580420, 107580421, 107580422, 107580431, 107580432, 107580437, 107580438, 107580446, 107580447, 107580448,
    107580454, 107580455, 107580456, 107580461, 107580464, 107580469, 107580470, 107580638, 107580661, 107580662,
    107580663, 107580667, 107581445, 107581446, 108580172, 108580173, 108580178, 108580179, 108580180, 108580181,
    108580182, 108580183, 108580192, 108580196, 108580200, 108580201, 108580202, 108580203, 108580217, 108580408,
    108580409, 108580410, 108580411, 108580423, 108580424, 108580425, 108580426, 108580430, 108580431, 108580440,
    108580441, 108580442, 108580443, 108580452, 108580453, 108580454, 108580455, 108580465, 108580466, 108580467,
    108580473, 108580474, 108580475, 108580488, 108580489, 108580785, 108580808, 108580809, 108580814, 108581540,
    108581541, 108581543, 109580085, 109580169, 109580170, 109580173, 109580174, 109580175, 109580176, 109580177,
    109580178, 109580186, 109580193, 109580194, 109580208, 109580209, 109580380, 109580381, 109580382, 109580383,
    109580407, 109580408, 109580409, 109580410, 109580424, 109580425, 109580426, 109580427, 109580436, 109580437,
    109580440, 109580441, 109580449, 109580450, 109580451, 109580457, 109580458, 109580459, 109580476, 109580477,
    109580776, 109580799, 109580800, 109580805, 109581532, 109581534, 109581535, 112580012, 112580013, 112580029,
    112580030, 112580134, 112580135, 112580138, 112580140, 112580143, 112580148, 112580149, 112580301, 112580302,
    112580303, 112580304, 112580333, 112580334, 112580345, 112580346, 112580349, 112580350, 112580358, 112580359,
    112580360, 112580366, 112580367, 112580368, 112580383, 112580384, 112580651, 112580655, 112580672, 112581485,
    112581486, 113580073, 113580074, 113580075, 113580076, 113580077, 113580078, 113580079, 113580083, 113580089,
    113580091, 113580093, 113580095, 113580097, 113580100, 113580101, 113580104, 113580109, 113580110, 113580111,
    113580117, 113580118, 113580119, 113580132, 113580133, 113580265, 113580288, 113580289, 113580290, 113580291,
    113580292, 113580293, 113580294, 113580295, 113580296, 113580297, 113580298, 113580299, 113580300, 113580301,
    113580302, 113580303, 113580304, 113580305, 113580306, 113580307, 113580308, 113580309, 113580310, 113580311,
    113580312, 113580313, 113580314, 113580315, 113580316, 113580317, 113580318, 113580319, 113580324, 114580090,
    114580100, 114580101, 114580102, 114580105, 114580106, 114580123, 114580124, 114580125, 114580126, 114580127,
    114580128, 114580129, 114580130, 114580131, 114580132, 114580133, 114580134, 114580135, 114580136, 114580137,
    114580138, 114580139, 114580140, 114580141, 114580142, 114580143, 114580144, 114580145, 114580146, 114580147,
    114580148, 114580149, 114580150, 114580151, 114580152, 114580153, 114580154, 114580155, 114580156, 114580157,
    114580158, 114580163, 401580008, 401580009, 401580010, 401580019, 401580020, 401580022, 401580023, 401580024,
    401580025, 401580026, 401580027, 401580028, 401580029, 401580030, 401580035, 401580037, 401580042, 401580043,
    401580055, 401580059, 401580060, 401580062, 401580063, 401580064, 401580065, 401580085, 401580087, 401580088,
    401580089, 401580093, 401580098, 401580099, 401580100, 401580102, 401580113, 401580120, 401580122, 401580124,
    401580130, 401580136, 401580138, 401580139, 401580145, 401580148, 401580151, 401580161, 401580164, 401580166,
    401580173, 401580175, 401580176, 401580179, 401580187, 401580189, 401580190, 401580205, 401580206, 401580209,
    401580210, 401580215, 401580218, 401580229, 401580232, 401580233, 401580234, 401580241, 401580244, 401580245,
    401580246, 401580247, 401580248, 401580249, 401580250, 401580251, 401580257, 401580259, 401580260, 401580262,
    401580264, 401580265, 401580280, 401580281, 401580282, 401580283, 401580284, 401580292, 401580293, 401580294,
    401580295, 401580296, 401580299, 401580300, 401580301, 401580304, 401580314, 402580011, 402580017, 402580021,
    402580022, 402580023, 402580024, 402580025, 402580026, 402580027, 402580029, 402580032, 402580036, 402580041,
    402580042, 402580047, 402580052, 402580054, 402580055, 402580058, 402580060, 402580061, 402580062, 402580063,
    402580077, 402580086, 402580089, 402580111, 402580117, 402580122, 402580166, 402580182, 402580183, 402580186,
    402580188, 402580193, 402580208, 402580209, 402580213, 402580215, 402580218, 402580219, 402580230, 402580231,
    402580235, 402580236, 402580252, 402580253, 402580254, 402580255, 402580273, 402580274, 402580275, 402580277,
    402580279, 402580296, 402580297, 402580298, 403580003, 403580010, 403580012, 403580014, 403580018, 403580019,
    403580020, 403580021, 403580024, 403580025, 403580027, 403580028, 403580029, 403580033, 403580034, 403580035,
    403580038, 403580040, 403580041, 403580050, 403580053, 403580054, 403580056, 403580057, 403580068, 403580069,
    403580070, 403580084, 403580092, 403580093, 403580127, 403580133, 403580139, 403580142, 403580147, 403580162,
    403580186, 403580187, 403580190, 403580196, 403580198, 403580210, 403580212, 403580213, 403580214, 403580216,
    403580218, 403580221, 403580231, 403580232, 403580234, 403580236, 403580237, 403580239, 403580240, 403580253,
    403580254, 403580255, 403580256, 403580266, 403580272, 403580276, 404580009, 404580010, 404580016, 404580018,
    404580019, 404580020, 404580021, 404580022, 404580023, 404580024, 404580025, 404580026, 404580027, 404580030,
    404580033, 404580035, 404580038, 404580039, 404580041, 404580048, 404580049, 404580053, 404580055, 404580057,
    404580075, 404580084, 404580085, 404580095, 404580120, 404580135, 404580155, 404580196, 404580197, 404580200,
    404580209, 404580211, 404580212, 404580213, 404580218, 404580219, 404580220, 404580221, 404580226, 404580232,
    404580233, 404580234, 404580237, 404580238, 404580241, 404580247, 404580254, 404580255, 404580256, 404580257,
    404580260, 404580270, 404580275, 404580277, 404580278, 405580009, 405580013, 405580017, 405580018, 405580020,
    405580022, 405580023, 405580026, 405580027, 405580031, 405580032, 405580037, 405580038, 405580048, 405580049,
    405580051, 405580053, 405580058, 405580059, 405580060, 405580061, 405580077, 405580116, 405580130, 405580136,
    405580144, 405580163, 405580164, 405580182, 405580183, 405580186, 405580189, 405580191, 405580192, 405580205,
    405580207, 405580208, 405580212, 405580213, 405580226, 405580227, 405580231, 405580232, 405580248, 405580249,
    405580250, 405580251, 405580268, 405580271, 405580277, 406580008, 406580009, 406580019, 406580021, 406580022,
    406580023, 406580025, 406580027, 406580029, 406580031, 406580033, 406580038, 406580039, 406580051, 406580053,
    406580056, 406580057, 406580058, 406580059, 406580082, 406580086, 406580124, 406580125, 406580128, 406580170,
    406580171, 406580191, 406580192, 406580195, 406580196, 406580202, 406580214, 406580216, 406580217, 406580226,
    406580237, 406580239, 406580242, 406580244, 406580246, 406580257, 406580259, 406580260, 406580261, 406580262,
    406580273, 406580278, 406580279, 406580282, 406580301, 407580010, 407580013, 407580022, 407580023, 407580024,
    407580025, 407580026, 407580027, 407580028, 407580029, 407580030, 407580032, 407580036, 407580037, 407580042,
    407580043, 407580048, 407580052, 407580054, 407580055, 407580056, 407580057, 407580069, 407580070, 407580071,
    407580072, 407580079, 407580085, 407580086, 407580099, 407580121, 407580123, 407580127, 407580133, 407580157,
    407580183, 407580195, 407580196, 407580199, 407580205, 407580209, 407580218, 407580220, 407580221, 407580222,
    407580224, 407580242, 407580243, 407580247, 407580248, 407580251, 407580257, 407580265, 407580267, 407580287,
    408580012, 408580022, 408580023, 408580024, 408580025, 408580026, 408580027, 408580028, 408580029, 408580030,
    408580031, 408580032, 408580033, 408580037, 408580039, 408580042, 408580043, 408580045, 408580052, 408580053,
    408580054, 408580058, 408580059, 408580060, 408580063, 408580064, 408580065, 408580066, 408580081, 408580122,
    408580123, 408580125, 408580128, 408580143, 408580157, 408580159, 408580173, 408580188, 408580190, 408580192,
    408580193, 408580201, 408580206, 408580209, 408580210, 408580212, 408580219, 408580224, 408580230, 408580232,
    408580233, 408580235, 408580238, 408580245, 408580252, 408580253, 408580254, 408580255, 408580272, 408580274,
    408580275, 409580009, 409580018, 409580020, 409580021, 409580022, 409580023, 409580024, 409580025, 409580026,
    409580027, 409580032, 409580033, 409580036, 409580038, 409580039, 409580048, 409580049, 409580050, 409580051,
    409580052, 409580064, 409580065, 409580066, 409580077, 409580087, 409580090, 409580091, 409580101, 409580114,
    409580117, 409580120, 409580132, 409580161, 409580162, 409580180, 409580181, 409580184, 409580190, 409580192,
    409580204, 409580206, 409580207, 409580208, 409580211, 409580226, 409580227, 409580231, 409580232, 409580248,
    409580249, 409580250, 409580251, 409580267, 409580268, 409580271, 409580289, 412580000, 412580001, 412580002,
    412580020, 412580021, 412580022, 412580023, 412580024, 412580025, 412580026, 412580027, 412580029, 412580035,
    412580040, 412580041, 412580055, 412580057, 412580089, 412580091, 412580098, 412580120, 412580172, 412580173,
    412580194, 412580197, 412580205, 412580217, 412580220, 412580221, 412580222, 412580226, 412580232, 412580243,
    412580244, 412580248, 412580249, 412580265, 412580267, 412580286, 412580290, 412580308, 413580007, 413580008,
    413580013, 413580014, 413580015, 413580016, 413580017, 413580018, 413580019, 413580020, 413580025, 413580027,
    413580048, 413580049, 413580054, 413580061, 413580062, 413580063, 413580064, 413580074, 413580075, 413580076,
    413580084, 413580085, 413580086, 413580088, 413580089, 413580090, 413580091, 413580093, 413580094, 413580099,
    413580104, 413580105, 413580110, 413580114, 413580117, 413580118, 413580130, 413580131, 413580132, 413580133,
    413580143, 413580144, 413580157, 413580162, 413580181, 413580182, 413580184, 413580230, 413580231, 413580249,
    413580250, 413580253, 413580255, 413580257, 413580261, 413580273, 413580274, 413580275, 413580276, 413580277,
    413580285, 413580295, 413580296, 413580301, 413580304, 413580317, 413580318, 413580319, 413580320, 413580337,
    413580338, 413580341, 414580033, 414580034, 414580035, 414580045, 414580046, 414580047, 414580050, 414580069,
    414580072, 414580073, 414580074, 414580075, 414580076, 414580077, 414580078, 414580080, 414580081, 414580085,
    414580086, 414580089, 414580091, 414580092, 414580093, 414580105, 414580106, 414580107, 414580108, 414580120,
    414580121, 414580122, 414580123, 414580126, 414580127, 414580130, 414580142, 414580143, 414580144, 414580145,
    414580147, 414580150, 414580170, 414580171, 414580172, 414580173, 414580179, 414580202, 414580203, 414580239,
    414580241, 414580250, 414580254, 414580263, 414580264, 414580265, 414580266, 414580272, 414580284, 414580285,
    414580299, 414580327, 414580328, 414580329, 415580114, 415580116, 415580119, 415580141, 415580255, 415580260,
    415580293, 415580306, 601583910, 601583911, 601583912, 601583913, 601583914, 601583915, 601583916, 602583910,
    602583911, 602583912, 602583913, 602583914, 602583915, 700001349, 700001350, 700001351, 700001352, 700001353,
    700001354, 700001358, 700002291, 700002292, 700002293, 700002294, 700002295, 700002296, 700002299, 700003236,
    700003237, 700003238, 700003239, 700003240, 700003241, 700003244, 700003249, 700004183, 700004184, 700004185,
    700004186, 700004187, 700004188, 700004191, 700004910, 700004911, 700004912, 700004913, 700004917, 700005593,
    700005594, 700005611, 700006205, 700006215, 700006216, 700006532, 700007956, 700007957, 700007958, 700008286,
    700008616, 700008617, 700008934, 700009157, 700009158, 700009159, 700009419, 700009420, 700009716, 700009717,
    700010015, 700010016, 700010017, 700010283, 700010284, 700016107, 700016110, 700016112, 700016113, 700016115,
    700016116, 700016125, 700016126, 700016130, 700016131, 700016144, 700016145, 700016146, 700019226, 700019227,
    700019228, 700019229, 700019230, 700019231, 700019232, 700019237, 700019244, 700019245, 700019249, 700019250,
    700019260, 700019262, 700019263, 700019264, 700022208, 700022209, 700022210, 700022211, 700022213, 700022214,
    700022216, 700022223, 700022226, 700022227, 700022232, 700022244, 700022245, 700022246, 700025228, 700025229,
    700025232, 700025233, 700025234, 700025244, 700025246, 700025247, 700025248, 700025251, 700025252, 700025253,
    700025265, 700025266, 700025267, 700028207, 700028208, 700028211, 700028212, 700028225, 700028226, 700028227,
    700028230, 700028239, 700028242, 700028243, 700028244, 700031223, 700031224, 700031225, 700031226, 700031228,
    700031231, 700031241, 700031242, 700031246, 700031248, 700031258, 700031259, 700031260, 700034133, 700034134,
    700034136, 700034138, 700034139, 700034141, 700034144, 700034147, 700034149, 700034151, 700034152, 700034156,
    700034157, 700034169, 700034170, 700034171, 700037135, 700037136, 700037137, 700037140, 700037141, 700037146,
    700037147, 700037148, 700037153, 700037154, 700037158, 700037159, 700037160, 700037165, 700037174, 700037175,
    700037176, 700040149, 700040150, 700040152, 700040154, 700040156, 700040167, 700040168, 700040172, 700040174,
    700040184, 700040186, 700040187, 700040188, 700043171, 700043172, 700043174, 700043175, 700043176, 700043178,
    700043180, 700043192, 700043193, 700043199, 700043208, 700043209, 700043210, 700047326, 700047327, 700047328,
    700047329, 700047330, 700047332, 700047339, 700047340, 700047348, 700047349, 700047350, 700047905, 700047908,
    700047914, 700047915, 2022516701, 2022516702, 2022516703, 2022516704, 2022516705, 2022516707, 2022516710, 2022516711,
    2022516712, 2022516714, 2022516716, 2022516717, 2022516721, 2022516722, 2022516723, 2022516726, 2022516727, 2022516731,
    2022516732, 2022516733, 2022516737, 2022516738, 2022516739, 2023101421, 2023101422, 2023101423, 2023101424, 2023101425,
    2023101426, 2023103317, 2023103318, 2090304618,
))


@dataclass(frozen=True)
class CerashopPurchaseEntry:
    selection0: int
    selection1: int
    commodity_id: int
    trailing0: int
    trailing1: int


@dataclass(frozen=True)
class CerashopPurchaseRequest:
    unknown0: int
    unknown1: int
    fixed_one: int
    selection0: int
    selection1: int
    commodity_id: int
    trailing0: int
    trailing1: int
    entries: tuple[CerashopPurchaseEntry, ...] = ()
    ticket_slot: int | None = None
    ticket_kind: int = 0


def parse_cerashop_purchase_request(body: bytes) -> CerashopPurchaseRequest | None:
    """Parse the Stage3 C1/0040 checkout body.

    Native Stage3 has two observed writers:
      * single-product writer: mode 00 01 + one 8-byte product row
      * cart writer:          mode 00 NN + NN 8-byte product rows

    Mode 0 uses the Cera/gold catalog. Mode 1 uses the mileage catalog,
    including when a commodity ID is also present in the Cera catalog.

    Each product row is:
      u8 selection0, u8 selection1, u32 commodity_id, u16 trailing_zero

    The third byte is still not a grant multiplier; it is the number of
    product rows in the cart.  Each row buys one shop commodity, whose item
    quantity and price come from cerashop.etc.
    """
    raw = bytes(body or b"")
    if len(raw) < 11:
        return None
    # Preserve the native non-gift body. The paired extension appends the
    # strictly bounded AVT1 inventory-voucher footer to one avatar purchase.
    if raw[0] not in (0, 1, 2) or raw[1] != 0:
        return None
    offset=2
    ticket_slot=None;ticket_kind=0
    count = int(raw[offset]);offset+=1
    if count <= 0:
        return None
    expected_len = offset + count * 8
    if len(raw) != expected_len:
        footer=raw[expected_len:]
        if raw[0]==1 or count!=1 or len(footer)!=7 or footer[:4]!=b'AVT1':return None
        ticket_slot,ticket_kind=struct.unpack_from('<HB',footer,4)
        if ticket_kind not in (1,2,3):return None
    entries: list[CerashopPurchaseEntry] = []
    for index in range(count):
        row_offset=offset+index*8
        commodity_id = struct.unpack_from("<I", raw, row_offset + 2)[0]
        trailing0 = int(raw[row_offset + 6])
        trailing1 = int(raw[row_offset + 7])
        if commodity_id <= 0 or trailing0 != 0 or trailing1 != 0:
            return None
        entries.append(
            CerashopPurchaseEntry(
                selection0=int(raw[row_offset]),
                selection1=int(raw[row_offset + 1]),
                commodity_id=int(commodity_id),
                trailing0=trailing0,
                trailing1=trailing1,
            )
        )
    first = entries[0]
    return CerashopPurchaseRequest(
        unknown0=int(raw[0]),
        unknown1=int(raw[1]),
        fixed_one=count,
        selection0=first.selection0,
        selection1=first.selection1,
        commodity_id=first.commodity_id,
        trailing0=first.trailing0,
        trailing1=first.trailing1,
        entries=tuple(entries),
        ticket_slot=ticket_slot,ticket_kind=int(ticket_kind),
    )


def build_cerashop_purchase_success(commodity_id: int) -> bytes:
    """Build the complete Stage3 success branch consumed by the 0040 reader.

    The two state fields at +10/+14 intentionally remain equal so the client
    runs its normal shop-close refresh.  That branch always consumes two more
    u32 values after the extension list; -1 is the native "no extra item"
    sentinel and the following value is still read before the sentinel check.
    """
    return struct.pack(
        "<BBiIIIIHiI",
        1,
        0,
        -1,
        int(commodity_id) & 0xFFFFFFFF,
        0,
        0,
        0,
        0,
        -1,
        0,
    )


def build_cerashop_purchase_failure(error_code: int = 4) -> bytes:
    """Stage3 failure branch: u8 field plus five complete i32 fields."""
    return struct.pack(
        "<BBBiiiii",
        0,
        int(error_code) & 0xFF,
        0,
        -1,
        -1,
        0,
        0,
        0,
    )


def build_premium_activation_notice(
    premium_type: int,
    remaining_seconds: int,
) -> bytes:
    """Stage3 S0/0042 subop 2: type plus signed 64-bit remaining seconds."""
    ptype = int(premium_type)
    remaining = int(remaining_seconds)
    if ptype <= 0 or ptype > 0xFF:
        raise ValueError("invalid premium_type=%d" % ptype)
    if remaining <= 0 or remaining > 0x7FFFFFFFFFFFFFFF:
        raise ValueError("invalid premium remaining=%d" % remaining)
    return struct.pack("<HBq", 2, ptype, remaining)


def _selected_character_id(session: Any) -> int | None:
    if session is None:
        return None
    for attr in ("selected_character_id", "character_id", "cid"):
        value = getattr(session, attr, None)
        try:
            cid = int(value)
        except (TypeError, ValueError):
            continue
        if cid > 0:
            return cid
    return None


class BuyCerashopItem0040Service:
    def __init__(self, server: Any) -> None:
        self.server = server

    def _emit(self, flag: int, opcode: int, body: bytes) -> bytes:
        return self.server._codec_response(flag, opcode, body)

    def _failure(self, note: str, *, error_code: int = 4) -> tuple[list[bytes], str]:
        packet = self._emit(1, 0x0040, build_cerashop_purchase_failure(error_code))
        return [packet], "C1/0040 CERA_SHOP_BUY FAIL %s" % note

    def handle_buy_cerashop_item_0040(
        self,
        body: bytes,
        *,
        session: Any = None,
    ) -> tuple[list[bytes], str]:
        request = parse_cerashop_purchase_request(body)
        if request is None:
            return self._failure("malformed plain_len=%d" % len(bytes(body or b"")))

        cid = _selected_character_id(session)
        if cid is None:
            return self._failure("selected_character_missing")
        try:
            account_id = int(getattr(self.server, "account_id", 1) or 1)
        except (TypeError, ValueError):
            account_id = 1

        now_unix = int(time.time())
        mileage_shop = request.unknown0 == 1
        mileage_products = get_mileage_shop_index() if mileage_shop else None
        products = tuple(
            mileage_products.get(entry.commodity_id)
            if mileage_products is not None else resolve_cerashop_product(entry.commodity_id)
            for entry in request.entries
        )
        if any(
            entry.commodity_id in ADVANCED_SHOP_IDS
            or (product is not None
                and (product.item_id in ADVANCED_SHOP_IDS or product.display_item_id in ADVANCED_SHOP_IDS))
            for entry, product in zip(request.entries, products)
        ):
            packets, note = self._failure("adventure_certificate_requires_cdk")
            packets.append(system_notice(self.server, "高级探险家资格请使用探险记专用兑换码领取。"))
            return packets, note

        repo = self.server._repo()
        ack_packets: list[bytes] = []
        premium_packets: list[bytes] = []
        closet_packets: list[bytes] = []
        success_notes: list[str] = []
        failure_notes: list[str] = []
        daily_gift_level_failure_count = 0
        purchase_limit_failure_count = 0
        style_refresh = False
        fate_coupon_failure_count = 0
        missing_fate_coupons: set[int] = set()
        daily_gift_level_ranges: set[tuple[int, int]] = set()
        job_restricted_packages: list[str] = []
        list_slots: dict[int, set[int]] = {}
        exhausted_ticket_slots: set[int] = set()
        list_order: list[int] = []
        mileage_delta = 0
        mileage_balance = 0
        cera_balance = None
        name_decoration_changed = False
        festival_mail_sent = False
        cargo_refresh_types: set[int] = set()
        cargo_errors = (ValueError, RuntimeError, sqlite3.Error)
        if getattr(repo, 'mysql_backend', None) is not None:
            from pymysql import MySQLError

            cargo_errors += (MySQLError,)
        for entry, product in zip(request.entries, products):
            if not mileage_shop and entry.commodity_id in cargo_shop.OFFERS:
                try:
                    if (request.unknown0 != 0 or request.ticket_slot is not None or len(request.entries) != 1
                            or getattr(session, "account_id", None) != account_id
                            or getattr(session, "in_dungeon_run", False)):
                        raise ValueError("cargo_invalid_checkout")
                    offer = cargo_shop.match_offer(product, entry.commodity_id)
                    cera_balance, before, mileage_balance = cargo_shop.purchase(repo, account_id, cid, offer, now_unix)
                except cargo_errors as exc:
                    failure_notes.append("cargo_checkout_failed " + str(exc))
                    continue
                mileage_delta += mileage_balance - before
                cargo_refresh_types.add(offer.list_type)
                if offer.gold or offer.material_count:
                    cargo_refresh_types.add(0)
                ack_packets.append(self._emit(1, 0x0040, build_cerashop_purchase_success(entry.commodity_id)))
                success_notes.append(f"cargo commodity={entry.commodity_id} capacity={offer.previous}->{offer.target}")
                continue
            if not mileage_shop and entry.commodity_id in devil_contract.COMMODITIES:
                try:
                    offer = devil_contract.live_catalog().offers.get(entry.commodity_id)
                    if offer is not None:
                        if (request.unknown0 or request.ticket_slot is not None
                                or len(request.entries) != 1
                                or getattr(session, 'account_id', None) != account_id):
                            raise ValueError('devil_contract_invalid_checkout')
                        if (product is None or product.section not in ('item etc', 'item period or contract')
                                or product.item_id != offer.shop_display_item_id or product.cera_price != offer.price
                                or product.quantity != 1 or product.gold_price or product.mileage_price):
                            raise ValueError('devil_contract_quote_mismatch')
                        cera_balance, before, mileage_balance = devil_contract.purchase(
                            repo, account_id, cid, offer, now_unix,
                        )
                        mileage_delta += mileage_balance - before
                except (OSError, *cargo_errors) as exc:
                    failure_notes.append(f'devil_contract_checkout_failed commodity={entry.commodity_id} {exc}')
                    continue
                if offer is not None:
                    ack_packets.append(self._emit(
                        1, 0x0040, build_cerashop_purchase_success(entry.commodity_id),
                    ))
                    success_notes.append(f'devil_contract commodity={entry.commodity_id} services={offer.slots}')
                    continue
            if entry.commodity_id in NAME_DECORATION_OFFERS or (
                product is not None
                and (
                    product.item_id in NAME_DECORATION_ITEM_IDS
                    or product.display_item_id in NAME_DECORATION_ITEM_IDS
                )
            ):
                offer = match_name_decoration_offer(product)
                if (
                    offer is None or request.unknown0 != 0 or request.ticket_slot is not None
                    or getattr(session, "account_id", None) != account_id
                    or getattr(session, "selected_character_id", None) != cid
                ):
                    failure_notes.append("name_decoration_invalid_checkout commodity=%d" % entry.commodity_id)
                    continue
                settlement_errors = (OSError, RuntimeError, sqlite3.Error)
                if getattr(repo, "mysql_backend", None) is not None:
                    from pymysql import MySQLError

                    settlement_errors += (MySQLError,)
                try:
                    if resolve_account_purchase_limit(product) or resolve_cerashop_bonus_items(entry.commodity_id):
                        failure_notes.append("name_decoration_unsupported_shop_rule commodity=%d" % entry.commodity_id)
                        continue
                    purchase = purchase_name_decoration(
                        repo, account_id=account_id, character_id=cid, offer=offer, now_unix=now_unix,
                    )
                except ValueError as exc:
                    failure_notes.append("%s commodity=%d" % (exc, entry.commodity_id))
                    continue
                except settlement_errors as exc:
                    failure_notes.append(
                        "name_decoration_settlement_error=%s commodity=%d"
                        % (type(exc).__name__, entry.commodity_id)
                    )
                    continue
                ack_packets.append(self._emit(
                    1, 0x0040, build_cerashop_purchase_success(entry.commodity_id),
                ))
                cera_balance = purchase.cera_after
                mileage_balance = purchase.mileage_after
                mileage_delta += purchase.mileage_after - purchase.mileage_before
                name_decoration_changed = True
                success_notes.append(
                    "name_decoration commodity=%d item=%d days=%d expires_at=%d cera=%d->%d"
                    % (entry.commodity_id, offer.item_id, offer.days, purchase.state.expires_at,
                       purchase.cera_before, purchase.cera_after)
                )
                continue

            if product is None:
                failure_notes.append("commodity_missing=%d" % entry.commodity_id)
                continue
            metadata = resolve_item_metadata(product.item_id)
            fate_gate = FATE_PURCHASE_GATES.get(metadata.name) if product.section == "package" else None
            if fate_gate is not None and (request.unknown0 != 0 or request.ticket_slot is not None):
                failure_notes.append("fate_purchase_invalid_checkout")
                continue
            required_rule=ticket_only_catalog().get(entry.commodity_id) if not mileage_shop else None
            # A material-priced avatar may never fall through to the cash branch, even
            # if a release mistakenly omits or changes the matching signed PVF rule.
            material = (product.avatar_material_id, product.avatar_material_count)
            if material != (0, 0) and (
                required_rule is None or required_rule != (product.item_id, *material)
                or product.raw_quantity != 4 or product.cera_price or product.gold_price
            ):
                failure_notes.append('avatar_ticket_material_mismatch')
                continue
            if required_rule and required_rule[0]!=product.item_id:
                failure_notes.append('avatar_ticket_catalog_mismatch');continue
            voucher_purchase=request.ticket_slot is not None or required_rule is not None
            if voucher_purchase and mileage_shop:
                failure_notes.append('avatar_ticket_mileage_rejected');continue
            # Checkout validates the PVF source item; opening validates the
            # package reward graph independently after the box is in list0.
            grant_count = int(product.quantity)
            cera_cost = int(product.cera_price)
            gold_cost = int(product.gold_price)
            mileage_cost = int(product.mileage_price)
            new_year_item = NEW_YEAR_PACKAGE_ITEM_IDS.get(product.item_id)
            if new_year_item is not None and (
                voucher_purchase or mileage_shop or cera_cost <= 0 or gold_cost or mileage_cost or grant_count != 1
            ):
                failure_notes.append("new_year_gift_requires_single_cera_purchase")
                continue
            currency_kwargs = {"total_mileage_cost": mileage_cost} if mileage_shop else {}
            if grant_count <= 0 or grant_count > 0xFFFFFFFF:
                failure_notes.append(
                    "commodity=%d grant_count_overflow=%d"
                    % (entry.commodity_id, grant_count)
                )
                continue
            if cera_cost < 0 or cera_cost > 0x7FFFFFFFFFFFFFFF:
                failure_notes.append(
                    "commodity=%d cera_cost_overflow=%d"
                    % (entry.commodity_id, cera_cost)
                )
                continue

            option_value = 0
            if product.item_id in DIRECT_AVATAR_OPTION_ITEMS:
                # The native row sends the ability from +0x1C before the payment/type selector.
                if not metadata.source_path or entry.selection0 not in avatar_select_ability_ids(metadata.source_path):
                    failure_notes.append('invalid_direct_avatar_ability')
                    continue
                option_value = entry.selection0
            expire_time = resolve_purchase_expire_time(metadata, now_unix=now_unix)
            purchase_limit = resolve_account_purchase_limit(product)
            premium = resolve_premium_contract(product.item_id)
            closet_target = expansion_unlocked_set_count(metadata)
            if fate_gate is not None and (voucher_purchase or premium is not None or closet_target is not None):
                failure_notes.append("fate_purchase_unsupported_target")
                continue
            delivery_item_id=product.item_id
            delivery_expire_time=expire_time
            wrapper_note=''
            if voucher_purchase:
                ok,settlement_note,detail=execute_purchase(repo, account_id, cid, metadata, grant_count, lambda: purchase_with_avatar_ticket(repo,product=product,metadata=metadata,
                    ticket_slot=request.ticket_slot,required_ticket=required_rule[1] if required_rule else 0,
                    account_id=account_id,character_id=cid,commodity_id=entry.commodity_id,
                    purchase_limit=purchase_limit,item_id=product.item_id,grant_count=grant_count,
                    option_value=option_value,expire_time=0), now=now_unix)
                premium=None;closet_target=None
                cera_cost=gold_cost=mileage_cost=0
                delivery_expire_time=0
                wrapper_note=' avatar_ticket=%s slot=%s remaining=%s' % (detail.get('avatar_ticket_item'),detail.get('avatar_ticket_slot'),detail.get('avatar_ticket_remaining'))
            elif premium is not None:
                premium_duration = int(premium.duration_seconds) * grant_count
                ok, settlement_note, detail = execute_purchase(repo, account_id, cid, metadata, grant_count, lambda: repo.purchase_cerashop_premium(
                    account_id=account_id,
                    character_id=cid,
                    commodity_id=entry.commodity_id,
                    purchase_limit=purchase_limit,
                    item_id=product.item_id,
                    premium_type=premium.premium_type,
                    duration_seconds=premium_duration,
                    total_cera_cost=cera_cost,
                    total_gold_cost=gold_cost,
                    now_unix=now_unix,
                    **currency_kwargs,
                ), now=now_unix)
            elif closet_target is not None:
                ok, settlement_note, detail = execute_purchase(repo, account_id, cid, metadata, grant_count, lambda: repo.purchase_avatar_closet_expansion(
                    account_id=account_id,
                    character_id=cid,
                    commodity_id=entry.commodity_id,
                    purchase_limit=purchase_limit,
                    item_id=product.item_id,
                    unlocked_set_count=closet_target,
                    total_cera_cost=cera_cost,
                    total_gold_cost=gold_cost,
                    **currency_kwargs,
                ), now=now_unix)
            else:
                delivery_item_id = int(product.item_id) & 0xFFFFFFFF
                delivery_metadata = metadata
                delivery_count = grant_count
                delivery_expire_time = expire_time
                wrapper_note = ""
                try:
                    wrapper = resolve_deterministic_cera_booster_wrapper(
                        product.item_id,
                        source_metadata=metadata,
                    )
                except ValueError as exc:
                    failure_notes.append(
                        "commodity=%d item=%d cera_booster_wrapper=%s"
                        % (entry.commodity_id, product.item_id, exc)
                    )
                    continue
                if wrapper is not None:
                    delivery_expire_time = resolve_purchase_expire_time(
                        wrapper.reward_metadata,
                        now_unix=now_unix,
                    )
                    try:
                        delivery = build_cera_booster_wrapper_grant(
                            wrapper,
                            copies=grant_count,
                            expire_time=delivery_expire_time,
                        )
                    except ValueError as exc:
                        failure_notes.append(
                            "commodity=%d item=%d cera_booster_delivery=%s"
                            % (entry.commodity_id, product.item_id, exc)
                        )
                        continue
                    delivery_item_id = int(delivery.item_id) & 0xFFFFFFFF
                    delivery_metadata = delivery.metadata
                    delivery_count = int(delivery.count)
                    delivery_expire_time = int(delivery.expire_time)
                    wrapper_note = " cera_booster=%d->%dx%d" % (
                        int(wrapper.source_item_id),
                        delivery_item_id,
                        delivery_count,
                    )
                try:
                    book_id = resolve_class_change_book_id(delivery_item_id)
                    bonuses = ()
                    if not mileage_shop:
                        legacy = resolve_seria_purchase_bonus(product)
                        configured = tuple(
                            (gift.item_id, gift.count) for gift in resolve_cerashop_bonus_items(product.commodity_id)
                        )
                        if legacy and configured and sorted(legacy) != sorted(configured):
                            raise ValueError("conflicting shop bonus definitions")
                        bonuses = configured or legacy
                    bonus_grants = []
                    for bonus_id, bonus_count in bonuses:
                        bonus_meta = resolve_item_metadata(bonus_id)
                        bonus_grants.append(InventoryGrantSpec(
                            item_id=bonus_id, count=bonus_count, metadata=bonus_meta,
                            expire_time=resolve_purchase_expire_time(bonus_meta, now_unix=now_unix),
                        ))
                except ValueError as exc:
                    failure_notes.append("commodity=%d bonus=%s" % (entry.commodity_id, exc))
                    continue
                purchase_method = repo.purchase_cerashop_item
                bonus_kwargs = {}
                if bonus_grants:
                    purchase_method = repo.purchase_cerashop_bundle
                    bonus_kwargs["bonus_grants"] = tuple(bonus_grants)
                if book_id is not None:
                    purchase_method = partial(settle_class_change_book, repo, purchase_method, book_id=book_id)
                daily_limits = daily_gift_level_range(delivery_item_id)
                if daily_limits is not None:
                    purchase_method = partial(settle_daily_gift, repo, purchase_method,
                                              daily_gift_item_id=delivery_item_id)
                if fate_gate is not None:
                    purchase_method = partial(
                        settle_fate_purchase, repo, purchase_method, rule=fate_gate, now_unix=now_unix,
                    )
                quota_metadata = metadata
                if mileage_shop and (product.commodity_id, product.display_item_id, product.item_id) == MILEAGE_RARE_VOUCHER:
                    quota_metadata = resolve_item_metadata(product.display_item_id)
                if new_year_item is not None:
                    quota_metadata = resolve_item_metadata(new_year_item)
                    if bonus_grants or not new_year_gift_quota(quota_metadata):
                        failure_notes.append("new_year_gift_purchase_policy_invalid")
                        continue
                    purchase_method = partial(settle_new_year_gift, repo, now_unix=now_unix)
                if product.section == "package" and cera_cost > 0 and not mileage_shop:
                    festival = active_festival_offer(product.commodity_id, now_unix)
                    if festival is not None:
                        if (request.unknown0 != 0 or gold_cost or mileage_cost or grant_count != 1
                                or getattr(session, "account_id", None) != account_id
                                or getattr(session, "selected_character_id", None) != cid):
                            failure_notes.append("festival_invalid_checkout")
                            continue
                        purchase_method = partial(
                            settle_festival_purchase, repo, self.server, purchase_method,
                            festival=festival, units=grant_count,
                        )
                ok, settlement_note, detail = execute_purchase(repo, account_id, cid, quota_metadata, grant_count, lambda: purchase_method(
                    account_id=account_id,
                    character_id=cid,
                    commodity_id=entry.commodity_id,
                    purchase_limit=purchase_limit,
                    item_id=delivery_item_id,
                    grant_count=delivery_count,
                    total_cera_cost=cera_cost,
                    total_gold_cost=gold_cost,
                    metadata=delivery_metadata,
                    option_value=option_value,
                    expire_time=delivery_expire_time,
                    **currency_kwargs,
                    **bonus_kwargs,
                ), now=now_unix)
                if ok and bonus_grants:
                    wrapper_note += " bonuses=" + ",".join("%dx%d" % (s.item_id, s.count) for s in bonus_grants)
            if not ok:
                reason = settlement_note.split(" ", 1)[0]
                if reason == "purchase_limit_reached" or reason.endswith("_purchase_limit"):
                    purchase_limit_failure_count += 1
                if fate_gate is not None and settlement_note.startswith("fate_purchase_coupon_missing "):
                    fate_coupon_failure_count += 1
                    missing_fate_coupons.add(fate_gate[0])
                if settlement_note.startswith('daily_gift_level_restricted '):
                    limits = daily_gift_level_range(delivery_item_id)
                    if limits is not None:
                        daily_gift_level_failure_count += 1
                        daily_gift_level_ranges.add(limits)
                if product.section == "package" and settlement_note.startswith("job_restricted "):
                    job_restricted_packages.append(metadata.name or f"商品 #{entry.commodity_id}")
                failure_notes.append(
                    "commodity=%d item=%d %s"
                    % (entry.commodity_id, product.item_id, settlement_note)
                )
                continue

            ack_packets.append(
                self._emit(
                    1,
                    0x0040,
                    build_cerashop_purchase_success(entry.commodity_id),
                )
            )
            if detail.get("festival_mail_id"):
                festival_mail_sent = True
            if 'avatar_ticket_slot' in detail:
                ticket_slot = int(detail['avatar_ticket_slot'])
                list_slots.setdefault(0,set()).add(ticket_slot)
                if int(detail['avatar_ticket_remaining']) == 0:
                    exhausted_ticket_slots.add(ticket_slot)
                if 0 not in list_order:list_order.append(0)
            mileage_change = detail.get("mileage_change")
            if mileage_change is not None:
                before, mileage_balance = mileage_change
                mileage_delta += mileage_balance - before
            if cera_cost:
                cera_balance = detail["cera_after"]
            if gold_cost:
                list_slots.setdefault(0, set()).add(0)
                if 0 not in list_order:
                    list_order.append(0)
            if detail.get("skill_style"):
                style_refresh = True
                success_notes.append("skill_style commodity=100494 replay=%s" % int(detail["replay"]))
                continue
            if detail.get("premium_activations"):
                try:
                    activations, notes = _new_year_activation_packets(
                        self.server, repo, detail=detail, account_id=account_id,
                        character_id=cid, session=session,
                    )
                    premium_packets.extend(activations)
                    wrapper_note += " " + ", ".join(notes)
                except (OSError, RuntimeError, ValueError) as exc:
                    wrapper_note += " premium_activation_notice_error=%s:%s" % (type(exc).__name__, exc)
            if premium is not None:
                premium_extra_note = ""
                premium_packets.append(
                    self._emit(
                        0,
                        0x0042,
                        build_premium_activation_notice(
                            premium.premium_type,
                            int(detail.get("remaining_seconds", 0) or 0),
                        ),
                    )
                )
                if int(premium.premium_type) == PREMIUM_TYPE_CUBE:
                    try:
                        cube_state = resolve_cube_contract_state(
                            repo,
                            account_id=account_id,
                            character_id=cid,
                            now_unix=now_unix,
                        )
                        premium_packets.append(
                            self._emit(
                                0,
                                CUBE_CONTRACT_STATE_OPCODE,
                                cube_state.to_body(),
                            )
                        )
                        premium_extra_note = " cube_selection=%02x" % (
                            cube_state.wire_selection,
                        )
                    except Exception as exc:
                        premium_extra_note = " cube_state_error=%s:%s" % (
                            type(exc).__name__,
                            exc,
                        )
                if session is not None:
                    try:
                        session.account_premium_effects = None
                    except Exception:
                        pass
                success_notes.append(
                    "commodity=%d item=%d count=%d section=%s premium_type=%d "
                    "duration=%d remaining=%d cera=%s->%s purchase=%s/%s "
                    "selection=%02x/%02x%s"
                    % (
                        entry.commodity_id,
                        product.item_id,
                        grant_count,
                        product.section,
                        premium.premium_type,
                        premium_duration,
                        detail.get("remaining_seconds"),
                        detail.get("cera_before"),
                        detail.get("cera_after"),
                        detail.get("purchase_count_after"),
                        detail.get("purchase_limit"),
                        entry.selection0,
                        entry.selection1,
                        premium_extra_note,
                    )
                )
                continue
            if closet_target is not None:
                unlocked = int(
                    detail.get("unlocked_set_count", closet_target) or closet_target
                )
                current = int(detail.get("current_set_index", 0) or 0)
                closet_packets.append(
                    self._emit(
                        0,
                        0x043E,
                        build_avatar_closet_set_noti(unlocked, current),
                    )
                )
                success_notes.append(
                    "commodity=%d item=%d count=%d section=%s "
                    "avatar_closet=%s->%s current=%s cera=%s->%s "
                    "purchase=%s/%s selection=%02x/%02x"
                    % (
                        entry.commodity_id,
                        product.item_id,
                        grant_count,
                        product.section,
                        detail.get("unlocked_set_count_before"),
                        unlocked,
                        current,
                        detail.get("cera_before"),
                        detail.get("cera_after"),
                        detail.get("purchase_count_after"),
                        detail.get("purchase_limit"),
                        entry.selection0,
                        entry.selection1,
                    )
                )
                continue
            list_type = int(detail.get("list_type", 0) or 0)
            changed_slots = {
                int(slot) for slot in list(detail.get("changed_slots", ()) or ())
            }
            if list_type not in list_slots:
                list_slots[list_type] = set()
                list_order.append(list_type)
            list_slots[list_type].update(changed_slots)
            for bonus_list, bonus_slots in detail.get("changed_slots_by_list_type", {}).items():
                bonus_list = int(bonus_list)
                if bonus_list not in list_slots:
                    list_slots[bonus_list] = set()
                    list_order.append(bonus_list)
                list_slots[bonus_list].update(int(slot) for slot in bonus_slots)
            revive_wallet_note = ""
            if is_revive_coin_grant_item_id(
                int(detail.get("item_id", delivery_item_id) or delivery_item_id)
            ):
                revive_wallet_note = " revive_coin=%s->%s" % (
                    detail.get("revive_coin_before"),
                    detail.get("revive_coin_after"),
                )
            success_notes.append(
                "commodity=%d item=%d count=%d section=%s list=%d slots=%s "
                "cera=%s->%s purchase=%s/%s expire=%d selection=%02x/%02x%s"
                % (
                    entry.commodity_id,
                    product.item_id,
                    grant_count,
                    product.section,
                    list_type,
                    sorted(changed_slots),
                    detail.get("cera_before"),
                    detail.get("cera_after"),
                    detail.get("purchase_count_after"),
                    detail.get("purchase_limit"),
                    delivery_expire_time,
                    entry.selection0,
                    entry.selection1,
                    revive_wallet_note + wrapper_note,
                )
            )

        premium_packets.extend(system_notice(
            self.server, f'该等级礼包限 Lv{low}～{high} 的角色购买。',
        ) for low, high in sorted(daily_gift_level_ranges))
        for coupon in sorted(missing_fate_coupons):
            name = resolve_item_metadata(coupon).name or f"资格道具 #{coupon}"
            premium_packets.append(system_notice(self.server, f"购买该 Fate/Zero 商品需要在物品栏持有「{name}」。"))
        for name in sorted(set(job_restricted_packages)):
            premium_packets.append(system_notice(self.server, f"「{name}」仅限指定职业购买，请切换到对应角色后重试。"))
        if purchase_limit_failure_count:
            premium_packets.append(notice(self.server))
        if not ack_packets:
            explained = (daily_gift_level_failure_count + purchase_limit_failure_count
                         + fate_coupon_failure_count + len(job_restricted_packages))
            eligibility_only = bool(failure_notes) and explained == len(failure_notes)
            packets,note = self._failure(
                "all_failed n=%d %s" % (len(request.entries), "; ".join(failure_notes)),
                error_code=0 if eligibility_only else 4,
            )
            return packets + premium_packets, note

        if len(request.entries) == 1 and not failure_notes:
            note = "C1/0040 CERA_SHOP_BUY OK " + success_notes[0]
        else:
            note = (
                "C1/0040 CERA_SHOP_BUY OK batch_n=%d success=%d fail=%d ok=[%s]"
                % (
                    len(request.entries),
                    len(success_notes),
                    len(failure_notes),
                    "; ".join(success_notes),
                )
            )
            if failure_notes:
                note += " fail=[%s]" % "; ".join(failure_notes)

        # Settlement is already committed. Always return its success ACK even
        # if a later inventory refresh cannot be materialized; reporting a
        # purchase failure here would invite a retry and duplicate settlement.
        refresh_packets: list[bytes] = []
        refresh_mismatches: list[str] = []
        try:
            for cargo_list in sorted(cargo_refresh_types):
                if cargo_list == 12:
                    from game.character.payloads import build_account_cargo_item_list

                    state = repo.get_account_cargo_state(account_id, ensure_open=False)
                    items = [InventoryItemView(row) for row in repo.list_account_cargo_items(account_id)]
                    body = build_account_cargo_item_list(items, selection_key=state["selection_key"], cargo_gold=state["value32"])
                    session.account_cargo_quoted_key = state["selection_key"]
                else:
                    items = [InventoryItemView(row) for row in repo.list_inventory_items(cid, list_type=cargo_list)]
                    body = build_item_list_mode0(items, list_type=cargo_list,
                                                 list_param16=repo.get_container_list_param(cid, cargo_list))
                refresh_packets.append(self._emit(0, 0x000D, body))
            for list_type in list_order:
                changed_slots = list_slots[list_type]
                inventory_rows = repo.list_inventory_items(cid, list_type=list_type)
                all_items = [InventoryItemView(row) for row in inventory_rows]
                changed_items = [
                    item for item in all_items if int(item.slot_index) in changed_slots
                ]
                present = {int(item.slot_index) for item in changed_items}
                emptied = (exhausted_ticket_slots - present) if list_type == 0 else set()
                for empty_slot in sorted(emptied):
                    refresh_packets.append(self._emit(0, 0x000E, build_item_list_clear_slot_000e(empty_slot, list_type=0)))
                if present | emptied != changed_slots:
                    refresh_mismatches.append(
                        "list=%d rows=%s expected=%s"
                        % (
                            list_type,
                            [item.slot_index for item in changed_items],
                            sorted(changed_slots),
                        )
                    )
                list_param16 = (
                    0
                    if list_type == repo.INVENTORY_LIST_GUILD_MEDAL
                    else int(repo.get_container_list_param(cid, list_type))
                )
                update = build_item_list_update_000e(
                    changed_items,
                    list_type=list_type,
                    avatar=(list_type == 1),
                    now_unix=now_unix,
                )
                if list_type == 1:
                    full = build_avatar_item_list_mode0(
                        all_items,
                        list_param16=list_param16,
                        now_unix=now_unix,
                    )
                elif list_type == 7:
                    full = build_pet_item_list_mode0(all_items)
                elif list_type == repo.INVENTORY_LIST_GUILD_MEDAL:
                    full = build_guild_medal_item_list_mode0(
                        all_items,
                        selected_character_slot=int(
                            getattr(session, "selected_slot", 0) or 0
                        ),
                    )
                else:
                    full = build_item_list_mode0(
                        all_items,
                        list_type=list_type,
                        list_param16=list_param16,
                    )
                refresh_packets.extend(
                    [
                        self._emit(0, 0x000E, update),
                        self._emit(0, 0x000D, full),
                    ]
                )
        except Exception as exc:
            note += " refresh_error=%s:%s" % (type(exc).__name__, exc)
            refresh_packets.clear()

        if refresh_mismatches:
            note += " refresh_mismatch %s" % refresh_mismatches
        if style_refresh:
            try:
                from game.character.skill_styles import refresh_packets as style_packets
                refresh_packets.extend(style_packets(self.server, repo, session, cid))
            except Exception as exc:
                note += "; skill_style_refresh_deferred=%s" % type(exc).__name__
        packets = ack_packets + premium_packets + closet_packets + refresh_packets
        if cera_balance is not None:
            packets.append(self._emit(0, CERA_BALANCE_OPCODE, build_cera_balance(cera_balance)))
        if mileage_delta > 0:
            packets.append(
                self._emit(
                    0, MILEAGE_AWARD_OPCODE,
                    build_mileage_award(mileage_balance - mileage_delta, mileage_balance),
                )
            )
        elif mileage_delta < 0:
            packets.append(self._emit(0, MILEAGE_BALANCE_OPCODE, build_mileage_balance(mileage_balance)))
        if mileage_delta:
            note += " mileage=%+d balance=%d" % (mileage_delta, mileage_balance)
        if festival_mail_sent:
            try:
                with repo.open() as conn:
                    unread = conn.execute(
                        "SELECT COUNT(*) FROM gmkit_mails m LEFT JOIN gmkit_native_mail_state s "
                        "ON m.id=s.mail_id WHERE m.character_id=? AND m.status IN ('pending','claimed') "
                        "AND COALESCE(s.read_state,1)=1", (cid,),
                    ).fetchone()[0]
                packets.append(self._emit(0, 0x0063, struct.pack("<H", min(65535, unread))))
            except (sqlite3.Error, OSError, ValueError, RuntimeError) as error:
                note += f" festival_mail_badge_error={type(error).__name__}"
        if name_decoration_changed:
            from game.shop.name_decoration_stats import pack_name_decoration_status_rows

            status_rows = pack_name_decoration_status_rows(self.server, session, now_unix=now_unix)
            packets.extend(payload for payload, _ in status_rows)
        return packets, note


__all__ = [
    "BuyCerashopItem0040Service",
    "CerashopPurchaseEntry",
    "CerashopPurchaseRequest",
    "InventoryItemView",
    "build_cerashop_purchase_failure",
    "build_cerashop_purchase_success",
    "build_premium_activation_notice",
    "parse_cerashop_purchase_request",
]
