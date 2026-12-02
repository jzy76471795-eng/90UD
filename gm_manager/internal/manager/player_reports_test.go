package manager

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"newadmin/internal/adminapi"
)

func TestPlayerReportsReviewAtomicAndIdempotent(t *testing.T) {
	s, h, account, character := directFixture(t)
	now := time.Now().Unix()
	const confirmedAccount, rejectedAccount, rollbackAccount = 809181, 809182, 809183
	for _, target := range []int{confirmedAccount, rejectedAccount, rollbackAccount} {
		if _, err := s.store.db.Exec("INSERT INTO accounts(account_id,m_id) VALUES(?,?)", target, fmt.Sprintf("report-qa-%d", target)); err != nil {
			t.Fatal(err)
		}
	}
	rulesBefore := number(t, s.store.db, "SELECT count(*) FROM gmkit_ban_rules WHERE kind IN ('ip','machine')")
	makeReport := func(key string, target int) int64 {
		t.Helper()
		run, err := s.store.db.Exec(`INSERT INTO supervision_dungeon_runs
			(character_id,account_id,character_name,dungeon_id,dungeon_name,difficulty,cleared,rooms,
			duration_ms,ended_at,run_key,exit_verified)
			VALUES(709181,?,'被举报测试角色',120,'测试副本',2,1,5,32000,?,?,1)`, target, now-1, key)
		if err != nil {
			t.Fatal(err)
		}
		runID, err := run.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		report, err := s.store.db.Exec(`INSERT INTO supervision_player_reports
			(run_id,reporter_account,reporter_character,created_at,fee,reason) VALUES(?,?,?,?,1000000,'复核测试原因')`,
			runID, account, character, now)
		if err != nil {
			t.Fatal(err)
		}
		id, err := report.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	approveID := makeReport("gm-approve", confirmedAccount)
	rejectID := makeReport("gm-reject", rejectedAccount)
	rollbackID := makeReport("gm-rollback", rollbackAccount)
	path := func(id int64) string { return fmt.Sprintf("/manage/v1/player-reports/%d/review", id) }

	reply, err := h.Client().Get(h.URL + "/manage/v1/player-reports")
	if err != nil {
		t.Fatal(err)
	}
	reply.Body.Close()
	if reply.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", reply.StatusCode)
	}
	status, list := call(t, h, "GET", "/manage/v1/player-reports?status=pending&page_size=3", "", nil)
	if status != 200 {
		t.Fatal(status, list)
	}
	items := list["data"].(map[string]any)["items"].([]any)
	if len(items) != 3 {
		t.Fatal("missing pending reports")
	}
	row := items[0].(map[string]any)
	if row["id"] != float64(rollbackID) || row["fee"] != float64(1000000) ||
		row["duration_ms"] != float64(32000) || row["reported_character_id"] != float64(709181) || row["reported_account_id"] != float64(rollbackAccount) || row["reason"] != "复核测试原因" {
		t.Fatal("unexpected report evidence")
	}

	body := adminapi.PlayerReportReview{Decision: "approve", RewardPoints: 300}
	for i := 0; i < 2; i++ {
		status, response := call(t, h, "POST", path(approveID), "reward-key", body)
		if status != 200 {
			t.Fatal(status, response)
		}
		data := response["data"].(map[string]any)
		if data["status"] != "rewarded" || data["reward_points"] != float64(300) ||
			data["banned_account_id"] != float64(confirmedAccount) {
			t.Fatal("incomplete confirmation receipt")
		}
	}
	if status, _ := call(t, h, "POST", path(approveID), "another-reward-key", body); status != 409 {
		t.Fatal("reviewed report can be charged again", status)
	}
	if number(t, s.store.db, "SELECT cera FROM accounts WHERE account_id=?", account) != 300 ||
		number(t, s.store.db, "SELECT gold FROM character_wallets WHERE character_id=?", character) != 0 ||
		number(t, s.store.db, "SELECT count(*) FROM gmkit_value_credits WHERE request_id=? AND currency='cera' AND character_id IS NULL", fmt.Sprintf("player-report:%d", approveID)) != 1 ||
		number(t, s.store.db, "SELECT count(*) FROM manager_audit WHERE request_id='reward-key' AND module='玩家举报'") != 1 {
		t.Fatal("credit or audit was not recorded exactly once")
	}
	if number(t, s.store.db, "SELECT count(*) FROM gmkit_ban_rules WHERE kind='account' AND account_id=? AND expires_at IS NULL AND revoked_at IS NULL", confirmedAccount) != 1 ||
		number(t, s.store.db, "SELECT count(*) FROM gmkit_bans WHERE account_id=? AND expires_at IS NULL", confirmedAccount) != 1 ||
		number(t, s.store.db, "SELECT count(*) FROM gmkit_ban_rules WHERE kind IN ('ip','machine')") != rulesBefore {
		t.Fatal("confirmed review did not apply exactly the permanent account-only ban")
	}
	if number(t, s.store.db, "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name='gmkit_record_cera_update'") > 0 {
		query := fmt.Sprintf("/manage/v1/records?kind=cera&account=%d&keyword=%%2B300", account)
		status, page := call(t, h, "GET", query, "", nil)
		if status != 200 || page["data"].(map[string]any)["total"].(float64) < 1 {
			t.Fatal("report points were not captured by the canonical points ledger")
		}
	}
	launcher := &launcherService{}
	var banned *apiFailure
	if err := launcher.policy(context.Background(), s.store.db, confirmedAccount, "192.0.2.9", "test-device", false); !errors.As(err, &banned) || banned.Code != "ACCOUNT_BANNED" {
		t.Fatal("launcher login policy allowed the confirmed account")
	}
	status, list = call(t, h, "GET", "/manage/v1/player-reports?status=rewarded&page_size=1", "", nil)
	if status != 200 {
		t.Fatal(status, list)
	}
	reviewed := list["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
	if reviewed["id"] != float64(approveID) || reviewed["reward_points"] != float64(300) || reviewed["reward_gold"] != float64(0) {
		t.Fatal("points and legacy gold were not distinguished")
	}

	invalid := adminapi.PlayerReportReview{Decision: "reject", RewardPoints: 1}
	if status, _ := call(t, h, "POST", path(rejectID), "invalid-reject", invalid); status != 400 {
		t.Fatal("rejection accepted with a reward", status)
	}
	reject := adminapi.PlayerReportReview{Decision: "reject"}
	if status, b := call(t, h, "POST", path(rejectID), "reject-key", reject); status != 200 {
		t.Fatal(status, b)
	}
	status, list = call(t, h, "GET", "/manage/v1/player-reports?status=rejected&page_size=1", "", nil)
	if status != 200 || list["data"].(map[string]any)["items"].([]any)[0].(map[string]any)["id"] != float64(rejectID) {
		t.Fatal("rejection absent from status filter")
	}

	trigger := fmt.Sprintf(`CREATE TRIGGER fail_player_report_fixture BEFORE UPDATE ON supervision_player_reports
		WHEN OLD.id=%d BEGIN SELECT RAISE(ABORT,'fixture review write failure'); END`, rollbackID)
	if _, err := s.store.db.Exec(trigger); err != nil {
		t.Fatal(err)
	}
	if status, _ := call(t, h, "POST", path(rollbackID), "rollback-key", body); status != 500 {
		t.Fatal("failed report write was not reported", status)
	}
	if number(t, s.store.db, "SELECT cera FROM accounts WHERE account_id=?", account) != 300 ||
		number(t, s.store.db, "SELECT count(*) FROM supervision_player_reports WHERE id=? AND status='pending'", rollbackID) != 1 ||
		number(t, s.store.db, "SELECT count(*) FROM manager_requests WHERE request_id='rollback-key'") != 0 ||
		number(t, s.store.db, "SELECT count(*) FROM gmkit_bans WHERE account_id IN (?,?)", rejectedAccount, rollbackAccount) != 0 ||
		number(t, s.store.db, "SELECT count(*) FROM gmkit_ban_rules WHERE account_id IN (?,?)", rejectedAccount, rollbackAccount) != 0 {
		t.Fatal("failed review did not roll back or rejection applied a ban")
	}
}
