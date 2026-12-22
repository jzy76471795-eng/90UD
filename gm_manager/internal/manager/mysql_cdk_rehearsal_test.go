package manager

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

type mySQLCDKTestResult struct {
	account, character int
	id                 string
	value              any
	err                error
}

type mySQLCDKTestState struct {
	points, quota, redemptions, credits, mails, nativeMails, deliveries, receipts, audit, gold int64
}

func mysqlCDKFixture(t *testing.T, ctx context.Context, schema string) (*sql.DB, *launcherService) {
	t.Helper()
	if os.Getenv("USDOF_GO_MYSQL_CDK_QA") != "1" {
		t.Skip("requires a dedicated loopback CDK rehearsal fixture")
	}
	if !regexp.MustCompile(`^us90_rehearsal_go_cdk_(adv_)?[a-f0-9]{8}$`).MatchString(schema) {
		t.Fatal("refusing to use a non-rehearsal schema")
	}
	db, err := openMySQLDatabase(ctx, mySQLConnectionConfig{
		Address: "127.0.0.1:13306", Database: schema, User: os.Getenv("USDOF_GO_MYSQL_QA_USER"),
		PasswordEnv: "USDOF_GO_MYSQL_QA_PASSWORD", TLSMode: "disabled",
	})
	if err != nil {
		t.Fatalf("cannot connect to the CDK rehearsal schema: %T", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, _ := newTestService(t)
	launcher := newLauncherService(s, nil, "localhost")
	launcher.mysqlCDK = db
	return db, launcher
}

func redeemMySQLCDKFixture(ctx context.Context, launcher *launcherService, code, id string, account, character int) mySQLCDKTestResult {
	request := httptest.NewRequest("POST", "/launcher/v1/cdk/redeem", strings.NewReader(jsonText(map[string]any{
		"code": code, "character_id": character, "request_id": id,
	})))
	request.Header.Set("Content-Type", "application/json")
	value, err := launcher.redeemWithRefresh(ctx, request, account, false)
	return mySQLCDKTestResult{account: account, character: character, id: id, value: value, err: err}
}

func mysqlCDKError(err error, expected string) bool {
	var failure *apiFailure
	return errors.As(err, &failure) && failure.Code == expected
}

func mysqlCDKState(t *testing.T, ctx context.Context, db *sql.DB) mySQLCDKTestState {
	t.Helper()
	var state mySQLCDKTestState
	err := db.QueryRowContext(ctx, `SELECT (SELECT SUM(cera) FROM accounts),(SELECT SUM(used) FROM gmkit_cdks),
(SELECT COUNT(*) FROM gmkit_redemptions),(SELECT COUNT(*) FROM gmkit_value_credits),
(SELECT COUNT(*) FROM gmkit_mails),(SELECT COUNT(*) FROM gmkit_native_mail_state),
(SELECT COUNT(*) FROM gmkit_reward_deliveries),(SELECT COUNT(*) FROM gmkit_atomic_receipts),
(SELECT COUNT(*) FROM gmkit_audit),(SELECT COALESCE(SUM(gold),0) FROM gmkit_mails)`).Scan(
		&state.points, &state.quota, &state.redemptions, &state.credits, &state.mails, &state.nativeMails,
		&state.deliveries, &state.receipts, &state.audit, &state.gold)
	if err != nil {
		t.Fatalf("cannot read the CDK fixture state: %T", err)
	}
	return state
}

func TestMySQLQAOrdinaryCDKCompetitionAndRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	db, launcher := mysqlCDKFixture(t, ctx, os.Getenv("USDOF_GO_MYSQL_CDK_SCHEMA"))
	before := mysqlCDKState(t, ctx, db)
	if before != (mySQLCDKTestState{points: 300}) {
		t.Fatal("unexpected initial ordinary CDK fixture state")
	}
	wrong := redeemMySQLCDKFixture(ctx, launcher, "QARACEONE", strings.Repeat("0", 32), 101, 1002)
	if !mysqlCDKError(wrong.err, "CHARACTER_FORBIDDEN") || mysqlCDKState(t, ctx, db) != before {
		t.Fatal("a request for another account's character was not rejected without writes")
	}

	owner, ownerID := mySQLQAConnection(t, ctx, db)
	defer owner.Close()
	hold, err := owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("cannot start the competitive CDK write gate: %T", err)
	}
	defer hold.Rollback()
	if err = lockMySQLQAWriteGate(ctx, hold); err != nil {
		t.Fatalf("cannot hold the competitive CDK write gate: %T", err)
	}
	results := make(chan mySQLCDKTestResult, 2)
	go func() {
		results <- redeemMySQLCDKFixture(ctx, launcher, "QARACEONE", strings.Repeat("1", 32), 101, 1001)
	}()
	go func() {
		results <- redeemMySQLCDKFixture(ctx, launcher, "QARACEONE", strings.Repeat("2", 32), 102, 1002)
	}()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var pending int
		if err = db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT w.REQUESTING_THREAD_ID)
FROM performance_schema.data_lock_waits w JOIN performance_schema.threads th ON th.THREAD_ID=w.BLOCKING_THREAD_ID
WHERE th.PROCESSLIST_ID=?`, ownerID).Scan(&pending); err != nil {
			t.Fatalf("cannot observe competing CDK transactions: %T", err)
		}
		if pending == 2 {
			break
		}
		select {
		case got := <-results:
			t.Fatalf("a CDK transaction finished before the gate was released: %T", got.err)
		case <-deadline.C:
			t.Fatal("InnoDB did not report both CDK transactions waiting for the gate")
		case <-ticker.C:
		}
	}
	if err = hold.Commit(); err != nil {
		t.Fatalf("cannot release the competitive CDK write gate: %T", err)
	}
	var winner, loser mySQLCDKTestResult
	for i := 0; i < 2; i++ {
		select {
		case got := <-results:
			if got.err == nil {
				winner = got
			} else {
				loser = got
			}
		case <-ctx.Done():
			t.Fatal("the competing CDK transactions did not finish")
		}
	}
	if winner.account == 0 || loser.account == 0 || !mysqlCDKError(loser.err, "CDK_UNAVAILABLE") {
		t.Fatal("the final shared CDK use did not award exactly one account")
	}
	allocated := mysqlCDKState(t, ctx, db)
	if allocated != (mySQLCDKTestState{points: 307, quota: 1, redemptions: 1, credits: 1,
		mails: 1, nativeMails: 1, deliveries: 2, receipts: 1, audit: 1, gold: 20}) {
		t.Fatal("quota, balance, mail, reward deliveries, receipt and audit disagreed after the race")
	}
	var links int
	err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM gmkit_redemptions r
JOIN gmkit_value_credits v ON v.account_id=r.account_id AND v.character_id=r.character_id
JOIN gmkit_reward_deliveries d ON d.redemption_id=r.id AND d.kind='gold'
JOIN gmkit_mails m ON m.id=d.mail_id AND m.character_id=r.character_id
JOIN gmkit_native_mail_state n ON n.mail_id=m.id
JOIN gmkit_atomic_receipts rec ON v.request_id=CONCAT(rec.id,':points')
JOIN gmkit_audit a ON a.request_id=rec.id
WHERE r.account_id=? AND r.character_id=? AND m.gold=20 AND n.read_state=1`, winner.account, winner.character).Scan(&links)
	if err != nil || links != 1 {
		t.Fatal("the winning character's award did not have exactly one correctly linked write chain")
	}

	replay := redeemMySQLCDKFixture(ctx, launcher, "QARACEONE", winner.id, winner.account, winner.character)
	if replay.err != nil || jsonText(replay.value) != jsonText(winner.value) || mysqlCDKState(t, ctx, db) != allocated {
		t.Fatal("the existing receipt was not returned without side effects")
	}
	conflict := redeemMySQLCDKFixture(ctx, launcher, "QARACEONE", winner.id, loser.account, loser.character)
	if !mysqlCDKError(conflict.err, "CDK_REJECTED") || mysqlCDKState(t, ctx, db) != allocated {
		t.Fatal("an existing request ID was reused with a different owner")
	}
	duplicate := redeemMySQLCDKFixture(ctx, launcher, "QARACEONE", strings.Repeat("3", 32), winner.account, winner.character)
	if !mysqlCDKError(duplicate.err, "CDK_ALREADY_REDEEMED") || mysqlCDKState(t, ctx, db) != allocated {
		t.Fatal("the same account redeemed the same code under a new request ID")
	}

	for _, scenario := range []struct {
		code, id, constraint, addConstraint, dropConstraint string
		points, gold                                        int64
	}{
		{"QAMAILROLLBACK", strings.Repeat("4", 32), "qa_block_award_mail",
			"ALTER TABLE gmkit_mails ADD CONSTRAINT qa_block_award_mail CHECK(gold <> 33)",
			"ALTER TABLE gmkit_mails DROP CHECK qa_block_award_mail", 11, 33},
		{"QAAUDITROLLBACK", strings.Repeat("5", 32), "qa_block_award_audit",
			"ALTER TABLE gmkit_audit ADD CONSTRAINT qa_block_award_audit CHECK(request_id <> 'launcher-cdk-55555555555555555555555555555555')",
			"ALTER TABLE gmkit_audit DROP CHECK qa_block_award_audit", 13, 47},
	} {
		before = mysqlCDKState(t, ctx, db)
		if _, err = db.ExecContext(ctx, scenario.addConstraint); err != nil {
			t.Fatalf("cannot install %s: %T", scenario.constraint, err)
		}
		failed := redeemMySQLCDKFixture(ctx, launcher, scenario.code, scenario.id, loser.account, loser.character)
		var mysqlErr *mysql.MySQLError
		if !errors.As(failed.err, &mysqlErr) || mysqlErr.Number != 3819 || mysqlCDKState(t, ctx, db) != before {
			t.Fatalf("%s did not roll back every ordinary CDK write", scenario.constraint)
		}
		if _, err = db.ExecContext(ctx, scenario.dropConstraint); err != nil {
			t.Fatalf("cannot remove %s: %T", scenario.constraint, err)
		}
		retry := redeemMySQLCDKFixture(ctx, launcher, scenario.code, scenario.id, loser.account, loser.character)
		want := mySQLCDKTestState{points: before.points + scenario.points, quota: before.quota + 1,
			redemptions: before.redemptions + 1, credits: before.credits + 1, mails: before.mails + 1,
			nativeMails: before.nativeMails + 1, deliveries: before.deliveries + 2, receipts: before.receipts + 1,
			audit: before.audit + 1, gold: before.gold + scenario.gold}
		if retry.err != nil || mysqlCDKState(t, ctx, db) != want {
			t.Fatalf("%s could not retry the original request atomically: %T", scenario.constraint, retry.err)
		}
	}
	verifyMySQLCDKLegacyOverflowAndItems(t, ctx, db, launcher, loser.account, loser.character)
	t.Log("Go MySQL ordinary CDK: final-use competition, receipt replay, ownership, mail and audit rollback, old pending receipts, overflow and item delivery passed")
}

func verifyMySQLCDKLegacyOverflowAndItems(t *testing.T, ctx context.Context, db *sql.DB, launcher *launcherService, account, character int) {
	t.Helper()
	logicalState := mysqlCDKState(t, ctx, db)
	legacyID := strings.Repeat("a", 32)
	if _, err := db.ExecContext(ctx, "INSERT INTO gmkit_requests(id) VALUES(?)", "launcher-cdk-"+legacyID); err != nil {
		t.Fatalf("cannot seed a legacy request: %T", err)
	}
	legacy := redeemMySQLCDKFixture(ctx, launcher, "QAOVERFLOW", legacyID, account, character)
	if !mysqlCDKError(legacy.err, "CDK_REJECTED") || mysqlCDKState(t, ctx, db) != logicalState {
		t.Fatal("a pending legacy request was silently reissued")
	}
	prior := number(t, db, "SELECT cera FROM accounts WHERE account_id=?", account)
	if _, err := db.ExecContext(ctx, "UPDATE accounts SET cera=99999999 WHERE account_id=?", account); err != nil {
		t.Fatalf("cannot set the isolated wallet limit fixture: %T", err)
	}
	limitState := mysqlCDKState(t, ctx, db)
	overflow := redeemMySQLCDKFixture(ctx, launcher, "QAOVERFLOW", strings.Repeat("b", 32), account, character)
	if !mysqlCDKError(overflow.err, "balance_limit") || mysqlCDKState(t, ctx, db) != limitState {
		t.Fatal("an overflowing CDK wallet was changed")
	}
	if _, err := db.ExecContext(ctx, "UPDATE accounts SET cera=? WHERE account_id=?", prior, account); err != nil {
		t.Fatalf("cannot restore the isolated wallet fixture: %T", err)
	}

	metadataCalls := bindCDKMetadataFixture(t, launcher)
	itemID := strings.Repeat("c", 32)
	item := redeemMySQLCDKFixture(ctx, launcher, "QAITEM", itemID, account, character)
	if item.err != nil {
		t.Fatalf("prepared item delivery failed: %T", item.err)
	}
	itemState := mysqlCDKState(t, ctx, db)
	want := logicalState
	want.quota++
	want.redemptions++
	want.mails += 2
	want.nativeMails += 2
	want.deliveries += 2
	want.receipts++
	want.audit++
	if itemState != want || number(t, db, "SELECT COUNT(*) FROM gmkit_mails WHERE character_id=? AND item_id=4242 AND item_name='Fixture item' AND quantity=1", character) != 2 {
		t.Fatal("the prepared item quantity and its two mail records were not preserved")
	}
	replay := redeemMySQLCDKFixture(ctx, launcher, "QAITEM", itemID, account, character)
	if replay.err != nil || jsonText(replay.value) != jsonText(item.value) || metadataCalls.Load() != 1 || mysqlCDKState(t, ctx, db) != itemState {
		t.Fatal("item receipt replay repeated native metadata preparation or delivery")
	}
}

func bindCDKMetadataFixture(t *testing.T, launcher *launcherService) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	const fixtureToken = "isolated-cdk-test-control"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/launcher/prepare_rewards" || r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			t.Error("unexpected game metadata request")
			http.Error(w, "fixture rejected request", http.StatusBadRequest)
			return
		}
		var request struct{ Rewards []launcherReward }
		if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Rewards) != 1 || request.Rewards[0].ItemID != 4242 || request.Rewards[0].Quantity != 2 {
			t.Error("item metadata fixture did not receive the original quantity")
			http.Error(w, "fixture rejected reward", http.StatusBadRequest)
			return
		}
		calls.Add(1)
		item := launcherReward{Kind: "item", ItemID: 4242, ItemName: "Fixture item", Quantity: 1}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": []launcherReward{item, item}})
	}))
	t.Cleanup(server.Close)
	_, portText, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := filepath.Join(t.TempDir(), "cdk-metadata-fixture.json")
	if err = os.WriteFile(endpoint, []byte(jsonText(map[string]any{"api_version": 1, "host": "127.0.0.1", "port": port, "token": fixtureToken})), 0600); err != nil {
		t.Fatal(err)
	}
	launcher.manager.config.ControlEndpointFile = endpoint
	launcher.manager.game.client = server.Client()
	return &calls
}

func TestSQLiteCDKPreparedEquipmentSplit(t *testing.T) {
	s, _, account, character := directFixture(t)
	launcher := newLauncherService(s, nil, "localhost")
	calls := bindCDKMetadataFixture(t, launcher)
	if _, err := s.store.db.Exec(`INSERT INTO gmkit_cdks(code,name,points,item_id,item_name,quantity,max_uses,created_at,rewards_json)
VALUES('QASQLITESPLIT','SQLite equipment split',0,0,'',0,1,CURRENT_TIMESTAMP,?)`, `[{"kind":"item","itemId":4242,"quantity":2}]`); err != nil {
		t.Fatal(err)
	}
	query := "SELECT COUNT(*) FROM gmkit_mails WHERE character_id=? AND item_id=4242 AND item_name='Fixture item' AND quantity=1"
	before := number(t, s.store.db, query, character)
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	requestID := strings.Repeat("e", 32)
	first := redeemMySQLCDKFixture(ctx, launcher, "QASQLITESPLIT", requestID, account, character)
	replay := redeemMySQLCDKFixture(ctx, launcher, "QASQLITESPLIT", requestID, account, character)
	if first.err != nil || replay.err != nil || jsonText(first.value) != jsonText(replay.value) || calls.Load() != 1 ||
		number(t, s.store.db, query, character) != before+2 {
		t.Fatal("SQLite did not preserve the split equipment quantity and idempotent replay")
	}
}

func TestMySQLQAAdvancedCDKEntitlementAndRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	db, launcher := mysqlCDKFixture(t, ctx, os.Getenv("USDOF_GO_MYSQL_CDK_ADVANCED_SCHEMA"))
	season, err := strconv.ParseInt(os.Getenv("USDOF_GO_MYSQL_CDK_SEASON_START"), 10, 64)
	if err != nil || season <= 0 {
		t.Fatal("expected the selected synthetic season")
	}
	start := time.Unix(season, 0).UTC()
	launcher.manager.config.AdventureSeasonStart = start.Format(time.RFC3339)
	launcher.manager.config.AdventureSeasonEnd = start.Add(4 * 24 * time.Hour).Format(time.RFC3339)
	if launcher.manager.config.activeAdventureSeason(time.Now()) != season {
		t.Fatal("the synthetic season is not active")
	}
	before := mysqlCDKState(t, ctx, db)
	outOfSeason := redeemMySQLCDKFixture(ctx, launcher, "QAADVEXPIRED", strings.Repeat("6", 32), 101, 1001)
	if !mysqlCDKError(outOfSeason.err, "CDK_UNAVAILABLE") || mysqlCDKState(t, ctx, db) != before {
		t.Fatal("an advanced CDK from another season changed the database")
	}

	first := redeemMySQLCDKFixture(ctx, launcher, "QAADVFIRST", strings.Repeat("7", 32), 101, 1001)
	if first.err != nil || first.value.(map[string]any)["result"].(map[string]any)["adventureAdvanced"] != true {
		t.Fatalf("advanced Explorer redemption did not report activation: %T", first.err)
	}
	state := mysqlCDKState(t, ctx, db)
	if state != (mySQLCDKTestState{points: 300, quota: 1, redemptions: 1, mails: 1, nativeMails: 1, deliveries: 1, receipts: 1, audit: 1}) {
		t.Fatal("the advanced entitlement, notice and redemption did not commit together")
	}
	if count := number(t, db, "SELECT COUNT(*) FROM adventure_cn_advanced_entitlements WHERE activity_start=? AND account_id=101 AND commodity_id=?", season, adventureAdvancedCertificate); count != 1 {
		t.Fatal("missing advanced Explorer entitlement")
	}
	replay := redeemMySQLCDKFixture(ctx, launcher, "QAADVFIRST", first.id, 101, 1001)
	if replay.err != nil || jsonText(replay.value) != jsonText(first.value) || mysqlCDKState(t, ctx, db) != state {
		t.Fatal("the advanced CDK receipt did not replay without changing the database")
	}
	duplicate := redeemMySQLCDKFixture(ctx, launcher, "QAADVDUP", strings.Repeat("8", 32), 101, 1001)
	if !mysqlCDKError(duplicate.err, "CDK_ALREADY_REDEEMED") || mysqlCDKState(t, ctx, db) != state {
		t.Fatal("a second code granted the same season entitlement to the same account")
	}

	if _, err = db.ExecContext(ctx, "ALTER TABLE gmkit_mails ADD CONSTRAINT qa_block_adventure_notice CHECK(character_id<>1002)"); err != nil {
		t.Fatalf("cannot install the synthetic advanced notice failure: %T", err)
	}
	failingID := strings.Repeat("9", 32)
	failed := redeemMySQLCDKFixture(ctx, launcher, "QAADVFAULT", failingID, 102, 1002)
	var mysqlErr *mysql.MySQLError
	if !errors.As(failed.err, &mysqlErr) || mysqlErr.Number != 3819 || mysqlCDKState(t, ctx, db) != state {
		t.Fatal("advanced notice failure did not roll back the redemption")
	}
	if count := number(t, db, "SELECT COUNT(*) FROM adventure_cn_advanced_entitlements WHERE account_id=102"); count != 0 {
		t.Fatal("advanced Explorer entitlement survived the failed mail transaction")
	}
	if _, err = db.ExecContext(ctx, "ALTER TABLE gmkit_mails DROP CHECK qa_block_adventure_notice"); err != nil {
		t.Fatalf("cannot remove the synthetic advanced notice failure: %T", err)
	}
	retry := redeemMySQLCDKFixture(ctx, launcher, "QAADVFAULT", failingID, 102, 1002)
	if retry.err != nil || mysqlCDKState(t, ctx, db) != (mySQLCDKTestState{points: 300, quota: 2, redemptions: 2, mails: 2, nativeMails: 2, deliveries: 2, receipts: 2, audit: 2}) {
		t.Fatalf("same request did not commit after the advanced notice failure was removed: %T", retry.err)
	}
	if count := number(t, db, "SELECT COUNT(*) FROM adventure_cn_advanced_entitlements WHERE activity_start=? AND commodity_id=?", season, adventureAdvancedCertificate); count != 2 {
		t.Fatal("the retried advanced entitlement did not persist")
	}
	t.Log("Go MySQL advanced CDK: active season, different-code duplicate, receipt replay, notice failure and entitlement rollback passed")
}
