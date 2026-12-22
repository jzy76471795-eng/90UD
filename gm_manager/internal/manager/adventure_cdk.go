package manager

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
)

const adventureAdvancedReward = "adventure_advanced"
const adventureAdvancedCertificate = 490705043

func (c Config) adventureSeasonWindow() (time.Time, time.Time, error) {
	var zero time.Time
	if c.AdventureSeasonStart == "" && c.AdventureSeasonEnd == "" {
		return zero, zero, nil
	}
	start, startErr := time.Parse(time.RFC3339, c.AdventureSeasonStart)
	end, endErr := time.Parse(time.RFC3339, c.AdventureSeasonEnd)
	shanghai := time.FixedZone("Asia/Shanghai", 8*3600)
	atReset := func(t time.Time) bool {
		local := t.In(shanghai)
		return local.Hour() == 6 && local.Minute() == 0 && local.Second() == 0 && local.Nanosecond() == 0
	}
	if startErr != nil || endErr != nil || start.Unix() <= 0 || !end.After(start) || !atReset(start) || !atReset(end) {
		return zero, zero, fmt.Errorf("探险记赛季开始和结束时间须为有效的北京时间 06:00")
	}
	return start, end, nil
}

func (c Config) activeAdventureSeason(now time.Time) int64 {
	start, end, err := c.adventureSeasonWindow()
	if err != nil || start.IsZero() || now.Before(start) || !now.Before(end) {
		return 0
	}
	return start.Unix()
}

func (l *launcherService) activateAdventureCDK(ctx context.Context, tx *sql.Tx, reward launcherReward, account, character int, mysqlBackend bool) (int64, error) {
	now := time.Now()
	if l.manager.config.activeAdventureSeason(now) != reward.SeasonStart {
		return 0, fail(409, "CDK_UNAVAILABLE", "探险记专用 CDK 仅在对应赛季开放期间可用")
	}
	if err := registerAdventureEntitlement(ctx, tx, reward.SeasonStart, account, now.Unix(), mysqlBackend); err != nil {
		return 0, err
	}
	return launcherSendMail(ctx, tx, character, "阿拉德探险记", "高级探险家资格已激活，本赛季内账号共享。", 0, "", 0, 0)
}

func registerAdventureEntitlement(ctx context.Context, tx *sql.Tx, seasonStart int64, account int, purchasedAt int64, mysqlBackend bool) error {
	const insert = `INSERT INTO adventure_cn_advanced_entitlements
		(activity_start,account_id,commodity_id,purchased_at) VALUES(?,?,?,?)`
	if mysqlBackend {
		// MySQL DDL implicitly commits. This shared entitlement table is
		// created by the migration before opening the redemption path.
		_, err := tx.ExecContext(ctx, insert, seasonStart, account, adventureAdvancedCertificate, purchasedAt)
		var duplicate *mysql.MySQLError
		if errors.As(err, &duplicate) && duplicate.Number == 1062 {
			return fail(409, "CDK_ALREADY_REDEEMED", "当前账号已拥有本赛季的高级探险家资格")
		}
		return err
	}
	// Match the game repository schema so a fresh database works before any
	// character has opened the Explorer panel.
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS adventure_cn_advanced_entitlements (
		activity_start INTEGER NOT NULL,
		account_id INTEGER NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
		commodity_id INTEGER NOT NULL CHECK(commodity_id IN (490705043,490705044)),
		purchased_at INTEGER NOT NULL,
		PRIMARY KEY(activity_start, account_id))`)
	if err != nil {
		return err
	}
	activation, err := tx.ExecContext(ctx, insert+" ON CONFLICT(activity_start,account_id) DO NOTHING", seasonStart, account, adventureAdvancedCertificate, purchasedAt)
	if err != nil {
		return err
	}
	changed, err := activation.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return fail(409, "CDK_ALREADY_REDEEMED", "当前账号已拥有本赛季的高级探险家资格")
	}
	return nil
}
