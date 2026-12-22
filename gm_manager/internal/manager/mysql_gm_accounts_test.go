package manager

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
	"newadmin/internal/adminapi"
)

const gmActionRoute = "/manage/v1/actions"
const gmPreviewRoute = "/manage/v1/preview"
const gmAccountRoute = "/manage/v1/accounts"
const gmCharacterRoute = "/manage/v1/characters"
const gmAuditRoute = "/manage/v1/audit"
const gmReceiptRoute = "/manage/v1/receipts/"

func TestMySQLQAGMAccountActionsAndLauncher(t *testing.T) {
	if os.Getenv("USDOF_GO_MYSQL_GM_ACCOUNTS_QA") != "1" {
		t.Skip("run the dedicated loopback GM accounts and Python control fixture")
	}
	schema, endpoint := os.Getenv("USDOF_GO_MYSQL_GM_ACCOUNTS_SCHEMA"), os.Getenv("USDOF_GO_MYSQL_ACCOUNTS_CONTROL")
	suffix := strings.TrimPrefix(schema, "us90_rehearsal_go_gm_account_")
	if suffix == schema || !launcherHex(suffix, 8) || !filepath.IsAbs(endpoint) {
		t.Fatal("must specify the private GM accounts schema and control endpoint")
	}
	db, err := openMySQLDatabase(context.Background(), mySQLConnectionConfig{
		Address: "127.0.0.1:13306", Database: schema, User: os.Getenv("USDOF_GO_MYSQL_QA_USER"),
		PasswordEnv: "USDOF_GO_MYSQL_QA_PASSWORD", TLSMode: "disabled",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	service, _ := newTestService(t)
	service.config.DirectDatabase = true
	service.config.ControlEndpointFile = endpoint
	service.game.endpointFile = endpoint
	service.mysqlGMAccounts = db
	gm := httptest.NewTLSServer(service.Handler())
	t.Cleanup(gm.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	launcher := newLauncherService(service, key, "127.0.0.1")
	launcher.mysqlAccounts = db
	player := httptest.NewTLSServer(launcher)
	t.Cleanup(player.Close)

	gmCall := func(method, route, requestID string, body any, want int, wantError string) map[string]any {
		t.Helper()
		status, result := call(t, gm, method, route, requestID, body)
		code := ""
		if failure, ok := result["error"].(map[string]any); ok {
			code, _ = failure["code"].(string)
		}
		if status != want || code != wantError {
			t.Fatalf("GM %s %s = %d %s, want %d %s", method, route, status, code, want, wantError)
		}
		value, _ := result["data"].(map[string]any)
		return value
	}
	playerCall := func(method, route, token string, body any, want int, wantCode string) mysqlAccountHTTPResponse {
		t.Helper()
		status, bodyOut, err := mysqlAccountHTTP(t, player, player.Client(), method, route, token, body)
		if status != want || bodyOut.Error.Code != wantCode || err != nil {
			t.Fatalf("player %s %s = %d %s (%T), want %d %s", method, route, status, bodyOut.Error.Code, err, want, wantCode)
		}
		return bodyOut
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(sql, args...); err != nil {
			t.Fatalf("fixture SQL failed: %v", err)
		}
	}
	firstItem := func(page map[string]any, expectedTotal int) map[string]any {
		t.Helper()
		if page["total"] != float64(expectedTotal) || len(page["items"].([]any)) == 0 {
			t.Fatalf("unexpected page size, total %v", page["total"])
		}
		return page["items"].([]any)[0].(map[string]any)
	}
	assertCount := func(db *sql.DB, want int, query string, args ...any) {
		t.Helper()
		if got := number(t, db, query, args...); got != int64(want) {
			t.Fatalf("SQL row count %d, want %d", got, want)
		}
	}
	banState := func(accountID, wantRules, wantMirrors int) {
		t.Helper()
		assertCount(db, wantRules, "SELECT COUNT(*) FROM gmkit_ban_rules WHERE kind='account' AND value=? AND revoked_at IS NULL", strconv.Itoa(accountID))
		assertCount(db, wantMirrors, "SELECT COUNT(*) FROM gmkit_bans WHERE account_id=?", accountID)
	}
	mutationRecords := func(requestID string, count int) {
		t.Helper()
		for _, table := range []string{"manager_requests", "manager_audit", "gmkit_audit"} {
			assertCount(db, count, "SELECT COUNT(*) FROM "+table+" WHERE request_id=?", requestID)
			if table != "gmkit_audit" {
				assertCount(service.store.db, 0, "SELECT COUNT(*) FROM "+table+" WHERE request_id=?", requestID)
			}
		}
	}

	const account = "qa_gm_alpha"
	const password = "QA-GM-loopback-password1"
	register := func(name, code string) {
		t.Helper()
		playerCall("POST", accountRegistrationRoute, "", map[string]string{"account": name, "password": password,
			"security_question": "first_school", "security_answer": "synthetic answer", "registration_code": code}, 201, "")
	}
	register(account, "QACODERACE")
	accountID := int(number(t, db, "SELECT account_id FROM accounts WHERE m_id=?", account))
	if accountID != 1 {
		t.Fatal("online fixture expects the first MySQL account ID")
	}
	numericName := strconv.Itoa(accountID)
	register(numericName, "QACODELATE")
	secondID := int(number(t, db, "SELECT account_id FROM accounts WHERE m_id=?", numericName))
	legacyName, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("旧版角色"))
	if err != nil {
		t.Fatal(err)
	}
	exec("UPDATE accounts SET cera=111,token_cera=22 WHERE account_id=?", accountID)
	exec("INSERT INTO characters(character_id,account_id,name,level,job,delete_flag) VALUES(9101,?,?,90,3,0),(9102,?,'无钱包角色',90,4,0),(9103,?,'已删除角色',70,2,1),(9104,?,'另一账号角色',80,1,0)", accountID, legacyName, accountID, accountID, secondID)
	exec("INSERT INTO character_wallets(character_id,gold) VALUES(9101,360), (9103,500)")

	unauthorized, err := gm.Client().Get(gm.URL + gmAccountRoute)
	if err != nil {
		t.Fatal(err)
	}
	unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatal("anonymous management account listing was allowed")
	}
	found := firstItem(gmCall("GET", gmAccountRoute+"?keyword=QA_GM_ALPHA", "", nil, 200, ""), 1)
	if found["id"] != float64(accountID) || found["name"] != account || found["points"] != float64(111) ||
		found["tokens"] != float64(22) || found["character_count"] != float64(2) || found["ban_known"] != true {
		t.Fatal("account search did not use MySQL balances, undeleted characters and current ban metadata")
	}
	found = firstItem(gmCall("GET", gmCharacterRoute+"?account=QA_GM_ALPHA&keyword="+url.QueryEscape("旧版"), "", nil, 200, ""), 1)
	if found["id"] != float64(9101) || found["name"] != "旧版角色" || found["gold"] != float64(360) ||
		found["account_name"] != account || found["job"] != "3" {
		t.Fatal("role ownership, legacy name bytes or authoritative wallet value were lost")
	}
	page := gmCall("GET", gmCharacterRoute+"?account="+numericName+"&page=2&page_size=1", "", nil, 200, "")
	// An owner filter against a numeric string matches either its login or its account ID.
	found = firstItem(page, 3)
	if found["id"] != float64(9102) || found["gold"] != nil {
		t.Fatal("role pagination or absent wallet changed")
	}
	if page = gmCall("GET", gmCharacterRoute+"?keyword="+url.QueryEscape("已删除角色"), "", nil, 200, ""); page["total"] != float64(0) {
		t.Fatal("deleted role appeared in GM results")
	}
	scope := adminapi.Action{Name: "account.ban", Scope: "single", Target: numericName, Confirm: true}
	gmCall("POST", gmPreviewRoute, "", scope, 409, "ambiguous_target")
	scope.Target = "name:" + numericName
	prediction := gmCall("POST", gmPreviewRoute, "", scope, 200, "")
	if prediction["total"] != float64(1) || !strings.Contains(prediction["items"].([]any)[0].(string), "账号ID "+strconv.Itoa(secondID)) {
		t.Fatal("name: preview did not resolve to the distinct numeric-name account")
	}
	scope.Target = "id:" + numericName
	prediction = gmCall("POST", gmPreviewRoute, "", scope, 200, "")
	if prediction["total"] != float64(1) || !strings.Contains(prediction["items"].([]any)[0].(string), account) {
		t.Fatal("id: preview did not resolve to the original account")
	}
	gmCall("POST", gmPreviewRoute, "", adminapi.Action{Name: "account.ban", Scope: "online"}, 503, "online_unknown")
	snapshotMarker := filepath.Join(filepath.Dir(endpoint), "session.complete")
	if err = os.WriteFile(snapshotMarker, []byte("complete\n"), 0600); err != nil {
		t.Fatal(err)
	}
	found = firstItem(gmCall("GET", gmAccountRoute+"?scope=online", "", nil, 200, ""), 1)
	if found["id"] != float64(accountID) || found["online_status"] != "online" {
		t.Fatal("complete online snapshot did not filter the account list")
	}
	found = firstItem(gmCall("GET", gmCharacterRoute+"?scope=online", "", nil, 200, ""), 1)
	if found["id"] != float64(9101) || found["online_status"] != "online" {
		t.Fatal("complete online snapshot did not filter the character list")
	}
	online := adminapi.Action{Name: "account.ban", Scope: "online", Confirm: true}
	prediction = gmCall("POST", gmPreviewRoute, "", online, 200, "")
	if prediction["total"] != float64(1) || !strings.Contains(prediction["items"].([]any)[0].(string), account) {
		t.Fatal("GM online action preview included an unknown or offline account")
	}
	gmCall("POST", gmPreviewRoute, "", adminapi.Action{Name: "account.delete"}, 503, "action_storage_unavailable")
	gmCall("POST", gmActionRoute, "qa-gm-foreign-backend", adminapi.Action{Name: "account.delete", Confirm: true}, 501, "unsupported_database_action")
	mutationRecords("qa-gm-foreign-backend", 0)
	t.Log("GM account and role searches, legacy name decoding, ownership, wallet, pagination, preview and authentication passed")

	login := map[string]string{"account": account, "password": password}
	before := playerCall("POST", accountLoginRoute, "", login, 201, "")
	playerCall("GET", accountCurrentRoute, before.AccessToken, nil, 200, "")
	const banRequest = "qa-gm-ban-rollback"
	scope.Body = "synthetic GM audit reason"
	exec("ALTER TABLE gmkit_audit ADD CONSTRAINT qa_gm_late_ban CHECK (request_id<>'qa-gm-ban-rollback')")
	gmCall("POST", gmActionRoute, banRequest, scope, 500, "internal_error")
	banState(accountID, 0, 0)
	mutationRecords(banRequest, 0)
	gmCall("GET", gmReceiptRoute+banRequest, "", nil, 404, "not_found")
	playerCall("GET", accountCurrentRoute, before.AccessToken, nil, 200, "")
	exec("ALTER TABLE gmkit_audit DROP CHECK qa_gm_late_ban")
	report := gmCall("POST", gmActionRoute, banRequest, scope, 200, "")
	if report["database_committed"] != true || report["state"] != "database_committed" ||
		!reflect.DeepEqual(report, gmCall("POST", gmActionRoute, banRequest, scope, 200, "")) ||
		!reflect.DeepEqual(report, gmCall("GET", gmReceiptRoute+banRequest, "", nil, 200, "")) {
		t.Fatal("GM ban receipt was not durable and idempotent")
	}
	mutationRecords(banRequest, 1)
	conflict := scope
	conflict.Body = "different request body"
	gmCall("POST", gmActionRoute, banRequest, conflict, 409, "request_conflict")
	banState(accountID, 1, 1)
	found = firstItem(gmCall("GET", gmAccountRoute+"?scope=banned", "", nil, 200, ""), 1)
	if found["id"] != float64(accountID) || found["account_blocked"] != true {
		t.Fatal("GM banned list did not read the committed login block")
	}
	reportAudit := firstItem(gmCall("GET", gmAuditRoute+"?keyword=ACCOUNT.BAN&module="+url.QueryEscape("账号管理"), "", nil, 200, ""), 1)
	if reportAudit["request_id"] != banRequest {
		t.Fatal("GM audit filtering did not return the committed request")
	}
	playerCall("POST", accountLoginRoute, "", login, 403, "ACCOUNT_BANNED")
	playerCall("GET", accountCurrentRoute, before.AccessToken, nil, 401, "AUTH_FAILED")
	t.Log("GM native audit failure rolls back both ban tables, receipt and management audit; committed ban blocks real login and session")

	const unbanRequest = "qa-gm-unban-rollback"
	unban := adminapi.Action{Name: "account.unban", Scope: "single", Target: "name:" + account, Confirm: true}
	exec("ALTER TABLE manager_audit ADD CONSTRAINT qa_gm_late_unban CHECK (request_id<>'qa-gm-unban-rollback')")
	gmCall("POST", gmActionRoute, unbanRequest, unban, 500, "internal_error")
	banState(accountID, 1, 1)
	mutationRecords(unbanRequest, 0)
	playerCall("POST", accountLoginRoute, "", login, 403, "ACCOUNT_BANNED")
	exec("ALTER TABLE manager_audit DROP CHECK qa_gm_late_unban")
	gmCall("POST", gmActionRoute, unbanRequest, unban, 200, "")
	banState(accountID, 0, 0)
	mutationRecords(unbanRequest, 1)
	playerCall("GET", accountCurrentRoute, before.AccessToken, nil, 200, "")
	newLogin := playerCall("POST", accountLoginRoute, "", login, 201, "")
	if newLogin.SessionID == before.SessionID {
		t.Fatal("unbanned account did not establish a fresh session")
	}
	playerCall("GET", accountCurrentRoute, before.AccessToken, nil, 401, "AUTH_FAILED")

	online.Body = "new synthetic GM reason"
	gmCall("POST", gmActionRoute, "qa-gm-ban-again", online, 200, "")
	banState(secondID, 0, 0)
	scope.Body = "latest synthetic GM reason"
	gmCall("POST", gmActionRoute, "qa-gm-ban-update", scope, 200, "")
	banState(accountID, 1, 1)
	assertCount(db, 1, "SELECT COUNT(*) FROM gmkit_ban_rules WHERE kind='account' AND value=? AND reason=? AND expires_at IS NULL AND revoked_at IS NULL", numericName, scope.Body)
	assertCount(db, 1, "SELECT COUNT(*) FROM gmkit_bans WHERE account_id=? AND reason=? AND expires_at IS NULL", accountID, scope.Body)
	gmCall("POST", gmActionRoute, "qa-gm-unban-final", unban, 200, "")
	banState(accountID, 0, 0)
	if page = gmCall("GET", gmAccountRoute+"?scope=banned", "", nil, 200, ""); page["total"] != float64(0) {
		t.Fatal("final unban left a blocked account in GM search")
	}
	playerCall("DELETE", accountCurrentRoute, newLogin.AccessToken, nil, 200, "")
	for _, table := range []string{"manager_requests", "manager_audit", "gmkit_audit"} {
		assertCount(db, 5, "SELECT COUNT(*) FROM "+table)
	}
	t.Log("GM unban audit failure preserves existing ban; same request retries once, login recovers, repeated bans update both rows, final unban clears both")
}
