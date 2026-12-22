package manager

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite"
	"newadmin/internal/adminapi"
)

const recordStampLayout = "2006-01-02T15:04:05.000000000Z"

func recordSQLText(value driver.Value) string {
	switch v := value.(type) {
	case nil:
		return ""
	case []byte:
		return dbText(v)
	case string:
		return dbText([]byte(v))
	default:
		return fmt.Sprint(v)
	}
}
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("gm_record_text_v1", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		return recordSQLText(args[0]), nil
	})
	sqlite.MustRegisterDeterministicScalarFunction("gm_record_stamp_v1", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		at, ok := recordTime(recordSQLText(args[0]))
		if !ok {
			return nil, fmt.Errorf("GM_RECORD_TIME_INVALID")
		}
		return at.UTC().Format(recordStampLayout), nil
	})
	sqlite.MustRegisterDeterministicScalarFunction("gm_record_match_v1", 3, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if keywordMatch(recordSQLText(args[0]), recordSQLText(args[1]), recordSQLText(args[2])) {
			return int64(1), nil
		}
		return int64(0), nil
	})
}

type recordSQLSource struct{ query, note string }

var recordSQLFields = []string{
	"stamp", "kind", "account", "account_id", "character", "character_id", "direction",
	"content", "place", "result", "peer", "peer_account_id", "peer_character_id",
	"clear_ms", "source_order", "sort_key",
}

func recordSource(from, note string, order int, fields map[string]string) recordSQLSource {
	defaults := map[string]string{
		"account_id": "0", "character_id": "0", "peer_account_id": "0", "peer_character_id": "0",
		"clear_ms": "0", "source_order": strconv.Itoa(order), "sort_key": "0",
	}
	for key, value := range fields {
		defaults[key] = value
	}
	columns := make([]string, 0, len(recordSQLFields))
	for _, name := range recordSQLFields {
		expression, ok := defaults[name]
		if !ok {
			expression = "''"
		}
		columns = append(columns, expression+" AS `"+name+"`")
	}
	return recordSQLSource{query: "SELECT " + strings.Join(columns, ",") + " FROM " + from, note: note}
}

func recordText(expression string) string { return "gm_record_text_v1(" + expression + ")" }

func mailRecordSources(ctx context.Context, db *sql.DB) []recordSQLSource {
	columns := sqlColumns(ctx, db, "gmkit_mails")
	if !columns["id"] {
		return nil
	}
	peer := "'发件方未记录'"
	attached := "'邮件编号 #'||m.id"
	if columns["gold"] {
		attached += "||CASE WHEN m.gold>0 THEN printf(' / %d 金币',m.gold) ELSE '' END"
	}
	if columns["item_id"] && columns["quantity"] {
		attached += "||CASE WHEN m.item_id>0 AND m.quantity>0 THEN printf(' / 物品 %d × %d',m.item_id,m.quantity) ELSE '' END"
	}
	if sqlColumns(ctx, db, "gmkit_mail_items")["mail_id"] {
		attached += "||CASE WHEN EXISTS(SELECT 1 FROM gmkit_mail_items i WHERE i.mail_id=m.id) THEN printf(' / %d 个物品附件',(SELECT count(*) FROM gmkit_mail_items i WHERE i.mail_id=m.id)) ELSE '' END"
	}
	status := `CASE m.status WHEN 'pending' THEN '待领取' WHEN 'unread' THEN '未读'
		WHEN 'claimed' THEN '已领取' WHEN 'deleted' THEN '已删除' ELSE ` + recordText("m.status") + " END"
	if columns["claimed_at"] {
		status += "||CASE WHEN m.status='claimed' AND COALESCE(m.claimed_at,'')<>'' THEN ' / 领取时间 '||m.claimed_at ELSE '' END"
	}
	from := "gmkit_mails m LEFT JOIN characters c ON c.character_id=m.character_id LEFT JOIN accounts a ON a.account_id=c.account_id"
	hasSender := sqlColumns(ctx, db, "gmkit_player_mails")["mail_id"]
	if hasSender {
		from += " LEFT JOIN gmkit_player_mails pm ON pm.mail_id=m.id LEFT JOIN characters sender ON sender.character_id=pm.sender_character_id"
		peer = "CASE WHEN pm.mail_id IS NULL THEN '发件方未记录' ELSE " + recordText("pm.sender_name") + " END"
	}
	content := recordText("m.title") + "||' / '||" + recordText("m.body")
	receive := map[string]string{
		"stamp": "m.created_at", "kind": "'邮件收发'", "account": recordText("a.m_id"),
		"account_id": "COALESCE(c.account_id,0)", "character": recordText("c.name"), "character_id": "m.character_id",
		"direction": "'接收'", "content": content, "peer": peer, "place": attached, "result": status, "sort_key": "m.id",
	}
	note := "邮件发送与收件状态"
	if hasSender {
		receive["peer_account_id"], receive["peer_character_id"] = "COALESCE(sender.account_id,0)", "COALESCE(pm.sender_character_id,0)"
	}
	sources := []recordSQLSource{recordSource(from, note, 0, receive)}
	if hasSender {
		send := map[string]string{
			"stamp": "m.created_at", "kind": "'邮件收发'", "account": recordText("a.m_id"),
			"account_id": "COALESCE(sender.account_id,0)", "character": recordText("pm.sender_name"), "character_id": "pm.sender_character_id",
			"direction": "'发送'", "content": content, "peer": recordText("c.name"), "peer_account_id": "COALESCE(c.account_id,0)",
			"peer_character_id": "m.character_id", "place": attached, "result": status, "sort_key": "m.id",
		}
		from := "gmkit_player_mails pm JOIN gmkit_mails m ON m.id=pm.mail_id LEFT JOIN characters sender ON sender.character_id=pm.sender_character_id LEFT JOIN accounts a ON a.account_id=sender.account_id LEFT JOIN characters c ON c.character_id=m.character_id"
		sources = append(sources, recordSource(from, note, 1, send))
	}
	return sources
}

func (s *Service) recordSources(ctx context.Context, db *sql.DB, kind string) ([]recordSQLSource, error) {
	var sources []recordSQLSource
	account := recordText("a.m_id")
	if kind == "all" || kind == "mail" {
		sources = append(sources, mailRecordSources(ctx, db)...)
	}
	if (kind == "all" || kind == "cera") && sqlColumns(ctx, db, "gmkit_cera_ledger")["id"] {
		from := "gmkit_cera_ledger r LEFT JOIN accounts a ON a.account_id=r.account_id WHERE r.cera_delta<>0"
		sources = append(sources, recordSource(from, "点券实际余额变动", 2, map[string]string{
			"stamp": "r.created_at", "kind": "'点券进出'", "account": account, "account_id": "r.account_id",
			"direction": "CASE WHEN r.cera_delta<0 THEN '支出' ELSE '收入' END",
			"content":   "printf('%+d（%d → %d）',r.cera_delta,r.cera_before,r.cera_after)", "result": "'余额已变动'", "sort_key": "r.id",
		}))
	}
	if (kind == "all" || kind == "scene") && sqlColumns(ctx, db, "supervision_dungeon_runs")["id"] {
		exitVerified := "0"
		if sqlColumns(ctx, db, "supervision_dungeon_runs")["exit_verified"] {
			exitVerified = "r.exit_verified"
		}
		difficulty := "CASE r.difficulty WHEN 0 THEN '普通' WHEN 1 THEN '冒险' WHEN 2 THEN '勇士' WHEN 3 THEN '王者' WHEN 4 THEN '地狱' ELSE printf('难度 %d',r.difficulty) END"
		from := "supervision_dungeon_runs r LEFT JOIN accounts a ON a.account_id=r.account_id"
		sources = append(sources, recordSource(from, "刷图逐局出图记录", 3, map[string]string{
			"stamp": "datetime(r.ended_at,'unixepoch')", "kind": "'刷图记录'", "account": account, "account_id": "r.account_id",
			"character": recordText("r.character_name"), "character_id": "r.character_id",
			"place":    recordText("r.dungeon_name") + "||' / '||" + difficulty,
			"content":  "printf('房间 %d / 地图 ID %d',r.rooms,r.dungeon_id)",
			"result":   "CASE WHEN r.cleared=0 THEN '未通关' WHEN " + exitVerified + "=1 THEN '已通关' ELSE '通关未核验' END",
			"clear_ms": "CASE WHEN " + exitVerified + "=1 THEN r.duration_ms ELSE 0 END", "sort_key": "r.id",
		}))
	}
	if (kind == "all" || kind == "chat") && sqlColumns(ctx, db, "manager_chat_records")["id"] {
		from := "manager_chat_records r LEFT JOIN accounts a ON a.account_id=r.account_id"
		channel := `CASE r.scope WHEN 'town' THEN '城镇' WHEN 'dungeon_self' THEN '副本' WHEN 'whisper' THEN '私聊'
			WHEN 'raid' THEN '团本' WHEN 'raid_notice' THEN '团本公告' ELSE '队伍' END`
		sources = append(sources, recordSource(from, "新版启用后接收的游戏聊天", 4, map[string]string{
			"stamp": "datetime(r.created_at,'unixepoch')", "kind": "'聊天记录'", "account": account, "account_id": "r.account_id",
			"character": recordText("r.character_name"), "character_id": "r.character_id",
			"peer": recordText("r.peer_name"), "peer_account_id": "r.peer_account_id", "peer_character_id": "r.peer_character_id",
			"place": channel + "||printf(' / 频道 %d',r.channel_id)", "content": recordText("r.message"), "result": "'已受理'", "sort_key": "r.id",
		}))
	}
	if len(sources) == 0 {
		return nil, fail(501, "record_not_collected", "当前游戏库尚无该类记录来源")
	}
	return sources, nil
}

func recordQueryError(err error) error {
	if strings.Contains(err.Error(), "GM_RECORD_TIME_INVALID") {
		return fail(503, "record_time_invalid", "记录含无效时间，未返回可能误导的结果")
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fail(503, "record_query_timeout", "记录查询超时或已取消，请缩小筛选范围后重试")
	}
	return fail(503, "record_schema_mismatch", "记录来源结构不匹配或读取失败")
}
func (s *Service) records(w http.ResponseWriter, r *http.Request) {
	p, size, err := pageParams(r)
	if err != nil {
		writeError(w, err, "")
		return
	}
	from, to, err := queryTimes(r)
	if err != nil {
		writeError(w, err, "")
		return
	}
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		kind = "all"
	}
	switch kind {
	case "cdk":
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		q := r.URL.Query()
		page, err := s.cdkRedemptionPage(ctx, mysqlRecordFilter{
			from: from, to: to, page: p, size: size, direction: q.Get("direction"),
			account: strings.TrimSpace(q.Get("account")), keyword: strings.TrimSpace(q.Get("keyword")),
		})
		if err != nil {
			writeError(w, err, "")
			return
		}
		write(w, 200, adminapi.Envelope{OK: true, Data: page})
		return
	case "all", "mail", "cera", "scene", "chat":
	default:
		writeError(w, fail(400, "unknown_record", "记录类型无效"), "")
		return
	}
	if s.mysqlGMAccounts != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		page, e := s.mysqlRecordPage(ctx, mysqlRecordFilter{
			kind: kind, from: from, to: to, page: p, size: size, direction: r.URL.Query().Get("direction"),
			account: strings.TrimSpace(r.URL.Query().Get("account")), keyword: strings.TrimSpace(r.URL.Query().Get("keyword")),
		})
		if e != nil {
			writeError(w, e, "")
			return
		}
		write(w, 200, adminapi.Envelope{OK: true, Data: page})
		return
	}
	db, err := s.reader.open()
	if err != nil {
		writeError(w, err, "")
		return
	}
	defer db.Close()
	sources, err := s.recordSources(r.Context(), db, kind)
	if err != nil {
		writeError(w, err, "")
		return
	}
	parts := make([]string, 0, len(sources))
	notes := []string{}
	seen := map[string]bool{}
	for _, source := range sources {
		parts = append(parts, source.query)
		if !seen[source.note] {
			notes = append(notes, source.note)
			seen[source.note] = true
		}
	}
	where := []string{"1=1"}
	args := []any{}
	q := r.URL.Query()
	if !from.IsZero() {
		where = append(where, "gm_record_stamp_v1(stamp)>=?")
		args = append(args, from.UTC().Format(recordStampLayout))
	}
	if !to.IsZero() {
		where = append(where, "gm_record_stamp_v1(stamp)<=?")
		args = append(args, to.UTC().Format(recordStampLayout))
	}
	if direction := q.Get("direction"); direction != "" {
		where = append(where, "direction=?")
		args = append(args, direction)
	}
	if identity := strings.TrimSpace(q.Get("account")); identity != "" {
		if id, err := strconv.ParseInt(identity, 10, 64); err == nil && id > 0 {
			where = append(where, "(account_id=? OR character_id=? OR peer_account_id=? OR peer_character_id=?)")
			args = append(args, id, id, id, id)
		} else {
			where = append(where, "(gm_record_match_v1(?,account,character)=1 OR gm_record_match_v1(?,peer,'')=1)")
			args = append(args, identity, identity)
		}
	}
	if keyword := q.Get("keyword"); strings.TrimSpace(keyword) != "" {
		where = append(where, "(gm_record_match_v1(?,content,place)=1 OR gm_record_match_v1(?,peer,result)=1)")
		args = append(args, keyword, keyword)
	}
	cte := "WITH records AS (" + strings.Join(parts, " UNION ALL ") + "),filtered AS (SELECT * FROM records WHERE " + strings.Join(where, " AND ") + ") "
	// The reader connection is opened with mode=ro. One snapshot keeps count and page consistent.
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, recordQueryError(err), "")
		return
	}
	defer tx.Rollback()
	var total int
	if err = tx.QueryRowContext(r.Context(), cte+"SELECT COUNT(*) FROM filtered", args...).Scan(&total); err != nil {
		writeError(w, recordQueryError(err), "")
		return
	}
	pageArgs := append(append([]any{}, args...), size, int64(p-1)*int64(size))
	query := cte + "SELECT stamp,kind,account,account_id,character,character_id,direction,content,place,result,peer,clear_ms FROM filtered ORDER BY gm_record_stamp_v1(stamp) DESC,source_order ASC,sort_key DESC LIMIT ? OFFSET ?"
	rows, err := tx.QueryContext(r.Context(), query, pageArgs...)
	if err != nil {
		writeError(w, recordQueryError(err), "")
		return
	}
	items := []adminapi.Record{}
	for rows.Next() {
		var record adminapi.Record
		var stamp string
		if err = rows.Scan(&stamp, &record.Kind, &record.Account, &record.AccountID, &record.Character, &record.CharacterID,
			&record.Direction, &record.Content, &record.Place, &record.Result, &record.Peer, &record.ClearMS); err != nil {
			break
		}
		var ok bool
		record.At, ok = recordTime(stamp)
		if !ok {
			err = fmt.Errorf("GM_RECORD_TIME_INVALID")
			break
		}
		items = append(items, record)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		writeError(w, recordQueryError(err), "")
		return
	}
	page := adminapi.Page[adminapi.Record]{Items: items, Total: total, Page: p, PageSize: size, Source: strings.Join(notes, "；") + "；筛选后分页，无历史条数截断；仅覆盖已有记录"}
	write(w, 200, adminapi.Envelope{OK: true, Data: page})
}
