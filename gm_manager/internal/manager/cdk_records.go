package manager

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"newadmin/internal/adminapi"
)

func (s *Service) cdkRedemptionPage(ctx context.Context, filter mysqlRecordFilter) (adminapi.Page[adminapi.Record], error) {
	page := adminapi.Page[adminapi.Record]{
		Items: []adminapi.Record{}, Page: filter.page, PageSize: filter.size,
		Source: "游戏库 CDK 兑换凭据；奖励列为兑换码当前方案",
	}
	var db *sql.DB
	var err error
	if s.mysqlGMAccounts != nil {
		db = s.mysqlGMAccounts
	} else {
		db, err = s.reader.open()
		if err != nil {
			return page, err
		}
		defer db.Close()
	}
	columns := map[string]bool{}
	if s.mysqlGMAccounts != nil {
		all, err := mysqlTableColumns(ctx, db, "gmkit_cdks")
		if err != nil {
			return page, recordQueryError(err)
		}
		columns = all["gmkit_cdks"]
	} else {
		columns = sqlColumns(ctx, db, "gmkit_cdks")
	}
	reward := "''"
	if columns["rewards_json"] {
		reward = "COALESCE(d.rewards_json,'')"
	}
	// The player-facing history also orders by redemption ID. Keeping the
	// account ID from the receipt preserves old redemptions after character deletion.
	rows, err := db.QueryContext(ctx, `SELECT r.created_at,r.account_id,r.character_id,
		COALESCE(a.m_id,''),COALESCE(c.name,''),COALESCE(d.name,''),COALESCE(d.code,''),
		COALESCE(d.points,0),COALESCE(d.item_id,0),COALESCE(d.quantity,0),`+reward+`
		FROM gmkit_redemptions r
		LEFT JOIN accounts a ON a.account_id=r.account_id
		LEFT JOIN characters c ON c.character_id=r.character_id AND c.account_id=r.account_id
		LEFT JOIN gmkit_cdks d ON d.id=r.cdk_id
		ORDER BY r.id DESC`)
	if err != nil {
		return page, recordQueryError(err)
	}
	defer rows.Close()

	accountID, _ := strconv.ParseInt(filter.account, 10, 64)
	offset := int64(filter.page-1) * int64(filter.size)
	for rows.Next() {
		row := adminapi.Record{Kind: "CDK兑换", Direction: "兑换", Result: "已兑换"}
		var created string
		var scheme launcherCDK
		if err = rows.Scan(&created, &row.AccountID, &row.CharacterID, &row.Account, &row.Character, &row.Name, &row.Code,
			&scheme.points, &scheme.itemID, &scheme.quantity, &scheme.raw); err != nil {
			return page, recordQueryError(err)
		}
		row.Account, row.Character, row.Name = dbText([]byte(row.Account)), dbText([]byte(row.Character)), dbText([]byte(row.Name))
		if !cdkRedemptionMatches(filter, row, accountID) {
			continue
		}
		var valid bool
		if row.At, valid = recordTime(created); !valid {
			return page, recordQueryError(fmt.Errorf("GM_RECORD_TIME_INVALID"))
		}
		if !filter.from.IsZero() && row.At.Before(filter.from) || !filter.to.IsZero() && row.At.After(filter.to) {
			continue
		}
		if int64(page.Total) >= offset && len(page.Items) < filter.size {
			if row.Code != "" {
				row.Reward = cdkRecordReward(scheme)
			}
			page.Items = append(page.Items, row)
		}
		page.Total++
	}
	if err = rows.Err(); err != nil {
		return page, recordQueryError(err)
	}
	return page, nil
}

func cdkRedemptionMatches(filter mysqlRecordFilter, row adminapi.Record, accountID int64) bool {
	if filter.direction != "" && filter.direction != row.Direction {
		return false
	}
	if accountID > 0 {
		if accountID != int64(row.AccountID) && accountID != int64(row.CharacterID) {
			return false
		}
	} else if !keywordMatch(filter.account, row.Account, row.Character) {
		return false
	}
	return keywordMatch(filter.keyword, row.Name, row.Code)
}

func cdkRecordReward(scheme launcherCDK) *adminapi.Reward {
	// The oldest codes stored the scheme only in scalar columns.
	scheme.raw = strings.TrimSpace(scheme.raw)
	if scheme.raw == "[]" {
		scheme.raw = ""
	}
	rewards, err := scheme.rewards()
	if err != nil {
		return nil
	}
	out := &adminapi.Reward{Items: []adminapi.Item{}}
	for _, reward := range rewards {
		switch reward.Kind {
		case "points":
			out.Points += reward.Amount
		case "gold":
			out.Gold += reward.Amount
		case "item":
			out.Items = append(out.Items, adminapi.Item{ID: reward.ItemID, Quantity: reward.Quantity})
		default:
			// The old desktop has no field for an advanced Explorer entitlement.
			return nil
		}
	}
	return out
}
