package manager

import (
	"context"
	"database/sql"
	"strings"

	"newadmin/internal/adminapi"
)

func (source recordCleanupSource) checkMySQL(ctx context.Context, tx *sql.Tx) error {
	var standalone bool
	err := tx.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND ENGINE='InnoDB')
		AND EXISTS(SELECT 1 FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA=DATABASE()
			AND TABLE_NAME=? AND COLUMN_NAME=? AND DATA_TYPE IN ('tinyint','smallint','mediumint','int','bigint')
			AND COLUMN_KEY='PRI')
		AND (SELECT COUNT(*) FROM INFORMATION_SCHEMA.KEY_COLUMN_USAGE WHERE TABLE_SCHEMA=DATABASE()
			AND TABLE_NAME=? AND CONSTRAINT_NAME='PRIMARY')=1
		AND NOT EXISTS(SELECT 1 FROM INFORMATION_SCHEMA.TRIGGERS WHERE EVENT_OBJECT_SCHEMA=DATABASE() AND EVENT_OBJECT_TABLE=?)
		AND NOT EXISTS(SELECT 1 FROM INFORMATION_SCHEMA.KEY_COLUMN_USAGE WHERE REFERENCED_TABLE_SCHEMA=DATABASE()
			AND REFERENCED_TABLE_NAME=?)`, source.table, source.table, source.id, source.table, source.table, source.table).Scan(&standalone)
	if err != nil || !standalone {
		return fail(409, "cleanup_schema_changed", "流水表结构不可确认或与其他数据关联，未清理")
	}
	return nil
}

func (source recordCleanupSource) previewMySQL(ctx context.Context, tx *sql.Tx, cutoff string, target *adminapi.RecordCleanupTarget) error {
	if err := source.checkMySQL(ctx, tx); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX("+source.id+"),0) FROM "+source.table).Scan(&target.MaxID); err != nil {
		return recordQueryError(err)
	}
	count, err := source.scanMySQL(ctx, tx, cutoff, target.MaxID, false)
	target.Count = count
	return err
}

func (source recordCleanupSource) scanMySQL(ctx context.Context, tx *sql.Tx, cutoff string, maxID int64, discard bool) (int64, error) {
	const batch = 512
	var total, lastID int64
	first := true
	for {
		query := "SELECT " + source.id + ",created_at FROM " + source.table + " WHERE " + source.id + "<=?"
		args := []any{maxID}
		// A legacy table can contain a manually allocated zero or negative key.
		if !first {
			query += " AND " + source.id + ">?"
			args = append(args, lastID)
		}
		first = false
		rows, err := tx.QueryContext(ctx, query+" ORDER BY "+source.id+" LIMIT ?", append(args, batch)...)
		if err != nil {
			return 0, recordQueryError(err)
		}
		var seen int
		keys := make([]any, 0, batch)
		for rows.Next() {
			var stamp string
			if err := rows.Scan(&lastID, &stamp); err != nil {
				rows.Close()
				return 0, recordQueryError(err)
			}
			seen++
			at, ok := recordTime(stamp)
			if !ok {
				rows.Close()
				return 0, fail(409, "cleanup_record_time_invalid", "流水中有无法识别的时间，未清理")
			}
			if at.UTC().Format(recordStampLayout) < cutoff {
				keys = append(keys, lastID)
			}
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return 0, recordQueryError(err)
		}
		if discard && len(keys) > 0 {
			query := "DELETE FROM " + source.table + " WHERE " + source.id + " IN (?" + strings.Repeat(",?", len(keys)-1) + ")"
			deleted, err := tx.ExecContext(ctx, query, keys...)
			if err != nil {
				return 0, recordQueryError(err)
			}
			count, err := deleted.RowsAffected()
			if err != nil {
				return 0, recordQueryError(err)
			}
			if count != int64(len(keys)) {
				return 0, fail(409, "cleanup_preview_changed", "清理范围已变化，本次未删除记录，请重新预览")
			}
		}
		total += int64(len(keys))
		if seen < batch {
			return total, nil
		}
	}
}

func executeMySQLRecordCleanup(ctx context.Context, tx *sql.Tx, sources []recordCleanupSource, cutoff string, body adminapi.RecordCleanupRequest) (adminapi.RecordCleanupResult, error) {
	result := adminapi.RecordCleanupResult{Before: body.Plan.Before, BackupSHA256: body.BackupSHA256}
	for i, source := range sources {
		target := body.Plan.Targets[i]
		if err := source.checkMySQL(ctx, tx); err != nil {
			return result, err
		}
		count, err := source.scanMySQL(ctx, tx, cutoff, target.MaxID, true)
		if err != nil {
			return result, err
		}
		if count != target.Count {
			return result, fail(409, "cleanup_preview_changed", "清理范围已变化，本次未删除记录，请重新预览")
		}
		result.Deleted = append(result.Deleted, target)
	}
	return result, nil
}
