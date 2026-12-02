BEGIN IMMEDIATE;
CREATE TABLE IF NOT EXISTS gmkit_config(section TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_mails(id INTEGER PRIMARY KEY AUTOINCREMENT,
              character_id INTEGER NOT NULL REFERENCES characters(character_id),title TEXT NOT NULL,body TEXT NOT NULL,
              item_id INTEGER NOT NULL DEFAULT 0,item_name TEXT NOT NULL DEFAULT '',quantity INTEGER NOT NULL DEFAULT 0,
              gold INTEGER NOT NULL DEFAULT 0,status TEXT NOT NULL DEFAULT 'pending',created_at TEXT NOT NULL,claimed_at TEXT);

CREATE TABLE IF NOT EXISTS gmkit_native_mail_state(
              mail_id INTEGER PRIMARY KEY REFERENCES gmkit_mails(id),read_state INTEGER NOT NULL DEFAULT 1);

CREATE TABLE IF NOT EXISTS gmkit_cdks(id INTEGER PRIMARY KEY AUTOINCREMENT,code TEXT NOT NULL UNIQUE,
              name TEXT NOT NULL,points INTEGER NOT NULL,item_id INTEGER NOT NULL,item_name TEXT NOT NULL,
              quantity INTEGER NOT NULL,max_uses INTEGER NOT NULL,used INTEGER NOT NULL DEFAULT 0,
              enabled INTEGER NOT NULL DEFAULT 1,created_at TEXT NOT NULL, rewards_json TEXT);

CREATE TABLE IF NOT EXISTS gmkit_redemptions(id INTEGER PRIMARY KEY AUTOINCREMENT,
              cdk_id INTEGER NOT NULL REFERENCES gmkit_cdks(id),account_id INTEGER NOT NULL REFERENCES accounts(account_id),
              character_id INTEGER NOT NULL REFERENCES characters(character_id),created_at TEXT NOT NULL,
              UNIQUE(cdk_id,account_id));

CREATE TABLE IF NOT EXISTS gmkit_bans(id INTEGER PRIMARY KEY AUTOINCREMENT,
              account_id INTEGER NOT NULL UNIQUE REFERENCES accounts(account_id),reason TEXT NOT NULL,created_at TEXT NOT NULL, expires_at TEXT);

CREATE TABLE IF NOT EXISTS gmkit_notices(id INTEGER PRIMARY KEY AUTOINCREMENT,
              title TEXT NOT NULL,body TEXT NOT NULL,date TEXT NOT NULL,enabled INTEGER NOT NULL DEFAULT 1, sort_order INTEGER NOT NULL DEFAULT 0);

CREATE TABLE IF NOT EXISTS gmkit_channels(id INTEGER PRIMARY KEY AUTOINCREMENT,
              name TEXT NOT NULL,capacity INTEGER NOT NULL,enabled INTEGER NOT NULL DEFAULT 1);

CREATE TABLE IF NOT EXISTS gmkit_requests(id TEXT PRIMARY KEY,fingerprint TEXT NOT NULL,
              action TEXT NOT NULL,actor TEXT NOT NULL,status TEXT NOT NULL,result TEXT,created_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_audit(id INTEGER PRIMARY KEY AUTOINCREMENT,
              action TEXT NOT NULL,summary TEXT NOT NULL,actor TEXT NOT NULL,request_id TEXT NOT NULL,
              outcome TEXT NOT NULL,created_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_welfare(account_id INTEGER NOT NULL,period TEXT NOT NULL,
              points INTEGER NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(account_id,period));

CREATE TABLE IF NOT EXISTS gmkit_registrations(remote_ip TEXT NOT NULL,account_id INTEGER NOT NULL,
              created_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_announcements(
  id INTEGER PRIMARY KEY AUTOINCREMENT,content TEXT NOT NULL,color TEXT NOT NULL,
  source TEXT NOT NULL UNIQUE,created_at TEXT NOT NULL,expires_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_announcement_schedule(
  id TEXT PRIMARY KEY,document TEXT NOT NULL,position INTEGER NOT NULL,
  created_at TEXT NOT NULL,last_period TEXT NOT NULL DEFAULT '',last_run TEXT NOT NULL DEFAULT '');

CREATE TABLE IF NOT EXISTS gmkit_announcement_receipts(
  announcement_id INTEGER NOT NULL REFERENCES gmkit_announcements(id),account_id INTEGER NOT NULL,
  received_at TEXT NOT NULL,PRIMARY KEY(announcement_id,account_id));

CREATE TABLE IF NOT EXISTS gmkit_feature_credits(
  id INTEGER PRIMARY KEY,account_id INTEGER NOT NULL REFERENCES accounts(account_id),
  currency TEXT NOT NULL,kind TEXT NOT NULL,amount INTEGER NOT NULL,
  balance_before INTEGER NOT NULL,balance_after INTEGER NOT NULL,
  reference TEXT NOT NULL UNIQUE,created_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_pointsink_progress(
  account_id INTEGER PRIMARY KEY,elapsed REAL NOT NULL,last_seen REAL NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_feature_failures(
  kind TEXT NOT NULL,account_id INTEGER NOT NULL,period INTEGER NOT NULL,error TEXT NOT NULL,
  created_at TEXT NOT NULL,PRIMARY KEY(kind,account_id,period));

CREATE TABLE IF NOT EXISTS gmkit_value_credits(
  request_id TEXT PRIMARY KEY,account_id INTEGER NOT NULL,character_id INTEGER,
  currency TEXT NOT NULL,amount INTEGER NOT NULL,balance_before INTEGER NOT NULL,
  balance_after INTEGER NOT NULL,client_sync TEXT NOT NULL,created_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_account_logins(
  id INTEGER PRIMARY KEY,account_id INTEGER NOT NULL,remote_ip TEXT NOT NULL,
  machine_id TEXT NOT NULL,machine_source TEXT NOT NULL,session_id TEXT NOT NULL,
  created_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_mail_items(
  id INTEGER PRIMARY KEY AUTOINCREMENT,mail_id INTEGER NOT NULL REFERENCES gmkit_mails(id) ON DELETE CASCADE,
  position INTEGER NOT NULL,item_id INTEGER NOT NULL,quantity INTEGER NOT NULL,item_name TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending',claimed_at TEXT,UNIQUE(mail_id,position));

CREATE TABLE IF NOT EXISTS gmkit_mail_bundles(
  request_id TEXT PRIMARY KEY,fingerprint TEXT NOT NULL,mail_id INTEGER NOT NULL REFERENCES gmkit_mails(id));

CREATE TABLE IF NOT EXISTS gmkit_ban_rules(
          id INTEGER PRIMARY KEY,kind TEXT NOT NULL,value TEXT NOT NULL,account_id INTEGER,
          reason TEXT NOT NULL,created_at TEXT NOT NULL,expires_at TEXT,revoked_at TEXT,
          UNIQUE(kind,value));

CREATE TABLE IF NOT EXISTS gmkit_identity(
          account_id INTEGER PRIMARY KEY,remote_ip TEXT NOT NULL DEFAULT '',
          machine_id TEXT NOT NULL DEFAULT '',trusted_machine INTEGER NOT NULL DEFAULT 0,
          updated_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_mail_previews(
          id TEXT PRIMARY KEY,document TEXT NOT NULL,created_at TEXT NOT NULL,
          expires_at TEXT NOT NULL,task_id TEXT);

CREATE TABLE IF NOT EXISTS gmkit_tasks(
          id TEXT PRIMARY KEY,kind TEXT NOT NULL,status TEXT NOT NULL,
          result TEXT NOT NULL,created_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_op_requests(
          id TEXT PRIMARY KEY,fingerprint TEXT NOT NULL,response TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_reward_deliveries(
          redemption_id INTEGER NOT NULL,reward_index INTEGER NOT NULL,kind TEXT NOT NULL,
          mail_id INTEGER,status TEXT NOT NULL,result TEXT NOT NULL,
          PRIMARY KEY(redemption_id,reward_index));

CREATE TABLE IF NOT EXISTS gmkit_schedules(
          id INTEGER PRIMARY KEY,document TEXT NOT NULL,created_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_schedule_runs(
          id INTEGER PRIMARY KEY,schedule_id INTEGER NOT NULL,period TEXT NOT NULL,
          result TEXT NOT NULL,created_at TEXT NOT NULL,UNIQUE(schedule_id,period));

CREATE TABLE IF NOT EXISTS gmkit_registration_codes(
          code TEXT PRIMARY KEY,state TEXT NOT NULL DEFAULT 'unused',account_id INTEGER,
          created_at TEXT NOT NULL,used_at TEXT);

CREATE TABLE IF NOT EXISTS gmkit_first_role_rewards(
          account_id INTEGER PRIMARY KEY,rewards_json TEXT NOT NULL,created_at TEXT NOT NULL,
          claimed_at TEXT,character_id INTEGER,result TEXT);

CREATE TABLE IF NOT EXISTS gmkit_channel_policy(channel_id INTEGER PRIMARY KEY,enabled INTEGER NOT NULL,updated_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_patch_blobs(sha256 TEXT PRIMARY KEY, data BLOB NOT NULL, bytes INTEGER NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_patch_current(id INTEGER PRIMARY KEY CHECK(id=1), revision INTEGER NOT NULL, manifest TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_patch_receipts(request_id TEXT PRIMARY KEY, fingerprint TEXT NOT NULL, result TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_atomic_receipts(id TEXT PRIMARY KEY,action TEXT NOT NULL,fingerprint TEXT NOT NULL,response TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_mail_admin_receipts(id TEXT PRIMARY KEY,fingerprint TEXT NOT NULL,result TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_mail_admin_previews(id TEXT PRIMARY KEY,scope TEXT NOT NULL,document TEXT NOT NULL,expires REAL NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_restore_receipts(
    id TEXT PRIMARY KEY, payload_hash TEXT NOT NULL, status TEXT NOT NULL,
    result TEXT NOT NULL, created_at TEXT NOT NULL, restored_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS gmkit_operation_clock(name TEXT PRIMARY KEY,last_run REAL NOT NULL);

CREATE INDEX IF NOT EXISTS gmkit_account_logins_account ON gmkit_account_logins(account_id,id DESC);
COMMIT;

CREATE TABLE IF NOT EXISTS supervision_dungeon_runs(
        id INTEGER PRIMARY KEY, character_id INTEGER NOT NULL, account_id INTEGER NOT NULL,
        character_name TEXT NOT NULL, dungeon_id INTEGER NOT NULL, dungeon_name TEXT NOT NULL,
        difficulty INTEGER NOT NULL, cleared INTEGER NOT NULL CHECK(cleared IN (0,1)),
        rooms INTEGER NOT NULL, duration_ms INTEGER NOT NULL, ended_at INTEGER NOT NULL,
        run_key TEXT NOT NULL, exit_verified INTEGER NOT NULL DEFAULT 0 CHECK(exit_verified IN (0,1)),
        UNIQUE(character_id,run_key));

CREATE INDEX IF NOT EXISTS supervision_runs_ended
        ON supervision_dungeon_runs(ended_at DESC,id DESC);

CREATE INDEX IF NOT EXISTS supervision_runs_character
        ON supervision_dungeon_runs(character_id,id DESC);

CREATE INDEX IF NOT EXISTS supervision_runs_dungeon
        ON supervision_dungeon_runs(dungeon_id,id DESC);

CREATE TABLE IF NOT EXISTS supervision_player_reports(
        id INTEGER PRIMARY KEY, run_id INTEGER NOT NULL REFERENCES supervision_dungeon_runs(id),
        reporter_account INTEGER NOT NULL, reporter_character INTEGER NOT NULL,
        created_at INTEGER NOT NULL, fee INTEGER NOT NULL,
        status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','rejected','rewarded')),
        reviewed_at INTEGER, reviewer TEXT, reward_gold INTEGER,
        reason TEXT NOT NULL DEFAULT '',
        UNIQUE(reporter_account,run_id));

CREATE INDEX IF NOT EXISTS supervision_reports_account
        ON supervision_player_reports(reporter_account,id DESC);

CREATE TABLE IF NOT EXISTS manager_chat_records(
            id INTEGER PRIMARY KEY, created_at INTEGER NOT NULL, account_id INTEGER NOT NULL,
            character_id INTEGER NOT NULL, character_name TEXT NOT NULL, channel_id INTEGER NOT NULL,
            scope TEXT NOT NULL, message TEXT NOT NULL, peer_account_id INTEGER NOT NULL DEFAULT 0,
            peer_character_id INTEGER NOT NULL DEFAULT 0, peer_name TEXT NOT NULL DEFAULT '');

CREATE INDEX IF NOT EXISTS manager_chat_records_recent
            ON manager_chat_records(created_at DESC,id DESC);
