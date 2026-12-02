CREATE TABLE IF NOT EXISTS account_cargo_items (
    item_uid INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL,
    slot_index INTEGER NOT NULL,
    item_template_id INTEGER NOT NULL,
    item_kind TEXT NOT NULL DEFAULT 'unknown',
    stack_count INTEGER NOT NULL DEFAULT 0,
    instance_value INTEGER NOT NULL DEFAULT 0,
    durability INTEGER NOT NULL DEFAULT 0,
    seal_flag INTEGER NOT NULL DEFAULT 0,
    option_value INTEGER NOT NULL DEFAULT 0,
    expire_time INTEGER NOT NULL DEFAULT 0,
    marker_16 INTEGER NOT NULL DEFAULT 0,
    extra_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(account_id, slot_index),
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS account_cargo_state (
    account_id INTEGER PRIMARY KEY,
    selection_key INTEGER NOT NULL DEFAULT 0,
    value32 INTEGER NOT NULL DEFAULT 0,
    item_count INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS account_character_entries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    entry_index INTEGER NOT NULL,
    slot_index INTEGER NOT NULL,
    name TEXT NOT NULL,
    name_bytes BLOB,
    body_after_name BLOB NOT NULL,
    UNIQUE(entry_index)
);

CREATE TABLE IF NOT EXISTS account_content_block_rules (
    account_id INTEGER NOT NULL,
    content_type TEXT NOT NULL CHECK (content_type IN ('quest', 'item')),
    content_id INTEGER NOT NULL CHECK (content_id > 0),
    is_blocked INTEGER NOT NULL DEFAULT 1 CHECK (is_blocked IN (0, 1)),
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, content_type, content_id),
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS account_premiums (
    account_id INTEGER NOT NULL,
    premium_type INTEGER NOT NULL,
    end_time INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, premium_type),
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS account_settings (
    account_id INTEGER PRIMARY KEY,
    main_game_option BLOB,
    quickchat_bank0 BLOB,
    quickchat_bank1 BLOB,
    hotkey_key_type INTEGER NOT NULL DEFAULT 0,
    hotkey_slots BLOB, updated_at TEXT, tutorial_flags_json TEXT NOT NULL DEFAULT '[]',
    FOREIGN KEY (account_id) REFERENCES accounts(account_id)
);

CREATE TABLE IF NOT EXISTS account_special_dungeon_selector_progress (
    account_id INTEGER NOT NULL,
    progress_key INTEGER NOT NULL CHECK (
        progress_key > 0 AND progress_key <= 65535
    ),
    highest_unlocked_difficulty INTEGER NOT NULL DEFAULT 3 CHECK (
        highest_unlocked_difficulty >= 3
        AND highest_unlocked_difficulty <= 100
    ),
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, progress_key),
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS accounts (
    account_id     INTEGER PRIMARY KEY AUTOINCREMENT,
    m_id           TEXT    NOT NULL UNIQUE,
    password_hash  TEXT    NOT NULL DEFAULT '',
    last_login_ip  TEXT    NOT NULL DEFAULT '',
    last_login_at  TEXT,
    created_at     TEXT    NOT NULL DEFAULT CURRENT_TIMESTAMP,
    cera           INTEGER NOT NULL DEFAULT 0,
    token_cera     INTEGER NOT NULL DEFAULT 0,
    happy_token_cera INTEGER NOT NULL DEFAULT 0,
    lucky_star     INTEGER NOT NULL DEFAULT 0,
    cube_black     INTEGER NOT NULL DEFAULT 0,
    cube_white     INTEGER NOT NULL DEFAULT 0,
    cube_red       INTEGER NOT NULL DEFAULT 0,
    cube_blue      INTEGER NOT NULL DEFAULT 0,
    cube_clear     INTEGER NOT NULL DEFAULT 0,
    cube_gold      INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS account_cerashop_purchases (
    account_id INTEGER NOT NULL,
    commodity_id INTEGER NOT NULL CHECK (
        commodity_id > 0 AND commodity_id <= 4294967295
    ),
    purchase_count INTEGER NOT NULL DEFAULT 0 CHECK (purchase_count >= 0),
    first_purchased_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, commodity_id),
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS account_epic_piece_balances (
    account_id INTEGER NOT NULL,
    piece_id INTEGER NOT NULL CHECK (piece_id > 0),
    balance INTEGER NOT NULL DEFAULT 0 CHECK (balance >= 0),
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, piece_id),
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS account_material_ledger_migrations (
    migration_key TEXT PRIMARY KEY,
    applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS account_soul_balances (
    account_id INTEGER NOT NULL,
    item_id INTEGER NOT NULL CHECK (item_id > 0),
    balance INTEGER NOT NULL DEFAULT 0 CHECK (balance >= 0),
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (account_id, item_id),
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS account_wallets (
    account_id INTEGER PRIMARY KEY,
    gold INTEGER NOT NULL DEFAULT 0 CHECK (gold >= 0),
    revive_coin INTEGER NOT NULL DEFAULT 0 CHECK (revive_coin >= 0),
    migrated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS content_block_default_rules (
    content_type TEXT NOT NULL CHECK (content_type IN ('quest', 'item')),
    content_id INTEGER NOT NULL CHECK (content_id > 0),
    is_blocked INTEGER NOT NULL DEFAULT 1 CHECK (is_blocked IN (0, 1)),
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (content_type, content_id)
);

CREATE TABLE IF NOT EXISTS content_block_rule_migrations (
    migration_key TEXT PRIMARY KEY,
    applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS character_abuse_values (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    abuse_value INTEGER NOT NULL,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_achievement_chunks (
    character_id INTEGER NOT NULL,
    chunk_index INTEGER NOT NULL,
    mode_byte INTEGER NOT NULL DEFAULT 0,
    owner_id16 INTEGER NOT NULL DEFAULT 0,
    entries_blob BLOB,
    PRIMARY KEY (character_id, chunk_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_achievement_complete (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    achievement_id INTEGER NOT NULL,
    p1 INTEGER NOT NULL DEFAULT 0,
    p2 INTEGER NOT NULL DEFAULT 0,
    p3 INTEGER NOT NULL DEFAULT 0,
    p4 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_active_quests (character_id INTEGER NOT NULL, slot INTEGER NOT NULL, quest_id INTEGER NOT NULL, trigger_value INTEGER NOT NULL DEFAULT 0, accepted_at INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (character_id, slot));

CREATE TABLE IF NOT EXISTS character_activity_states (
    character_id INTEGER NOT NULL,
    activity_key TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (character_id, activity_key),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_collectbox_slots (
    character_id INTEGER NOT NULL,
    box_index INTEGER NOT NULL,
    slot_index INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    PRIMARY KEY (character_id, box_index, slot_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_container_state (
    character_id INTEGER NOT NULL,
    list_type INTEGER NOT NULL,
    list_param16 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (character_id, list_type),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_creatures (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    creature_key INTEGER NOT NULL,
    field04 INTEGER NOT NULL DEFAULT 0,
    mode_flag INTEGER NOT NULL DEFAULT 0,
    progress_value INTEGER NOT NULL DEFAULT 0,
    mode1_field0a INTEGER NOT NULL DEFAULT 0,
    mode1_field0b INTEGER NOT NULL DEFAULT 0,
    field_after_value INTEGER NOT NULL DEFAULT 0,
    creature_text BLOB,
    tail_flag INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_dimension_flags (
    character_id INTEGER PRIMARY KEY,
    flag1 INTEGER NOT NULL DEFAULT 0,
    flag2 INTEGER NOT NULL DEFAULT 0,
    flag3 INTEGER NOT NULL DEFAULT 0,
    flag4 INTEGER NOT NULL DEFAULT 0,
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_avatar_closet_state (
    character_id INTEGER PRIMARY KEY,
    unlocked_set_count INTEGER NOT NULL DEFAULT 2 CHECK (
        unlocked_set_count >= 1 AND unlocked_set_count <= 4
    ),
    current_set_index INTEGER NOT NULL DEFAULT 0 CHECK (
        current_set_index >= 0 AND current_set_index < 4
    ),
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_content_block_rules (
    character_id INTEGER NOT NULL,
    content_type TEXT NOT NULL CHECK (content_type IN ('quest', 'item')),
    content_id INTEGER NOT NULL CHECK (content_id > 0),
    is_blocked INTEGER NOT NULL DEFAULT 1 CHECK (is_blocked IN (0, 1)),
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (character_id, content_type, content_id),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_dark_knight_combo_skill_pages (
    character_id INTEGER NOT NULL,
    page_index INTEGER NOT NULL CHECK (page_index IN (0, 1)),
    body BLOB NOT NULL,
    trailing_mode INTEGER NOT NULL DEFAULT 0 CHECK (trailing_mode IN (0, 2)),
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (character_id, page_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_dimensions (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    dim_key INTEGER NOT NULL,
    val1 INTEGER NOT NULL DEFAULT 0,
    val2 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_dungeon_permissions (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    dungeon_id INTEGER NOT NULL,
    clear_state INTEGER NOT NULL,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_dungeon_login_recovery (
    character_id INTEGER PRIMARY KEY,
    town_id INTEGER NOT NULL,
    area_id INTEGER NOT NULL,
    pos_x INTEGER NOT NULL,
    pos_y INTEGER NOT NULL,
    direction INTEGER NOT NULL DEFAULT 5,
    area_state INTEGER NOT NULL DEFAULT 3,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_dungeon_best_times (
    character_id INTEGER NOT NULL,
    dungeon_id INTEGER NOT NULL,
    difficulty INTEGER NOT NULL,
    best_time_ms INTEGER NOT NULL CHECK (
        best_time_ms > 0 AND best_time_ms <= 4294967295
    ),
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (character_id, dungeon_id, difficulty),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_equipped_entries (
    character_id INTEGER NOT NULL,
    slot INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    expire_time INTEGER NOT NULL DEFAULT 0,
    raw_entry BLOB NOT NULL, equipment_lock_id INTEGER NOT NULL DEFAULT 0, title_source INTEGER NOT NULL DEFAULT 0, title_category INTEGER NOT NULL DEFAULT -1, title_book_index INTEGER NOT NULL DEFAULT -1, extra_json TEXT, option_value INTEGER NOT NULL DEFAULT 0, marker_16 INTEGER NOT NULL DEFAULT 0, clear_avatar_id INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (character_id, slot),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_event_info (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    repeat_event_index INTEGER NOT NULL,
    event_data BLOB,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_growth_weapon_stages (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    stage_id INTEGER NOT NULL,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_hotkey_slots (
    character_id INTEGER NOT NULL,
    slot_index INTEGER NOT NULL,
    hotkey_value INTEGER NOT NULL,
    PRIMARY KEY (character_id, slot_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_hotkey_text (
    character_id INTEGER PRIMARY KEY,
    text_core BLOB NOT NULL,
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_init_bodies (
    character_id INTEGER NOT NULL,
    noti_type INTEGER NOT NULL,
    occurrence_index INTEGER NOT NULL DEFAULT 0,
    body BLOB NOT NULL,
    PRIMARY KEY (character_id, noti_type, occurrence_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_init_flags (
    character_id INTEGER PRIMARY KEY,
    shop_coin_event_flag INTEGER NOT NULL DEFAULT 0,
    level60_ui_state INTEGER NOT NULL DEFAULT 0,
    pc_room_state INTEGER NOT NULL DEFAULT 0,
    expert_job_blob BLOB,
    champion_break_blob BLOB,
    boss_tower_placeholder INTEGER NOT NULL DEFAULT 0,
    mailbox_loaded_count INTEGER NOT NULL DEFAULT 0,
    mailbox_mode INTEGER NOT NULL DEFAULT 0,
    mailbox_not_loaded_count INTEGER NOT NULL DEFAULT 0,
    mailbox_unknown_count_c INTEGER NOT NULL DEFAULT 0,
    event_info_tail_byte INTEGER NOT NULL DEFAULT 0,
    hotkey_key_type INTEGER NOT NULL DEFAULT 0,
    main_game_option_blob BLOB,
    quickchat_bank0 BLOB,
    quickchat_bank1 BLOB,
    character_option_blob BLOB,       -- NOTI 0x0187 CHARACTER_OPTION, saved by CMD 0x01C0 SAVE_CHARACTER_OPTION
    charac_invisible_falgs_payload_len INTEGER NOT NULL DEFAULT 0,  -- IDA 正名: CLEAR_QUEST_LIST payload 长度
    racing_dungeon_current_enter_count INTEGER NOT NULL DEFAULT 0,  -- IDA 正名: DAILY_CHALLENGE 当日进入次数
    racing_dungeon_group_flags BLOB,  -- IDA 正名: DAILY_CHALLENGE 组标志
    ack_account_reg_time INTEGER NOT NULL DEFAULT 0,
    ack_premium_blob BLOB,           -- premiumCount(1) + N×(type(1)+endTime(8))
    ack_quest_display_ids BLOB,      -- 4×u32 (sub_A44480 消费的16B)
    ack_char_slot_index INTEGER NOT NULL DEFAULT 0,
    ack_fatigue_battery INTEGER NOT NULL DEFAULT 0,
    ack_fatigue_grownup_buff INTEGER NOT NULL DEFAULT 0,
    ack_trade_punish_flag INTEGER NOT NULL DEFAULT 0,
    ack_extra_field_86jp INTEGER NOT NULL DEFAULT 0,
    ack_reserved_8b BLOB,            -- 8B 客户端不读取但需保留
    ack_tutorial_skipable INTEGER NOT NULL DEFAULT 0,
    ack_post_tutorial_u16 INTEGER NOT NULL DEFAULT 0,
    ack_unread_tail BLOB,            -- 剩余尾部 客户端不读取
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_initialization_contracts (
    character_id INTEGER PRIMARY KEY,
    contract_version INTEGER NOT NULL,
    completed_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_invisible_falgs (
    character_id INTEGER NOT NULL,
    slot_index INTEGER NOT NULL,
    flag_value INTEGER NOT NULL,
    PRIMARY KEY (character_id, slot_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_item_locks (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    type_or_list INTEGER NOT NULL,
    item_key_or_slot INTEGER NOT NULL,
    state INTEGER NOT NULL,
    extra_value INTEGER,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_item_values (
    character_id INTEGER NOT NULL,
    list_kind TEXT NOT NULL,
    sort_order INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    value INTEGER NOT NULL,
    PRIMARY KEY (character_id, list_kind, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_items (
    item_uid INTEGER PRIMARY KEY AUTOINCREMENT,
    owner_scope TEXT NOT NULL CHECK (owner_scope IN ('character', 'account')),
    owner_id INTEGER NOT NULL,
    character_id INTEGER,
    list_type INTEGER NOT NULL,
    slot_index INTEGER NOT NULL,
    item_template_id INTEGER NOT NULL,
    item_kind TEXT NOT NULL DEFAULT 'unknown' CHECK (item_kind IN ('unknown', 'stackable', 'equipment', 'avatar', 'pet', 'special')),
    stack_count INTEGER NOT NULL DEFAULT 0,
    instance_value INTEGER NOT NULL DEFAULT 0,
    durability INTEGER NOT NULL DEFAULT 0,
    seal_flag INTEGER NOT NULL DEFAULT 0,
    option_value INTEGER NOT NULL DEFAULT 0,
    expire_time INTEGER NOT NULL DEFAULT 0,
    marker_16 INTEGER NOT NULL DEFAULT 0,
    pet_serial_or_handle INTEGER NOT NULL DEFAULT 0,
    sort_lock_flag INTEGER NOT NULL DEFAULT 0,
    equipment_lock_id INTEGER NOT NULL DEFAULT 0,
    extra_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(owner_scope, owner_id, list_type, slot_index, item_kind),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE SET NULL
);

CREATE TABLE IF NOT EXISTS character_knight_shield_deck (
                    character_id INTEGER NOT NULL,
                    slot_index INTEGER NOT NULL,
                    shield_item_id INTEGER NOT NULL,
                    PRIMARY KEY (character_id, slot_index),
                    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
                );

CREATE TABLE IF NOT EXISTS character_pvp_missions (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    mission_id INTEGER NOT NULL,
    progress_value INTEGER NOT NULL,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_pvp_results (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    value_u32 INTEGER NOT NULL DEFAULT 0,
    value_u16a INTEGER NOT NULL DEFAULT 0,
    value_u16b INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_quest_mail (
                    mail_id INTEGER PRIMARY KEY AUTOINCREMENT,
                    character_id INTEGER NOT NULL,
                    quest_id INTEGER NOT NULL,
                    item_id INTEGER NOT NULL,
                    item_count INTEGER NOT NULL DEFAULT 1,
                    reason TEXT NOT NULL DEFAULT "",
                    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                );

CREATE TABLE IF NOT EXISTS character_racing_dungeon_entries (
    character_id INTEGER NOT NULL,
    group_index INTEGER NOT NULL,
    entry_index INTEGER NOT NULL,
    track_like_id INTEGER NOT NULL,
    value_a INTEGER NOT NULL,
    value_b INTEGER NOT NULL,
    PRIMARY KEY (character_id, group_index, entry_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_racing_dungeon_groups (
    character_id INTEGER NOT NULL,
    group_index INTEGER NOT NULL,
    group_id INTEGER NOT NULL,
    PRIMARY KEY (character_id, group_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_racing_dungeon_tail_ids (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    id_value INTEGER NOT NULL,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_skill_points (
    character_id INTEGER PRIMARY KEY,
    total_sp INTEGER NOT NULL DEFAULT 0,
    remaining_sp INTEGER NOT NULL DEFAULT 0,
    total_sfp INTEGER NOT NULL DEFAULT 0,
    remaining_sfp INTEGER NOT NULL DEFAULT 0,
    total_tp INTEGER NOT NULL DEFAULT 0,
    remaining_tp INTEGER NOT NULL DEFAULT 0,
    synced_level INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_skill_tail (
    character_id INTEGER PRIMARY KEY,
    tail0 INTEGER NOT NULL DEFAULT 0,
    tail1 INTEGER NOT NULL DEFAULT 0,
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_skill_commands (
    character_id INTEGER NOT NULL,
    skill_id INTEGER NOT NULL,
    command_bytes BLOB NOT NULL,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (character_id, skill_id),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_skills (
    character_id INTEGER NOT NULL,
    page_index INTEGER NOT NULL,
    page_header INTEGER NOT NULL DEFAULT 0,
    slot INTEGER NOT NULL,
    skill_id INTEGER NOT NULL,
    level INTEGER NOT NULL DEFAULT 0,
    extra_values BLOB,
    PRIMARY KEY (character_id, page_index, slot),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_sort_item_locks (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    list_type INTEGER NOT NULL,
    slot_index INTEGER NOT NULL,
    state INTEGER NOT NULL,
    PRIMARY KEY (character_id, sort_order),
    UNIQUE(character_id, list_type, slot_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_subtype0_fields (
    character_id INTEGER PRIMARY KEY,
    name_tag_item_id INTEGER NOT NULL DEFAULT 0,        -- +0  u32 名称装饰卡 itemId → vfunc+20 (语义已解2026-06-10: 100330501=[name tag]模板"我在恋爱")
    creature_field1 INTEGER NOT NULL DEFAULT 0,         -- +4  u8
    creature_field2 INTEGER NOT NULL DEFAULT 0,         -- +5  u8
    creature_field3 INTEGER NOT NULL DEFAULT 0,         -- +6  u8 (客户端读后未用)
    creature_field4 INTEGER NOT NULL DEFAULT 0,         -- +7  u8 (客户端读后未用)
    creature_buffer BLOB,                               -- +8  8B i64; low32!=0 → 创建宠物实体到 slot 24 (sub_F55120)
    stamina INTEGER NOT NULL DEFAULT 0,                 -- +16 u8  体力 (readEntryByteOffset648)
    fatigue_penalty INTEGER NOT NULL DEFAULT 0,         -- +17 u32 疲劳恢复惩罚 (readEntryDwordOffset672)
    is_event_character INTEGER NOT NULL DEFAULT 0,      -- +21 u8
    pc_room_id INTEGER NOT NULL DEFAULT 65537,          -- +22 u32 (sub_F502B0; 真机无PC房=0x00010001)
    is_private_store INTEGER NOT NULL DEFAULT 0,        -- +26 u8
    is_premium_pc_room INTEGER NOT NULL DEFAULT 0,      -- +27 u8
    server_group_id INTEGER NOT NULL DEFAULT 0,         -- +28 u8 (readEntryByteOffset704)
    black_count INTEGER NOT NULL DEFAULT 0,             -- +29 u32
    guild_level INTEGER NOT NULL DEFAULT 0,             -- +33 u8 (sub_F51710)
    chaos_point INTEGER NOT NULL DEFAULT 0,             -- +34 u32
    disguise_kind INTEGER NOT NULL DEFAULT 0,           -- +39 u8 (sub_F53450)
    is_disguised INTEGER NOT NULL DEFAULT 0,            -- +40 u8
    expert_job_type INTEGER NOT NULL DEFAULT 0,         -- +41 u8  副职业类型 (sub_F51830)
    expert_job_exp INTEGER NOT NULL DEFAULT 0,          -- +42 u32 副职业经验
    is_hardcore_mode INTEGER NOT NULL DEFAULT 0,        -- +53 u8 (readHardcoreMinimum)
    is_hardcore_dead INTEGER NOT NULL DEFAULT 0,        -- +54 u8
    hardcore_death_count INTEGER NOT NULL DEFAULT 0,    -- +55 u16
    user_state_bits INTEGER NOT NULL DEFAULT 3,         -- +65 u8 复合位 (sub_F50340; 3=城镇可见)
    chat_ban_end_time INTEGER NOT NULL DEFAULT 0,       -- +66 u32
    fatigue_update INTEGER NOT NULL DEFAULT 0,          -- +71 u16
    return_user_flag INTEGER NOT NULL DEFAULT 1,        -- +73 u8 (sub_1FAC210; 默认1=旧builder新角色基线)
    channel_display_mode INTEGER NOT NULL DEFAULT 0,    -- +74 u16
    channel_type INTEGER NOT NULL DEFAULT 0,            -- +76 u8
    channel_id INTEGER NOT NULL DEFAULT 2,              -- +77 u16 (<1000=普通频道)
    is_return_user INTEGER NOT NULL DEFAULT 0,          -- +80 u8
    link_slot_enabled INTEGER NOT NULL DEFAULT 0,       -- +81 u8
    link_type_a INTEGER NOT NULL DEFAULT 0,             -- +82 u8 (sub_F50410)
    link_type_b INTEGER NOT NULL DEFAULT 0,             -- +83 u8
    emotion_index INTEGER NOT NULL DEFAULT 0,           -- +84 u16
    action_byte INTEGER NOT NULL DEFAULT 0,             -- +86 u8
    fatigue_display_update INTEGER NOT NULL DEFAULT 0,  -- +87 u16
    costume_flag INTEGER NOT NULL DEFAULT 0,            -- +89 u8 obj[865]
    aura_flag INTEGER NOT NULL DEFAULT 0,               -- +90 u8 obj+868
    pet_display_flag INTEGER NOT NULL DEFAULT 0,        -- +91 u8 obj+872
    title_display_flag INTEGER NOT NULL DEFAULT 0,      -- +92 u8 obj[876]
    pvp_stat_a INTEGER NOT NULL DEFAULT 0,              -- +93 u32 (sub_F50BA0)
    pvp_win_streak INTEGER NOT NULL DEFAULT 0,          -- +97 u8
    pvp_lose_streak INTEGER NOT NULL DEFAULT 0,         -- +98 u8
    pvp_rank_point INTEGER NOT NULL DEFAULT 0,          -- +99 u32
    trailing_byte INTEGER NOT NULL DEFAULT 0,           -- +103 u8
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_subtype1_fields (
    character_id INTEGER PRIMARY KEY,
    stat_hp_max INTEGER NOT NULL DEFAULT 0,
    stat_mp_max INTEGER NOT NULL DEFAULT 0,
    stat_physical_attack INTEGER NOT NULL DEFAULT 0,
    stat_physical_defense INTEGER NOT NULL DEFAULT 0,
    stat_magical_attack INTEGER NOT NULL DEFAULT 0,
    stat_magical_defense INTEGER NOT NULL DEFAULT 0,
    stat_fire_resistance INTEGER NOT NULL DEFAULT 0,
    stat_water_resistance INTEGER NOT NULL DEFAULT 0,
    stat_dark_resistance INTEGER NOT NULL DEFAULT 0,
    stat_light_resistance INTEGER NOT NULL DEFAULT 0,
    stat_inventory_limit INTEGER NOT NULL DEFAULT 0,
    stat_hp_regen_speed INTEGER NOT NULL DEFAULT 0,
    stat_mp_regen_speed INTEGER NOT NULL DEFAULT 0,
    stat_move_speed INTEGER NOT NULL DEFAULT 0,
    stat_attack_speed INTEGER NOT NULL DEFAULT 0,
    stat_cast_speed INTEGER NOT NULL DEFAULT 0,
    stat_hit_recovery INTEGER NOT NULL DEFAULT 0,
    stat_jump_power INTEGER NOT NULL DEFAULT 0,
    stat_weight INTEGER NOT NULL DEFAULT 0,
    stat_level INTEGER NOT NULL DEFAULT 0,
    name_tag_item_id INTEGER NOT NULL DEFAULT 0,     -- 名称装饰卡 itemId (sub_F546B0 i64 low32 → slot 28; 旧误名 skill_tree_check)
    name_tag_expire_time INTEGER NOT NULL DEFAULT 0, -- 名称装饰卡到期时间 (i64 high32)
    skill_tree_index INTEGER NOT NULL DEFAULT 0,
    equipped_creature_level INTEGER NOT NULL DEFAULT 0,
    equip_list_trailing INTEGER NOT NULL DEFAULT 0,
    manage_level INTEGER NOT NULL DEFAULT 0,
    flag_byte INTEGER NOT NULL DEFAULT 0,
    guild_power_war INTEGER NOT NULL DEFAULT 0,
    server_timestamp INTEGER NOT NULL DEFAULT 0,
    quest_shop_count INTEGER NOT NULL DEFAULT 0,
    progress1 INTEGER NOT NULL DEFAULT 0,
    progress2 INTEGER NOT NULL DEFAULT 0,
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_titlebook_items (
                    character_id INTEGER NOT NULL,
                    category INTEGER NOT NULL,
                    book_index INTEGER NOT NULL,
                    item_id INTEGER NOT NULL,
                    value INTEGER NOT NULL DEFAULT 0,
                    attr INTEGER NOT NULL DEFAULT 0,
                    durability INTEGER NOT NULL DEFAULT 0,
                    seal_flag INTEGER NOT NULL DEFAULT 0,
                    enchant_index INTEGER NOT NULL DEFAULT 0,
                    enchant_upgrade_count INTEGER NOT NULL DEFAULT 0,
                    amplify_type INTEGER NOT NULL DEFAULT 0,
                    amplify_value INTEGER NOT NULL DEFAULT 0,
                    source_quest_id INTEGER NOT NULL DEFAULT 0,
                    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    PRIMARY KEY (character_id, category, book_index),
                    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
                );

CREATE TABLE IF NOT EXISTS character_wish_items (
    character_id INTEGER NOT NULL,
    slot_index INTEGER NOT NULL CHECK (slot_index >= 0 AND slot_index < 5),
    item_id INTEGER NOT NULL CHECK (item_id > 0 AND item_id <= 4294967295),
    PRIMARY KEY (character_id, slot_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_unknown725 (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    param_a INTEGER NOT NULL,
    mode_or_state INTEGER NOT NULL,
    content_id INTEGER NOT NULL,
    param_b INTEGER NOT NULL,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS character_unknown730 (
    character_id INTEGER NOT NULL,
    sort_order INTEGER NOT NULL,
    entry_id INTEGER NOT NULL,
    sentinel_or_value INTEGER NOT NULL,
    flag INTEGER NOT NULL,
    PRIMARY KEY (character_id, sort_order),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS characters (
    character_id INTEGER PRIMARY KEY,
    account_id INTEGER NOT NULL,
    name TEXT NOT NULL,
    job INTEGER NOT NULL DEFAULT 0,
    grow_type INTEGER NOT NULL DEFAULT 0,
    level INTEGER NOT NULL DEFAULT 1,
    pvp_grade INTEGER NOT NULL DEFAULT 0,
    pvp_rating_grade INTEGER NOT NULL DEFAULT 0,
    user_state INTEGER NOT NULL DEFAULT 0,
    gold INTEGER NOT NULL DEFAULT 0,
    coin INTEGER NOT NULL DEFAULT 0,
    town_id INTEGER NOT NULL DEFAULT 0,
    area_id INTEGER NOT NULL DEFAULT 0,
    pos_x INTEGER NOT NULL DEFAULT 0,
    pos_y INTEGER NOT NULL DEFAULT 0,
    direction INTEGER NOT NULL DEFAULT 5,
    area_state INTEGER NOT NULL DEFAULT 3,
    name_bytes BLOB,
    appearance_blob BLOB,
    delete_flag INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, exp INTEGER NOT NULL DEFAULT 0, ex_equip_slot_stat INTEGER NOT NULL DEFAULT 8, bonus_sp INTEGER NOT NULL DEFAULT 0, bonus_tp INTEGER NOT NULL DEFAULT 0, tutorial_state INTEGER NOT NULL DEFAULT 0, tutorial_flags_json TEXT NOT NULL DEFAULT '[]',
    FOREIGN KEY (account_id) REFERENCES accounts(account_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS get_userinfo_template (
    id INTEGER PRIMARY KEY DEFAULT 1,
    seed_character_id INTEGER NOT NULL DEFAULT 1000,
    response_blob BLOB,
    pkt0_routing_byte7 INTEGER NOT NULL DEFAULT 0,
    gate_or_count1 INTEGER NOT NULL DEFAULT 32,
    gate_or_count2 INTEGER NOT NULL DEFAULT 32,
    flag_or_manage INTEGER NOT NULL DEFAULT 2,
    key_or_point INTEGER NOT NULL DEFAULT 0,
    unknown16 INTEGER NOT NULL DEFAULT 0,
    unknown32 INTEGER NOT NULL DEFAULT 0,
    pkt2_result_code INTEGER NOT NULL DEFAULT 1,
    pkt2_character_key INTEGER NOT NULL DEFAULT 0,
    pkt2_slot_flag1 INTEGER NOT NULL DEFAULT 0,
    pkt2_slot_flag2 INTEGER NOT NULL DEFAULT 1,
    pkt2_state_flag INTEGER NOT NULL DEFAULT 255,
    pkt2_flag3 INTEGER NOT NULL DEFAULT 1,
    pkt2_reserved INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS getuserinfo_extra_packets (
    seq INTEGER PRIMARY KEY,
    command INTEGER NOT NULL,
    noti_type INTEGER NOT NULL,
    body BLOB NOT NULL
);

CREATE TABLE IF NOT EXISTS global_server_event_phase (
    id INTEGER PRIMARY KEY,
    event_phase_bitmap BLOB NOT NULL,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS item_audit_log (
    audit_id INTEGER PRIMARY KEY AUTOINCREMENT,
    owner_scope TEXT NOT NULL,
    owner_id INTEGER NOT NULL,
    character_id INTEGER,
    action_name TEXT NOT NULL,
    list_type INTEGER,
    slot_index INTEGER,
    item_uid INTEGER,
    item_template_id INTEGER,
    delta_stack_count INTEGER NOT NULL DEFAULT 0,
    payload_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS packet_sequence (
    character_id INTEGER NOT NULL,
    seq_index INTEGER NOT NULL,
    command INTEGER NOT NULL,
    noti_type INTEGER NOT NULL,
    kind INTEGER NOT NULL DEFAULT 0,
    item_list_type INTEGER NOT NULL DEFAULT -1,
    occurrence_index INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (character_id, seq_index),
    FOREIGN KEY (character_id) REFERENCES characters(character_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_character_items_character
    ON character_items(character_id, list_type, slot_index);

CREATE INDEX IF NOT EXISTS idx_character_items_owner_container
    ON character_items(owner_scope, owner_id, list_type, slot_index);

CREATE INDEX IF NOT EXISTS idx_character_items_template
    ON character_items(item_template_id);

CREATE INDEX IF NOT EXISTS idx_account_content_block_rules_active
    ON account_content_block_rules(account_id, content_type, is_blocked, content_id);

CREATE INDEX IF NOT EXISTS idx_content_block_default_rules_active
    ON content_block_default_rules(content_type, is_blocked, content_id);

CREATE INDEX IF NOT EXISTS idx_character_content_block_rules_active
    ON character_content_block_rules(character_id, content_type, is_blocked, content_id);

CREATE INDEX IF NOT EXISTS idx_characters_account
    ON characters(account_id, delete_flag);

CREATE INDEX IF NOT EXISTS idx_account_cerashop_purchases_commodity
    ON account_cerashop_purchases(commodity_id);
