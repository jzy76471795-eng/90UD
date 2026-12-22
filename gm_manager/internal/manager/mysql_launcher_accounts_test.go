package manager

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const accountRegistrationRoute = "/launcher/v1/accounts"
const accountRecoveryRoute = "/launcher/v1/accounts/security-recovery"
const accountLoginRoute = "/launcher/v1/sessions"
const accountCurrentRoute = "/launcher/v1/sessions/current"

type mysqlAccountHTTPResponse struct {
	Error        struct{ Code string }
	Account      string
	AccessToken  string `json:"access_token"`
	SessionID    string `json:"session_id"`
	RemoteIP     string `json:"remote_ip"`
	IssuedAt     string `json:"issued_at"`
	ExpiresAt    string `json:"expires_at"`
	RecoveryCode string `json:"recovery_code"`
	CodeRequired bool   `json:"code_required"`
	PVF          struct {
		SHA string `json:"pvf_sha256"`
	} `json:"stage3"`
}

func mysqlAccountHTTP(t *testing.T, server *httptest.Server, client *http.Client, method, path, token string, body any) (int, mysqlAccountHTTPResponse, error) {
	t.Helper()
	request, err := http.NewRequest(method, server.URL+path, strings.NewReader(jsonText(body)))
	if err != nil {
		return 0, mysqlAccountHTTPResponse{}, err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Forwarded-For", "192.0.2.3")
	response, err := client.Do(request)
	if err != nil {
		return 0, mysqlAccountHTTPResponse{}, err
	}
	defer response.Body.Close()
	var out mysqlAccountHTTPResponse
	err = json.NewDecoder(response.Body).Decode(&out)
	return response.StatusCode, out, err
}

func TestMySQLQALauncherHTTPAccountsAndGameSessions(t *testing.T) {
	if os.Getenv("USDOF_GO_MYSQL_ACCOUNTS_QA") != "1" {
		t.Skip("run the dedicated loopback MySQL account and Python control fixture")
	}
	schema, endpoint := os.Getenv("USDOF_GO_MYSQL_ACCOUNTS_SCHEMA"), os.Getenv("USDOF_GO_MYSQL_ACCOUNTS_CONTROL")
	suffix := strings.TrimPrefix(schema, "us90_rehearsal_go_account_")
	if suffix == schema || !launcherHex(suffix, 8) || !filepath.IsAbs(endpoint) {
		t.Fatal("must specify the private account schema and control endpoint")
	}
	ctx := context.Background()
	db, err := openMySQLDatabase(ctx, mySQLConnectionConfig{
		Address: "127.0.0.1:13306", Database: schema, User: os.Getenv("USDOF_GO_MYSQL_QA_USER"),
		PasswordEnv: "USDOF_GO_MYSQL_QA_PASSWORD", TLSMode: "disabled",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	service, _ := newTestService(t)
	service.config.ControlEndpointFile = endpoint
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	launcher := newLauncherService(service, key, "127.0.0.1")
	launcher.mysqlAccounts = db
	server := httptest.NewTLSServer(launcher)
	t.Cleanup(server.Close)
	mainPeer := server.Client()
	mainPeer.Timeout = 12 * time.Second
	transport := mainPeer.Transport.(*http.Transport).Clone()
	alternateDial := &net.Dialer{Timeout: 5 * time.Second, LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)}}
	transport.DialContext = alternateDial.DialContext
	alternatePeer := &http.Client{Transport: transport, Timeout: mainPeer.Timeout}
	t.Cleanup(alternatePeer.CloseIdleConnections)

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("fixture SQL failed: %v", err)
		}
	}
	number := func(want int, query string, args ...any) {
		t.Helper()
		var got int
		if err := db.QueryRow(query, args...).Scan(&got); err != nil || got != want {
			t.Fatalf("SQL check got %d, want %d (%v)", got, want, err)
		}
	}
	textValue := func(query string, args ...any) string {
		t.Helper()
		var result string
		if err := db.QueryRow(query, args...).Scan(&result); err != nil {
			t.Fatalf("fixture text read failed: %v", err)
		}
		return result
	}
	check := func(client *http.Client, method, path, token string, body any, wantStatus int, wantCode string) mysqlAccountHTTPResponse {
		t.Helper()
		status, got, err := mysqlAccountHTTP(t, server, client, method, path, token, body)
		if err != nil {
			t.Fatalf("%s %s failed: %T", method, path, err)
		}
		if status != wantStatus || got.Error.Code != wantCode {
			t.Fatalf("%s %s = %d %s, want %d %s", method, path, status, got.Error.Code, wantStatus, wantCode)
		}
		return got
	}
	const originalPassword = "QA-synthetic-password1"
	const changedPassword = "QA-synthetic-password2"
	register := func(account, code string) map[string]any {
		return map[string]any{"account": account, "password": originalPassword, "security_question": "first_school",
			"security_answer": "QA synthetic answer", "registration_code": code}
	}
	login := func(account, password string) map[string]string {
		return map[string]string{"account": account, "password": password}
	}
	reset := func(answer string) map[string]string {
		return map[string]string{"account": "qa_account_c", "new_password": changedPassword,
			"security_question": "first_school", "security_answer": answer}
	}

	if !check(mainPeer, "GET", "/launcher/v1/registration", "", nil, 200, "").CodeRequired {
		t.Fatal("HTTP registration policy did not come from MySQL")
	}
	check(mainPeer, "POST", accountRegistrationRoute, "", register("qa_missing", ""), 403, "REGISTRATION_CODE_REQUIRED")
	type registrationReply struct {
		name   string
		status int
		error  string
	}
	race := func(client *http.Client, first, second, firstCode, secondCode, reject string) string {
		t.Helper()
		results := make(chan registrationReply, 2)
		for _, item := range [][2]string{{first, firstCode}, {second, secondCode}} {
			go func() {
				status, reply, err := mysqlAccountHTTP(t, server, client, "POST", accountRegistrationRoute, "", register(item[0], item[1]))
				if err != nil {
					results <- registrationReply{item[0], 0, "transport or JSON failure"}
					return
				}
				results <- registrationReply{item[0], status, reply.Error.Code}
			}()
		}
		winner := ""
		for range 2 {
			reply := <-results
			if reply.status == 201 {
				if winner != "" {
					t.Fatal("registration contention gave both requests the last authorization")
				}
				winner = reply.name
			} else if reply.error != reject {
				t.Fatalf("unexpected registration race result %d %s, need %s", reply.status, reply.error, reject)
			}
		}
		if winner == "" {
			t.Fatal("registration race had no winner")
		}
		return winner
	}

	winner := race(mainPeer, "qa_account_a", "qa_account_b", "QACODERACE", "QACODERACE", "REGISTRATION_CODE_REQUIRED")
	number(1, "SELECT COUNT(*) FROM gmkit_registration_codes WHERE code='QACODERACE' AND state='used' AND account_id=(SELECT account_id FROM accounts WHERE m_id=?)", winner)
	number(1, "SELECT COUNT(*) FROM launcher_account_recovery")
	number(1, "SELECT COUNT(*) FROM launcher_security_questions")
	number(1, "SELECT COUNT(*) FROM gmkit_registrations WHERE remote_ip='127.0.0.1'")
	t.Log("single registration code has exactly one committed account, recovery row, security question and IP audit")

	exec("ALTER TABLE gmkit_registration_codes ADD CONSTRAINT qa_late_registration CHECK (code<>'QACODELATE' OR state='unused')")
	check(mainPeer, "POST", accountRegistrationRoute, "", register("qa_account_c", "QACODELATE"), 500, "INTERNAL_ERROR")
	number(0, "SELECT COUNT(*) FROM accounts WHERE m_id='qa_account_c'")
	number(1, "SELECT COUNT(*) FROM launcher_account_recovery")
	number(1, "SELECT COUNT(*) FROM launcher_security_questions")
	number(1, "SELECT COUNT(*) FROM gmkit_registrations")
	number(1, "SELECT COUNT(*) FROM gmkit_registration_codes WHERE code='QACODELATE' AND state='unused' AND account_id IS NULL")
	exec("ALTER TABLE gmkit_registration_codes DROP CHECK qa_late_registration")
	registered := check(mainPeer, "POST", accountRegistrationRoute, "", register("qa_account_c", "QACODELATE"), 201, "")
	if registered.RecoveryCode == "" || registered.Account != "qa_account_c" {
		t.Fatal("valid retry did not issue account recovery")
	}
	check(mainPeer, "POST", accountRegistrationRoute, "", register("qa_account_c", "QACODEUNUSED"), 409, "ACCOUNT_EXISTS")
	number(1, "SELECT COUNT(*) FROM gmkit_registration_codes WHERE code='QACODEUNUSED' AND state='unused'")
	exec(`UPDATE gmkit_config SET value='{"closed":false,"codeRequired":true,"maxPerIp":1}' WHERE section='registrationPolicy'`)
	race(alternatePeer, "qa_account_d", "qa_account_e", "QACODEIPONE", "QACODEIPTWO", "REGISTRATION_LIMIT")
	number(1, "SELECT COUNT(*) FROM gmkit_registrations WHERE remote_ip='127.0.0.2'")
	number(1, "SELECT COUNT(*) FROM gmkit_registration_codes WHERE code IN ('QACODEIPONE','QACODEIPTWO') AND state='used'")
	t.Log("late registration failure rolls back all four business writes and leaves the code reusable; IP limit holds across distinct codes")

	var accountID int
	if err := db.QueryRow("SELECT account_id FROM accounts WHERE m_id='qa_account_c'").Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	check(mainPeer, "POST", accountLoginRoute, "", login("qa_account_c", changedPassword), 401, "AUTH_FAILED")
	exec("ALTER TABLE gmkit_account_logins ADD CONSTRAINT qa_late_session CHECK (machine_id <> '" + strings.Repeat("e", 64) + "')")
	deviceLogin := login("qa_account_c", originalPassword)
	deviceLogin["device_id"] = strings.Repeat("e", 64)
	check(mainPeer, "POST", accountLoginRoute, "", deviceLogin, 503, "LOGIN_STORAGE_UNAVAILABLE")
	for _, query := range []string{
		"SELECT COUNT(*) FROM gmkit_identity WHERE account_id=?",
		"SELECT COUNT(*) FROM gmkit_account_logins WHERE account_id=?",
		"SELECT COUNT(*) FROM accounts WHERE account_id=? AND last_login_ip IS NOT NULL",
	} {
		number(0, query, accountID)
	}
	exec("ALTER TABLE gmkit_account_logins DROP CHECK qa_late_session")
	first := check(mainPeer, "POST", accountLoginRoute, "", login("qa_account_c", originalPassword), 201, "")
	current := check(mainPeer, "GET", accountCurrentRoute, first.AccessToken, nil, 200, "")
	if first.AccessToken == "" || current.Account != "qa_account_c" || current.RemoteIP != "127.0.0.1" ||
		first.SessionID == "" || current.SessionID != first.SessionID || current.PVF.SHA != strings.Repeat("9", 64) {
		t.Fatal("real Python session or shared MySQL PVF metadata not attached")
	}
	number(1, "SELECT COUNT(*) FROM gmkit_identity WHERE account_id=? AND remote_ip='127.0.0.1' AND machine_id='' AND trusted_machine=0", accountID)
	number(1, "SELECT COUNT(*) FROM gmkit_account_logins WHERE account_id=? AND session_id=? AND machine_source='legacy-unreported'", accountID, first.SessionID)
	number(1, "SELECT COUNT(*) FROM accounts WHERE account_id=? AND last_login_ip='127.0.0.1' AND last_login_at IS NOT NULL", accountID)
	check(alternatePeer, "GET", accountCurrentRoute, first.AccessToken, nil, 401, "AUTH_FAILED")
	check(mainPeer, "GET", cdkCharactersRoute, first.AccessToken, nil, 503, "ACCOUNT_STORAGE_UNAVAILABLE")
	check(mainPeer, "GET", "/launcher/v1/announcements", first.AccessToken, nil, 503, "ACCOUNT_STORAGE_UNAVAILABLE")
	t.Log("Python login audit failure rolls back identity and last-login writes; successful login issues a real loopback peer-bound token")

	exec("INSERT INTO gmkit_ban_rules(kind,value) VALUES('account',?)", accountID)
	check(mainPeer, "POST", accountLoginRoute, "", login("qa_account_c", originalPassword), 403, "ACCOUNT_BANNED")
	check(mainPeer, "GET", accountCurrentRoute, first.AccessToken, nil, 401, "AUTH_FAILED")
	exec("UPDATE gmkit_ban_rules SET revoked_at='2026-01-01T00:00:00Z' WHERE kind='account' AND value=?", accountID)
	check(mainPeer, "GET", accountCurrentRoute, first.AccessToken, nil, 200, "")
	exec("INSERT INTO gmkit_bans(account_id) VALUES(?)", accountID)
	check(mainPeer, "POST", accountLoginRoute, "", login("qa_account_c", originalPassword), 403, "ACCOUNT_BANNED")
	check(mainPeer, "GET", accountCurrentRoute, first.AccessToken, nil, 401, "AUTH_FAILED")
	exec("DELETE FROM gmkit_bans WHERE account_id=?", accountID)
	second := check(mainPeer, "POST", accountLoginRoute, "", login("qa_account_c", originalPassword), 201, "")
	if second.SessionID == first.SessionID || second.AccessToken == first.AccessToken {
		t.Fatal("a new login did not replace the previous idle session")
	}
	check(mainPeer, "GET", accountCurrentRoute, first.AccessToken, nil, 401, "AUTH_FAILED")
	check(mainPeer, "DELETE", accountCurrentRoute, second.AccessToken, nil, 200, "")
	check(mainPeer, "GET", accountCurrentRoute, second.AccessToken, nil, 401, "AUTH_FAILED")
	t.Log("both ban tables immediately gate login and existing tokens; replacement and explicit logout invalidate prior tokens")

	resetSession := check(mainPeer, "POST", accountLoginRoute, "", login("qa_account_c", originalPassword), 201, "")
	oldRecovery := textValue("SELECT code_hash FROM launcher_account_recovery WHERE account_id=?", accountID)
	check(mainPeer, "POST", accountRecoveryRoute, "", reset("wrong synthetic answer"), 403, "SECURITY_INVALID")
	number(1, "SELECT failed_attempts FROM launcher_security_questions WHERE account_id=?", accountID)
	// Force a failure at the last recovery update after changing the password
	// and rotating the code, then check that all three writes rolled back.
	exec(fmt.Sprintf("ALTER TABLE launcher_security_questions ADD CONSTRAINT qa_late_recovery CHECK (account_id<>%d OR failed_attempts=1)", accountID))
	check(mainPeer, "POST", accountRecoveryRoute, "", reset("QA synthetic answer"), 500, "INTERNAL_ERROR")
	if textValue("SELECT code_hash FROM launcher_account_recovery WHERE account_id=?", accountID) != oldRecovery {
		t.Fatal("rollback changed the recovery code hash")
	}
	check(mainPeer, "GET", accountCurrentRoute, resetSession.AccessToken, nil, 200, "")
	exec("ALTER TABLE launcher_security_questions DROP CHECK qa_late_recovery")
	recovered := check(mainPeer, "POST", accountRecoveryRoute, "", reset("QA synthetic answer"), 200, "")
	if recovered.RecoveryCode == "" || recovered.RecoveryCode == registered.RecoveryCode ||
		textValue("SELECT code_hash FROM launcher_account_recovery WHERE account_id=?", accountID) == oldRecovery {
		t.Fatal("successful recovery did not rotate the stored and returned codes")
	}
	number(0, "SELECT failed_attempts FROM launcher_security_questions WHERE account_id=?", accountID)
	check(mainPeer, "GET", accountCurrentRoute, resetSession.AccessToken, nil, 401, "AUTH_FAILED")
	check(mainPeer, "POST", accountLoginRoute, "", login("qa_account_c", originalPassword), 401, "AUTH_FAILED")
	t.Log("failed recovery preserves password and recovery code; successful recovery resets failures, rotates code and revokes token")

	expiring := check(mainPeer, "POST", accountLoginRoute, "", login("qa_account_c", changedPassword), 201, "")
	check(mainPeer, "GET", accountCurrentRoute, expiring.AccessToken, nil, 200, "")
	issued, issueErr := time.Parse(time.RFC3339Nano, expiring.IssuedAt)
	expiry, expiryErr := time.Parse(time.RFC3339Nano, expiring.ExpiresAt)
	if issueErr != nil || expiryErr != nil || expiry.Sub(issued) != time.Minute {
		t.Fatal("real registry did not issue a token with the configured 60-second TTL")
	}
	time.Sleep(time.Until(expiry.Add(time.Second)))
	check(mainPeer, "GET", accountCurrentRoute, expiring.AccessToken, nil, 401, "AUTH_FAILED")
	t.Log("short configured registry TTL expires the actual Python-issued token")
}
