package manager

import (
	"cmp"
	"container/heap"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"newadmin/internal/adminapi"
)

type mysqlRecordFilter struct {
	kind, direction, account, keyword string
	from, to                          time.Time
	page, size                        int
}

type mysqlRankedRecord struct {
	adminapi.Record
	counterpartyAccount, counterpartyCharacter int64
	sourceOrder, key                           int64
}

func compareMySQLRecords(a, b mysqlRankedRecord) int {
	if byTime := b.At.Compare(a.At); byTime != 0 {
		return byTime
	}
	if bySource := cmp.Compare(a.sourceOrder, b.sourceOrder); bySource != 0 {
		return bySource
	}
	return cmp.Compare(b.key, a.key)
}

// Keep the newest requested prefix of a streamed snapshot. Count every match
// without retaining the entire history for a first-page request.
type mysqlRecordHeap []mysqlRankedRecord

func (h mysqlRecordHeap) Len() int           { return len(h) }
func (h mysqlRecordHeap) Less(i, j int) bool { return compareMySQLRecords(h[i], h[j]) > 0 }
func (h mysqlRecordHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *mysqlRecordHeap) Push(row any)      { *h = append(*h, row.(mysqlRankedRecord)) }
func (h *mysqlRecordHeap) Pop() any {
	last := len(*h) - 1
	row := (*h)[last]
	(*h)[last] = mysqlRankedRecord{}
	*h = (*h)[:last]
	return row
}

func mysqlRecordSources(kind string, columns map[string]map[string]bool) []recordSQLSource {
	var sources []recordSQLSource
	if (kind == "all" || kind == "mail") && columns["gmkit_mails"]["id"] {
		sources = append(sources, mysqlMailRecordSources(columns)...)
	}
	if (kind == "all" || kind == "cera") && columns["gmkit_cera_ledger"]["id"] {
		sources = append(sources, recordSource("gmkit_cera_ledger r LEFT JOIN accounts a ON a.account_id=r.account_id WHERE r.cera_delta<>0",
			"点券实际余额变动", 2, map[string]string{
				"stamp": "r.created_at", "kind": "'点券进出'", "account": "COALESCE(a.m_id,'')", "account_id": "r.account_id",
				"direction": "CASE WHEN r.cera_delta<0 THEN '支出' ELSE '收入' END",
				"content":   "CONCAT(IF(r.cera_delta>0,'+',''),r.cera_delta,'（',r.cera_before,' → ',r.cera_after,'）')",
				"result":    "'余额已变动'", "sort_key": "r.id",
			}))
	}
	if (kind == "all" || kind == "scene") && columns["supervision_dungeon_runs"]["id"] {
		exitVerified := "0"
		if columns["supervision_dungeon_runs"]["exit_verified"] {
			exitVerified = "r.exit_verified"
		}
		difficulty := "CASE r.difficulty WHEN 0 THEN '普通' WHEN 1 THEN '冒险' WHEN 2 THEN '勇士' WHEN 3 THEN '王者' WHEN 4 THEN '地狱' ELSE CONCAT('难度 ',r.difficulty) END"
		sources = append(sources, recordSource("supervision_dungeon_runs r LEFT JOIN accounts a ON a.account_id=r.account_id",
			"刷图逐局出图记录", 3, map[string]string{
				"stamp": "r.ended_at", "kind": "'刷图记录'", "account": "COALESCE(a.m_id,'')", "account_id": "r.account_id",
				"character": "COALESCE(r.character_name,'')", "character_id": "r.character_id",
				"place":    "CONCAT(r.dungeon_name,' / '," + difficulty + ")",
				"content":  "CONCAT('房间 ',r.rooms,' / 地图 ID ',r.dungeon_id)",
				"result":   "CASE WHEN r.cleared=0 THEN '未通关' WHEN " + exitVerified + "=1 THEN '已通关' ELSE '通关未核验' END",
				"clear_ms": "CASE WHEN r.cleared<>0 AND " + exitVerified + "=1 THEN r.duration_ms ELSE 0 END",
				"sort_key": "r.id",
			}))
	}
	if (kind == "all" || kind == "chat") && columns["manager_chat_records"]["id"] {
		channel := `CASE r.scope WHEN 'town' THEN '城镇' WHEN 'dungeon_self' THEN '副本' WHEN 'whisper' THEN '私聊'
			WHEN 'raid' THEN '团本' WHEN 'raid_notice' THEN '团本公告' ELSE '队伍' END`
		sources = append(sources, recordSource("manager_chat_records r LEFT JOIN accounts a ON a.account_id=r.account_id",
			"新版启用后接收的游戏聊天", 4, map[string]string{
				"stamp": "r.created_at", "kind": "'聊天记录'", "account": "COALESCE(a.m_id,'')", "account_id": "r.account_id",
				"character": "COALESCE(r.character_name,'')", "character_id": "r.character_id",
				"peer": "COALESCE(r.peer_name,'')", "peer_account_id": "r.peer_account_id", "peer_character_id": "r.peer_character_id",
				"place": "CONCAT(" + channel + ",' / 频道 ',r.channel_id)", "content": "COALESCE(r.message,'')",
				"result": "'已受理'", "sort_key": "r.id",
			}))
	}
	return sources
}

func mysqlMailRecordSources(columns map[string]map[string]bool) []recordSQLSource {
	fields := columns["gmkit_mails"]
	parts := []string{"'邮件编号 #'", "m.id"}
	if fields["gold"] {
		parts = append(parts, "IF(m.gold>0,CONCAT(' / ',m.gold,' 金币'),'')")
	}
	if fields["item_id"] && fields["quantity"] {
		parts = append(parts, "IF(m.item_id>0 AND m.quantity>0,CONCAT(' / 物品 ',m.item_id,' × ',m.quantity),'')")
	}
	if columns["gmkit_mail_items"]["mail_id"] {
		parts = append(parts, "COALESCE((SELECT CONCAT(' / ',COUNT(*),' 个物品附件') FROM gmkit_mail_items i WHERE i.mail_id=m.id HAVING COUNT(*)>0),'')")
	}
	place := "CONCAT(" + strings.Join(parts, ",") + ")"
	status := `CASE m.status WHEN 'pending' THEN '待领取' WHEN 'unread' THEN '未读' WHEN 'claimed' THEN '已领取'
		WHEN 'deleted' THEN '已删除' ELSE COALESCE(m.status,'') END`
	if fields["claimed_at"] {
		status = "CONCAT(" + status + ",IF(m.status='claimed' AND COALESCE(m.claimed_at,'')<>'',CONCAT(' / 领取时间 ',m.claimed_at),''))"
	}
	content := "CONCAT(COALESCE(m.title,''),' / ',COALESCE(m.body,''))"
	from := "gmkit_mails m LEFT JOIN characters c ON c.character_id=m.character_id LEFT JOIN accounts a ON a.account_id=c.account_id"
	receive := map[string]string{
		"stamp": "m.created_at", "kind": "'邮件收发'", "account": "COALESCE(a.m_id,'')", "account_id": "COALESCE(c.account_id,0)",
		"character": "COALESCE(c.name,'')", "character_id": "m.character_id", "direction": "'接收'",
		"content": content, "peer": "'发件方未记录'", "place": place, "result": status, "sort_key": "m.id",
	}
	const note = "邮件发送与收件状态"
	if !columns["gmkit_player_mails"]["mail_id"] {
		return []recordSQLSource{recordSource(from, note, 0, receive)}
	}
	receive["peer"] = "CASE WHEN pm.mail_id IS NULL THEN '发件方未记录' ELSE COALESCE(pm.sender_name,'') END"
	receive["peer_account_id"], receive["peer_character_id"] = "COALESCE(sender.account_id,0)", "COALESCE(pm.sender_character_id,0)"
	receiver := recordSource(from+" LEFT JOIN gmkit_player_mails pm ON pm.mail_id=m.id LEFT JOIN characters sender ON sender.character_id=pm.sender_character_id", note, 0, receive)
	sender := recordSource("gmkit_player_mails pm JOIN gmkit_mails m ON m.id=pm.mail_id LEFT JOIN characters sender ON sender.character_id=pm.sender_character_id LEFT JOIN accounts a ON a.account_id=sender.account_id LEFT JOIN characters c ON c.character_id=m.character_id", note, 1, map[string]string{
		"stamp": "m.created_at", "kind": "'邮件收发'", "account": "COALESCE(a.m_id,'')", "account_id": "COALESCE(sender.account_id,0)",
		"character": "COALESCE(pm.sender_name,'')", "character_id": "pm.sender_character_id", "direction": "'发送'",
		"content": content, "peer": "COALESCE(c.name,'')", "peer_account_id": "COALESCE(c.account_id,0)",
		"peer_character_id": "m.character_id", "place": place, "result": status, "sort_key": "m.id",
	})
	return []recordSQLSource{receiver, sender}
}

func (f mysqlRecordFilter) matches(row mysqlRankedRecord, accountID int64) bool {
	if f.direction != "" && f.direction != row.Direction {
		return false
	}
	if accountID > 0 {
		if accountID != int64(row.AccountID) && accountID != int64(row.CharacterID) &&
			accountID != row.counterpartyAccount && accountID != row.counterpartyCharacter {
			return false
		}
	} else if !keywordMatch(f.account, row.Account, row.Character, row.Peer) {
		return false
	}
	return keywordMatch(f.keyword, row.Content, row.Place, row.Peer, row.Result)
}

func (s *Service) mysqlRecordPage(ctx context.Context, filter mysqlRecordFilter) (adminapi.Page[adminapi.Record], error) {
	var page adminapi.Page[adminapi.Record]
	tx, err := s.mysqlGMAccounts.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return page, recordQueryError(err)
	}
	defer tx.Rollback()
	columns, err := mysqlTableColumns(ctx, tx, "gmkit_mails", "gmkit_mail_items", "gmkit_player_mails", "gmkit_cera_ledger", "supervision_dungeon_runs", "manager_chat_records")
	if err != nil {
		return page, recordQueryError(err)
	}
	sources := mysqlRecordSources(filter.kind, columns)
	if len(sources) == 0 {
		return page, fail(501, "record_not_collected", "当前游戏库尚无该类记录来源")
	}
	accountID, parseErr := strconv.ParseInt(filter.account, 10, 64)
	if parseErr != nil {
		accountID = 0
	}
	start := (filter.page - 1) * filter.size
	newest := mysqlRecordHeap{}
	notes := []string{}
	total := 0
	for _, source := range sources {
		if !slices.Contains(notes, source.note) {
			notes = append(notes, source.note)
		}
		err = readMySQLRecordSource(ctx, tx, source, filter, accountID, func(row mysqlRankedRecord) {
			total++
			if newest.Len() < start+filter.size {
				heap.Push(&newest, row)
			} else if compareMySQLRecords(row, newest[0]) < 0 {
				newest[0] = row
				heap.Fix(&newest, 0)
			}
		})
		if err != nil {
			return page, recordQueryError(err)
		}
	}
	slices.SortFunc(newest, compareMySQLRecords)
	items := make([]adminapi.Record, 0, filter.size)
	for _, row := range newest[min(start, newest.Len()):] {
		items = append(items, row.Record)
	}
	return adminapi.Page[adminapi.Record]{Items: items, Total: total, Page: filter.page, PageSize: filter.size,
		Source: strings.Join(notes, "；") + "；MySQL；筛选后分页，无历史条数截断；仅覆盖已有记录"}, nil
}

func readMySQLRecordSource(ctx context.Context, tx *sql.Tx, source recordSQLSource, filter mysqlRecordFilter, accountID int64, add func(mysqlRankedRecord)) error {
	rows, err := tx.QueryContext(ctx, source.query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var row mysqlRankedRecord
		var stamp sql.NullString
		if err = rows.Scan(&stamp, &row.Kind, &row.Account, &row.AccountID, &row.Character, &row.CharacterID, &row.Direction,
			&row.Content, &row.Place, &row.Result, &row.Peer, &row.counterpartyAccount, &row.counterpartyCharacter,
			&row.ClearMS, &row.sourceOrder, &row.key); err != nil {
			return err
		}
		row.Account, row.Character, row.Peer = dbText([]byte(row.Account)), dbText([]byte(row.Character)), dbText([]byte(row.Peer))
		row.Content, row.Place, row.Result = dbText([]byte(row.Content)), dbText([]byte(row.Place)), dbText([]byte(row.Result))
		if !filter.matches(row, accountID) {
			continue
		}
		var valid bool
		if row.sourceOrder == 3 || row.sourceOrder == 4 {
			seconds, parseErr := strconv.ParseInt(stamp.String, 10, 64)
			row.At = time.Unix(seconds, 0).UTC()
			valid = parseErr == nil && row.At.Year() >= 1 && row.At.Year() <= 9999
		} else {
			row.At, valid = recordTime(stamp.String)
		}
		if !valid {
			return fmt.Errorf("GM_RECORD_TIME_INVALID")
		}
		if !filter.from.IsZero() && row.At.Before(filter.from) || !filter.to.IsZero() && row.At.After(filter.to) {
			continue
		}
		add(row)
	}
	return rows.Err()
}
