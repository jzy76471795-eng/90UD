package manager

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"newadmin/internal/adminapi"
)

func playerReportColumns(ctx context.Context, tx *sql.Tx, mysql bool) (reason, awards bool, err error) {
	if mysql {
		columns, err := mysqlTableColumns(ctx, tx, "supervision_player_reports", "supervision_dungeon_runs", "gmkit_value_credits")
		if err != nil {
			return false, false, err
		}
		if columns["supervision_player_reports"]["id"] && columns["supervision_dungeon_runs"]["id"] {
			return columns["supervision_player_reports"]["reason"], columns["gmkit_value_credits"]["request_id"], nil
		}
	} else {
		var count int
		err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('supervision_player_reports','supervision_dungeon_runs')").Scan(&count)
		if err != nil {
			return false, false, err
		}
		if count == 2 {
			var reasonColumn, awardsTable int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('supervision_player_reports') WHERE name='reason'").Scan(&reasonColumn); err != nil {
				return false, false, err
			}
			err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='gmkit_value_credits'").Scan(&awardsTable)
			return reasonColumn != 0, awardsTable != 0, err
		}
	}
	return false, false, fail(503, "player_reports_unavailable", "当前游戏库尚未启用玩家举报")
}

func (s *Service) playerReports(w http.ResponseWriter, r *http.Request) {
	page, size, err := pageParams(r)
	if err != nil {
		writeError(w, err, "")
		return
	}
	status := r.URL.Query().Get("status")
	switch status {
	case "":
		status = "pending"
	case "pending", "all", "rejected", "rewarded":
	default:
		writeError(w, fail(400, "invalid_report_status", "举报状态筛选无效"), "")
		return
	}
	result, err := s.readPlayerReports(r.Context(), status, page, size)
	if err != nil {
		writeError(w, err, "")
		return
	}
	write(w, 200, adminapi.Envelope{OK: true, Data: result})
}

func (s *Service) readPlayerReports(ctx context.Context, status string, page, size int) (adminapi.Page[adminapi.PlayerReport], error) {
	result := adminapi.Page[adminapi.PlayerReport]{Items: []adminapi.PlayerReport{}, Page: page, PageSize: size}
	mysql := s.config.usesMySQL()
	db := s.store.db
	if !mysql {
		var err error
		db, err = s.reader.open()
		if err != nil {
			return result, err
		}
		defer db.Close()
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	hasReason, hasAwards, err := playerReportColumns(ctx, tx, mysql)
	if err != nil {
		return result, err
	}

	const reports = ` FROM supervision_player_reports p
		JOIN supervision_dungeon_runs d ON d.id=p.run_id`
	var params []any
	var where string
	if status != "all" {
		where = " WHERE p.status=?"
		params = []any{status}
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*)"+reports+where, params...).Scan(&result.Total); err != nil {
		return result, err
	}
	result.Page = min(page, max(1, (result.Total+size-1)/size))
	reason := "''"
	if hasReason {
		reason = "p.reason"
	}
	points, awards := "0", ""
	if hasAwards {
		key := "'player-report:'||p.id"
		if mysql {
			key = "CONCAT('player-report:',p.id)"
		}
		points = "COALESCE(award.amount,0)"
		awards = " LEFT JOIN gmkit_value_credits award ON award.request_id=" + key + " AND award.currency='cera' AND award.account_id=p.reporter_account"
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.id,p.run_id,p.reporter_character,COALESCE(c.name,''),
		d.account_id,d.character_id,d.character_name,d.dungeon_id,d.dungeon_name,d.difficulty,d.cleared,d.exit_verified,
		d.rooms,CASE WHEN d.exit_verified=1 THEN d.duration_ms ELSE 0 END,
		d.ended_at,p.created_at,p.status,`+reason+`,p.fee,COALESCE(p.reviewed_at,0),COALESCE(p.reviewer,''),COALESCE(p.reward_gold,0),`+points+
		reports+" LEFT JOIN characters c ON c.character_id=p.reporter_character AND c.account_id=p.reporter_account"+awards+
		where+" ORDER BY p.id DESC LIMIT ? OFFSET ?", append(params, size, (result.Page-1)*size)...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var report adminapi.PlayerReport
		var ended, submitted, reviewed int64
		if err := rows.Scan(&report.ID, &report.RunID, &report.ReporterCharacterID, &report.ReporterName,
			&report.ReportedAccountID, &report.ReportedCharacterID, &report.ReportedName, &report.DungeonID, &report.DungeonName,
			&report.Difficulty, &report.Cleared, &report.ExitVerified, &report.Rooms, &report.DurationMS,
			&ended, &submitted, &report.Status, &report.Reason, &report.Fee, &reviewed, &report.Reviewer, &report.RewardGold, &report.RewardPoints); err != nil {
			return result, err
		}
		report.EndedAt, report.SubmittedAt = time.Unix(ended, 0).UTC(), time.Unix(submitted, 0).UTC()
		if reviewed != 0 {
			at := time.Unix(reviewed, 0).UTC()
			report.ReviewedAt = &at
		}
		result.Items = append(result.Items, report)
	}
	return result, rows.Err()
}

func (s *Service) reviewPlayerReport(w http.ResponseWriter, r *http.Request) {
	requestID := r.Header.Get("Idempotency-Key")
	if !s.config.DirectDatabase {
		writeError(w, fail(503, "player_reports_read_only", "玩家举报列表可读，复核需要后台配置游戏库写入"), requestID)
		return
	}
	reportID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || reportID < 1 {
		writeError(w, fail(400, "invalid_report_id", "举报编号无效"), requestID)
		return
	}
	var body adminapi.PlayerReportReview
	if err := decode(w, r, &body); err != nil {
		writeError(w, err, requestID)
		return
	}
	action, next := "player_reports.reject", "rejected"
	if body.Decision == "approve" {
		action, next = "player_reports.approve", "rewarded"
		if body.RewardPoints < 1 || body.RewardPoints > adminapi.MaxPlayerReportRewardPoints {
			writeError(w, fail(400, "invalid_report_reward", "请输入有效的奖励点券数量"), requestID)
			return
		}
	} else if body.Decision != "reject" || body.RewardPoints != 0 {
		writeError(w, fail(400, "invalid_report_decision", "请选择有效的复核结果"), requestID)
		return
	}

	reportNumber := strconv.FormatInt(reportID, 10)
	ctx := r.Context()
	mysql := s.config.usesMySQL()
	s.mutateGameData(w, r, body, "玩家举报", action, reportNumber, func(tx *sql.Tx) (any, error) {
		if _, _, err := playerReportColumns(ctx, tx, mysql); err != nil {
			return nil, err
		}
		var reporter, reportedAccount int
		var status string
		err := tx.QueryRowContext(ctx, `SELECT p.reporter_account,d.account_id,p.status
			FROM supervision_player_reports p JOIN supervision_dungeon_runs d ON d.id=p.run_id
			WHERE p.id=?`, reportID).Scan(&reporter, &reportedAccount, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fail(404, "report_not_found", "举报记录不存在")
		}
		if err != nil {
			return nil, err
		}
		if status != "pending" {
			return nil, fail(409, "report_already_reviewed", "此举报已复核，请刷新记录")
		}
		result := adminapi.PlayerReportReviewResult{ID: reportID, Status: next, RewardPoints: body.RewardPoints}
		if body.Decision == "approve" {
			var accountID int
			err := tx.QueryRowContext(ctx, "SELECT account_id FROM accounts WHERE account_id=? AND account_id<>?", reportedAccount, reporter).Scan(&accountID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fail(409, "reported_account_unavailable", "被举报账号不可用，复核未提交")
			}
			if err != nil {
				return nil, err
			}
			if _, err := directCreditForBackend(ctx, tx, directTarget{account: reporter}, "cera", body.RewardPoints, "player-report:"+reportNumber, mysql); err != nil {
				return nil, err
			}
			if err := directBanAccountForBackend(ctx, tx, accountID, "玩家举报核实 #"+reportNumber, mysql); err != nil {
				return nil, err
			}
			result.BannedAccountID = accountID
		}

		changed, err := tx.ExecContext(ctx, "UPDATE supervision_player_reports SET status=?,reviewed_at=?,reviewer=? WHERE id=? AND status='pending'", next, time.Now().Unix(), "administrator", reportID)
		if err != nil {
			return nil, err
		}
		n, err := changed.RowsAffected()
		if err != nil {
			return nil, err
		}
		if n != 1 {
			return nil, fail(409, "report_already_reviewed", "此举报已复核，请刷新记录")
		}
		return result, nil
	})
}
