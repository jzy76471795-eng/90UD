package manager

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"newadmin/internal/adminapi"
)

func TestMySQLQAGMWalletAndNativeMail(t *testing.T) {
	if os.Getenv("USDOF_GO_MYSQL_GM_WALLET_QA") != "1" {
		t.Skip("run the private GM wallet and native mailbox fixture")
	}
	schema, endpoint := os.Getenv("USDOF_GO_MYSQL_GM_WALLET_SCHEMA"), os.Getenv("USDOF_GO_MYSQL_GM_WALLET_CONTROL")
	suffix := strings.TrimPrefix(schema, "us90_rehearsal_go_gm_wallet_")
	if suffix == schema || !launcherHex(suffix, 8) || !filepath.IsAbs(endpoint) {
		t.Fatal("must specify the private GM wallet schema and control endpoint")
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

	check := func(method, route, reqID string, body any, want int, wantCode string) map[string]any {
		t.Helper()
		status, reply := call(t, gm, method, route, reqID, body)
		code := ""
		if failure, ok := reply["error"].(map[string]any); ok {
			code, _ = failure["code"].(string)
		}
		if status != want || code != wantCode {
			t.Fatalf("GM %s %s = %d %s, want %d %s", method, route, status, code, want, wantCode)
		}
		result, _ := reply["data"].(map[string]any)
		return result
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(sql, args...); err != nil {
			t.Fatalf("fixture SQL failed: %v", err)
		}
	}
	wantNumber := func(want int64, query string, args ...any) {
		t.Helper()
		if got := number(t, db, query, args...); got != want {
			t.Fatalf("query %s got %d, want %d", query, got, want)
		}
	}
	noReceipt := func(id string) {
		t.Helper()
		check("GET", gmReceiptRoute+id, "", nil, http.StatusNotFound, "not_found")
		for _, table := range []string{"manager_requests", "manager_audit", "gmkit_audit"} {
			wantNumber(0, "SELECT COUNT(*) FROM "+table+" WHERE request_id=?", id)
		}
		wantNumber(0, "SELECT COUNT(*) FROM gmkit_value_credits WHERE request_id LIKE CONCAT(?,':%')", id)
	}
	balances := func(cera, tokens, happy, gold int64) {
		t.Helper()
		wantNumber(cera, "SELECT cera FROM accounts WHERE account_id=1")
		wantNumber(tokens, "SELECT token_cera FROM accounts WHERE account_id=1")
		wantNumber(happy, "SELECT happy_token_cera FROM accounts WHERE account_id=1")
		wantNumber(gold, "SELECT gold FROM character_wallets WHERE character_id=9101")
	}
	credit := func(currency string, amount int64) adminapi.Action {
		return adminapi.Action{Name: "currency.credit", Scope: "single", AccountID: 1, Currency: currency, Amount: amount, Confirm: true}
	}
	debit := func(amount int64) adminapi.Action {
		action := credit("cera", amount)
		action.Name = "currency.debit"
		return action
	}
	if err = os.WriteFile(filepath.Join(filepath.Dir(endpoint), "session.complete"), []byte("complete\n"), 0600); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO accounts(account_id,m_id,password_hash,cera,token_cera,happy_token_cera) VALUES(1,'qa_wallet_alpha','unused',100,25,5),(2,'qa_wallet_beta','unused',250,45,0)")
	exec("INSERT INTO characters(character_id,account_id,name,level,job,delete_flag) VALUES(9101,1,'QA One',90,1,0),(9102,1,'QA Two',90,1,0),(9103,2,'QA Three',90,1,0),(9199,1,'QA Deleted',90,1,1)")
	exec("INSERT INTO character_wallets(character_id,gold) VALUES(9101,500),(9103,20)")

	check("POST", gmActionRoute, "qa-wallet-credit", credit("cera", 30), 200, "")
	check("POST", gmActionRoute, "qa-wallet-debit", debit(17), 200, "")
	wantNumber(1, "SELECT COUNT(*) FROM gmkit_value_credits WHERE request_id='qa-wallet-debit:1:0' AND character_id IS NULL AND currency='cera' AND amount=-17 AND balance_before=130 AND balance_after=113")
	check("POST", gmActionRoute, "qa-wallet-negative-credit", credit("cera", -17), 400, "invalid_amount")
	check("POST", gmActionRoute, "qa-wallet-overdraw", debit(114), 409, "balance_limit")
	check("POST", gmActionRoute, "qa-wallet-overflow", credit("cera", 99999999), 409, "balance_limit")
	check("POST", gmActionRoute, "qa-wallet-debit-wrong-currency", adminapi.Action{Name: "currency.debit", AccountID: 1, Amount: 1, Currency: "gold", Confirm: true}, 400, "invalid_currency")
	check("POST", gmPreviewRoute, "", debit(8), 200, "")
	balances(113, 25, 5, 500)
	wantNumber(2, "SELECT COUNT(*) FROM gmkit_cera_ledger")

	const debitID = "qa-wallet-debit-late"
	exec("ALTER TABLE manager_audit ADD CONSTRAINT qa_wallet_debit_late CHECK (request_id<>'qa-wallet-debit-late')")
	check("POST", gmActionRoute, debitID, debit(8), 500, "internal_error")
	balances(113, 25, 5, 500)
	wantNumber(2, "SELECT COUNT(*) FROM gmkit_cera_ledger")
	noReceipt(debitID)
	exec("ALTER TABLE manager_audit DROP CHECK qa_wallet_debit_late")
	first := check("POST", gmActionRoute, debitID, debit(8), 200, "")
	if !reflect.DeepEqual(first, check("POST", gmActionRoute, debitID, debit(8), 200, "")) {
		t.Fatal("debit idempotency changed the saved response")
	}
	check("POST", gmActionRoute, debitID, debit(9), 409, "request_conflict")
	check("POST", gmActionRoute, "qa-wallet-tokens-alias", credit("tokens", 2), 200, "")
	check("POST", gmActionRoute, "qa-wallet-happy-tokens", credit("happy_token_cera", 1), 200, "")
	gold := credit("gold", 4)
	gold.CharacterID = 9101
	check("POST", gmPreviewRoute, "", gold, 200, "")
	check("POST", gmActionRoute, "qa-wallet-native-gold", gold, 200, "")
	gold.CharacterID = 9102
	check("POST", gmActionRoute, "qa-wallet-missing-gold", gold, 409, "wallet_unavailable")
	wantNumber(0, "SELECT COUNT(*) FROM character_wallets WHERE character_id=9102")
	balances(105, 27, 6, 504)
	wantNumber(5, "SELECT COUNT(*) FROM gmkit_cera_ledger")
	wantNumber(1, "SELECT COUNT(*) FROM manager_gold_ledger WHERE character_id=9101 AND delta=4 AND balance_before=500 AND balance_after=504")
	t.Log("account points credit/debit, signed ledger, balance bounds, aliases, authoritative Gold and a late audit rollback passed")

	const mailID = "qa-wallet-mail"
	mail := adminapi.Action{Name: "mail.send", Scope: "all", Confirm: true, Body: "同库混合邮件核验",
		Reward: adminapi.Reward{Points: 6, Tokens: 3, Gold: 88, Items: []adminapi.Item{{ID: 4242, Quantity: 2}, {ID: 4243, Quantity: 3}}}}
	if preview := check("POST", gmPreviewRoute, "", mail, 200, ""); preview["total"] != float64(3) {
		t.Fatal("deleted role entered GM mail preview")
	}
	exec("ALTER TABLE gmkit_audit ADD CONSTRAINT qa_wallet_mail_late CHECK (request_id<>'qa-wallet-mail')")
	check("POST", gmActionRoute, mailID, mail, 500, "internal_error")
	noReceipt(mailID)
	for _, table := range []string{"gmkit_mails", "gmkit_mail_items", "gmkit_native_mail_state"} {
		wantNumber(0, "SELECT COUNT(*) FROM "+table)
	}
	balances(105, 27, 6, 504)
	wantNumber(250, "SELECT cera FROM accounts WHERE account_id=2")
	wantNumber(45, "SELECT token_cera FROM accounts WHERE account_id=2")
	wantNumber(5, "SELECT COUNT(*) FROM gmkit_cera_ledger")
	exec("ALTER TABLE gmkit_audit DROP CHECK qa_wallet_mail_late")
	first = check("POST", gmActionRoute, mailID, mail, 200, "")
	if first["state"] != "database_committed" || !reflect.DeepEqual(first, check("POST", gmActionRoute, mailID, mail, 200, "")) ||
		!reflect.DeepEqual(first, check("GET", gmReceiptRoute+mailID, "", nil, 200, "")) {
		t.Fatal("mail idempotency did not return the committed durable receipt")
	}
	changedMail := mail
	changedMail.Body = "不同邮件正文"
	check("POST", gmActionRoute, mailID, changedMail, 409, "request_conflict")
	balances(111, 30, 6, 504)
	wantNumber(256, "SELECT cera FROM accounts WHERE account_id=2")
	wantNumber(48, "SELECT token_cera FROM accounts WHERE account_id=2")
	wantNumber(4, "SELECT COUNT(*) FROM gmkit_value_credits WHERE request_id LIKE 'qa-wallet-mail:%' AND character_id IS NULL")
	wantNumber(9, "SELECT COUNT(*) FROM gmkit_cera_ledger")
	wantNumber(3, "SELECT COUNT(*) FROM gmkit_mails WHERE gold=88 AND status='pending'")
	wantNumber(3, "SELECT COUNT(*) FROM gmkit_mails WHERE gold=0 AND status='pending'")
	wantNumber(6, "SELECT COUNT(*) FROM gmkit_mail_items WHERE status='pending' AND ((item_id=4242 AND quantity=2) OR (item_id=4243 AND quantity=3))")
	wantNumber(0, "SELECT COUNT(*) FROM gmkit_mails WHERE character_id=9199")
	wantNumber(6, "SELECT COUNT(*) FROM gmkit_native_mail_state WHERE read_state=1")
	plain := adminapi.Action{Name: "mail.send", CharacterID: 9101, Scope: "single", Body: "同库金币邮件核验", Confirm: true,
		Reward: adminapi.Reward{Gold: 7}}
	check("POST", gmActionRoute, "qa-wallet-plain-mail", plain, 200, "")
	wantNumber(1, "SELECT COUNT(*) FROM gmkit_mails WHERE character_id=9101 AND gold=7 AND status='pending'")
	balances(111, 30, 6, 504)
	t.Log("mixed mail, attachment split, unclaimed gold, per-account credits, final audit rollback and durable same-ID replay passed")

	results := make(chan int, 2)
	for _, id := range []string{"qa-wallet-race-one", "qa-wallet-race-two"} {
		go func() {
			request, err := http.NewRequest("POST", gm.URL+gmActionRoute, strings.NewReader(jsonText(debit(100))))
			if err != nil {
				results <- 0
				return
			}
			request.Header.Set("Authorization", "Bearer "+service.config.Token)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", id)
			reply, err := gm.Client().Do(request)
			if err != nil {
				results <- 0
				return
			}
			reply.Body.Close()
			results <- reply.StatusCode
		}()
	}
	statuses := []int{<-results, <-results}
	if !(statuses[0] == 200 && statuses[1] == 409 || statuses[0] == 409 && statuses[1] == 200) {
		t.Fatalf("two debits against the same last balance returned %v", statuses)
	}
	balances(11, 30, 6, 504)
	row := check("GET", gmAccountRoute+"?keyword=qa_wallet_alpha", "", nil, 200, "")["items"].([]any)[0].(map[string]any)
	if row["points"] != float64(11) || row["tokens"] != float64(30) {
		t.Fatal("management readback did not report the committed account balances")
	}
	wantNumber(1, "SELECT COUNT(*) FROM gmkit_value_credits WHERE request_id LIKE 'qa-wallet-race-%' AND amount=-100 AND balance_before=111 AND balance_after=11")
	wantNumber(11, "SELECT COUNT(*) FROM gmkit_value_credits")
	wantNumber(10, "SELECT COUNT(*) FROM gmkit_cera_ledger")
	wantNumber(-89, "SELECT SUM(cera_delta) FROM gmkit_cera_ledger WHERE account_id=1")
	wantNumber(6, "SELECT SUM(cera_delta) FROM gmkit_cera_ledger WHERE account_id=2")
	wantNumber(5, "SELECT SUM(token_delta) FROM gmkit_cera_ledger WHERE account_id=1")
	wantNumber(1, "SELECT SUM(happy_delta) FROM gmkit_cera_ledger WHERE account_id=1")
	wantNumber(1, "SELECT COUNT(*) FROM manager_gold_ledger")
	for _, table := range []string{"manager_requests", "manager_audit", "gmkit_audit"} {
		wantNumber(9, "SELECT COUNT(*) FROM "+table)
		if table != "gmkit_audit" && number(t, service.store.db, "SELECT COUNT(*) FROM "+table) != 0 {
			t.Fatalf("isolated GM operation wrote the fallback SQLite %s", table)
		}
	}
	t.Log("concurrent last-balance debits committed once; the migrated MySQL triggers match GM deltas and roll back alongside request records")
}
