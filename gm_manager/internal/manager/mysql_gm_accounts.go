package manager

import (
	"context"
	"database/sql"
	"strings"

	"newadmin/internal/adminapi"
)

func (s *Service) readGMAccounts(ctx context.Context) ([]adminapi.Account, []adminapi.Character, error) {
	if s.mysqlGMAccounts == nil {
		return s.reader.read(ctx)
	}
	tx, err := s.mysqlGMAccounts.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	columns, err := mysqlTableColumns(ctx, tx, "accounts", "gmkit_identity", "gmkit_ban_rules", "gmkit_bans")
	if err != nil {
		return nil, nil, err
	}
	return s.reader.readFrom(ctx, tx, func(table string) map[string]bool { return columns[table] }, "BINARY")
}

func mysqlTableColumns(ctx context.Context, db launcherQuerier, tables ...string) (map[string]map[string]bool, error) {
	args := make([]any, 0, len(tables))
	placeholders := make([]string, 0, len(tables))
	for _, table := range tables {
		args = append(args, table)
		placeholders = append(placeholders, "?")
	}
	rows, err := db.QueryContext(ctx, "SELECT TABLE_NAME,COLUMN_NAME FROM INFORMATION_SCHEMA.COLUMNS "+
		"WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME IN ("+strings.Join(placeholders, ",")+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]map[string]bool)
	for rows.Next() {
		var table, column string
		if err = rows.Scan(&table, &column); err != nil {
			return nil, err
		}
		if columns[table] == nil {
			columns[table] = map[string]bool{}
		}
		columns[table][column] = true
	}
	return columns, rows.Err()
}

func (s *Service) gmAccountRecordsDatabase() *sql.DB {
	if s.mysqlGMAccounts != nil {
		return s.mysqlGMAccounts
	}
	return s.store.db
}
