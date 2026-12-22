package manager

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const cdkHistoryRoute = "/launcher/v1/cdk/redemptions"
const cdkCharactersRoute = "/launcher/v1/cdk/characters"

type cdkHTTPReply struct {
	Error struct {
		Code string
	}
	Result struct {
		RedemptionID int64 `json:"redemptionId"`
		Advanced     bool  `json:"adventureAdvanced"`
	}
	Characters []struct {
		ID   int
		Name string
	} `json:"characters"`
	Redemptions []struct {
		ID   int64
		Code string
	} `json:"redemptions"`
}

type cdkHTTPControl struct {
	refresh atomic.Int32
	prepare atomic.Int32
}

func startCDKHTTPFixture(t *testing.T, launcher *launcherService) (*httptest.Server, *cdkHTTPControl) {
	t.Helper()
	var calls cdkHTTPControl
	const gameFixtureToken = "go-cdk-http-private-control"
	game := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+gameFixtureToken {
			t.Error("game control did not receive its private authentication")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var args struct {
			Token     string           `json:"token"`
			Peer      string           `json:"remote_ip"`
			Account   int              `json:"account_id"`
			Character int              `json:"character_id"`
			Rewards   []launcherReward `json:"rewards"`
		}
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
			t.Error("invalid synthetic game control body")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var data any
		switch r.URL.Path {
		case "/api/v1/launcher/resolve":
			if args.Peer != "127.0.0.1" {
				t.Error("launcher supplied an IP not taken from the TLS peer")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			account, peer := 101, args.Peer
			switch args.Token {
			case "qa-alpha-session":
			case "qa-beta-session":
				account = 102
			case "qa-foreign-peer-session":
				peer = "127.0.0.2"
			default:
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": map[string]string{"code": "AUTH_FAILED", "message": "fixture rejected session"}})
				return
			}
			data = map[string]any{"account_id": account, "remote_ip": peer, "device_id": "fixture-device-" + strconv.Itoa(account), "session_id": args.Token}
		case "/api/v1/launcher/refresh_mailbox":
			if args.Account != 101 && args.Account != 102 || args.Character != args.Account+900 {
				t.Error("mailbox refresh was not bound to the resolved account's character")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			calls.refresh.Add(1)
			data = map[string]bool{"ok": true}
		case "/api/v1/launcher/prepare_rewards":
			if len(args.Rewards) != 1 || args.Rewards[0].ItemID != 4242 || args.Rewards[0].Quantity != 2 {
				t.Error("unexpected synthetic item metadata request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			calls.prepare.Add(1)
			item := launcherReward{Kind: "item", ItemID: 4242, ItemName: "Fixture item", Quantity: 1}
			data = []launcherReward{item, item}
		default:
			t.Error("unexpected loopback game control operation")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": data})
	}))
	t.Cleanup(game.Close)
	_, portText, err := net.SplitHostPort(strings.TrimPrefix(game.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "isolated-cdk-control.json")
	if err = os.WriteFile(path, []byte(jsonText(map[string]any{"api_version": 1, "host": "127.0.0.1", "port": port, "token": gameFixtureToken})), 0600); err != nil {
		t.Fatal(err)
	}
	launcher.manager.config.ControlEndpointFile = path
	launcher.manager.game.client = game.Client()
	server := httptest.NewTLSServer(launcher)
	t.Cleanup(server.Close)
	return server, &calls
}

func callCDKHTTP(t *testing.T, ctx context.Context, server *httptest.Server, method, path, auth string, value any, status int, code string) cdkHTTPReply {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(jsonText(value)))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		request.Header.Set("Authorization", "Bearer "+auth)
	}
	request.Header.Set("X-Forwarded-For", "127.0.0.2")
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("launcher HTTP request failed: %T", err)
	}
	defer response.Body.Close()
	var decoded cdkHTTPReply
	if err = json.NewDecoder(response.Body).Decode(&decoded); err != nil {
		t.Fatalf("launcher HTTP response was not JSON: %T", err)
	}
	if response.StatusCode != status || decoded.Error.Code != code {
		t.Fatalf("%s %s returned %d %s, want %d %s", method, path, response.StatusCode, decoded.Error.Code, status, code)
	}
	return decoded
}

func sendCDKHTTP(t *testing.T, ctx context.Context, server *httptest.Server, session, code, rid string, character, status int, errorCode string) cdkHTTPReply {
	t.Helper()
	return callCDKHTTP(t, ctx, server, "POST", cdkHistoryRoute, session, map[string]any{
		"code": code, "request_id": strings.Repeat(rid, 32), "character_id": character,
	}, status, errorCode)
}

func TestMySQLQALauncherHTTPOrdinaryCDK(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Second)
	defer cancel()
	db, launcher := mysqlCDKFixture(t, ctx, os.Getenv("USDOF_GO_MYSQL_CDK_SCHEMA"))
	server, calls := startCDKHTTPFixture(t, launcher)
	plain := httptest.NewServer(launcher)
	t.Cleanup(plain.Close)
	callCDKHTTP(t, ctx, plain, "GET", cdkCharactersRoute, "qa-alpha-session", nil, 426, "HTTPS_REQUIRED")
	for _, session := range []string{"", "qa-invalid-session", "qa-foreign-peer-session"} {
		sendCDKHTTP(t, ctx, server, session, "QARACEONE", "1", 1001, 401, "AUTH_FAILED")
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO gmkit_ban_rules(kind,value) VALUES('machine','fixture-device-101')"); err != nil {
		t.Fatalf("could not seed a fixture device ban: %T", err)
	}
	sendCDKHTTP(t, ctx, server, "qa-alpha-session", "QARACEONE", "1", 1001, 403, "ACCOUNT_BANNED")
	if _, err := db.ExecContext(ctx, "DELETE FROM gmkit_ban_rules WHERE value='fixture-device-101'"); err != nil {
		t.Fatalf("could not restore the fixture device policy: %T", err)
	}
	characters := callCDKHTTP(t, ctx, server, "GET", cdkCharactersRoute, "qa-beta-session", nil, 200, "").Characters
	if len(characters) != 1 || characters[0].ID != 1002 || characters[0].Name != "乙测试角色" {
		t.Fatal("launcher did not read the session account's MySQL character and legacy name")
	}
	sendCDKHTTP(t, ctx, server, "qa-beta-session", "QARACEONE", "1", 1001, 403, "CHARACTER_FORBIDDEN")
	first := sendCDKHTTP(t, ctx, server, "qa-alpha-session", "QARACEONE", "1", 1001, 200, "")
	replay := sendCDKHTTP(t, ctx, server, "qa-alpha-session", "QARACEONE", "1", 1001, 200, "")
	if first.Result.RedemptionID < 1 || first.Result != replay.Result || calls.refresh.Load() != 1 {
		t.Fatal("launcher replay reran delivery or returned a different receipt")
	}
	sendCDKHTTP(t, ctx, server, "qa-beta-session", "QARACEONE", "1", 1002, 409, "CDK_REJECTED")
	sendCDKHTTP(t, ctx, server, "qa-beta-session", "QARACEONE", "2", 1002, 409, "CDK_UNAVAILABLE")
	if len(callCDKHTTP(t, ctx, server, "GET", cdkHistoryRoute, "qa-beta-session", nil, 200, "").Redemptions) != 0 {
		t.Fatal("launcher exposed another session's redemption history")
	}
	testHTTPRollback(t, ctx, db, server, "QAMAILROLLBACK", "3", "qa_http_award_mail", "gold<>33", nil)
	sendCDKHTTP(t, ctx, server, "qa-alpha-session", "QAITEM", "4", 1001, 200, "")
	sendCDKHTTP(t, ctx, server, "qa-alpha-session", "QAITEM", "4", 1001, 200, "")
	if calls.prepare.Load() != 1 || calls.refresh.Load() != 3 {
		t.Fatal("launcher retried item preparation or mailbox refresh for a persisted receipt")
	}
	state := mysqlCDKState(t, ctx, db)
	if state != (mySQLCDKTestState{points: 318, quota: 3, redemptions: 3, credits: 2, mails: 4,
		nativeMails: 4, deliveries: 6, receipts: 3, audit: 3, gold: 53}) {
		t.Fatal("unexpected committed state after ordinary launcher HTTP exchanges")
	}
	t.Log("ordinary CDK through real TLS HTTP routes passed using the isolated MySQL pool and loopback session resolver")
}

func TestMySQLQALauncherHTTPAdvancedCDK(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Second)
	defer cancel()
	db, launcher := mysqlCDKFixture(t, ctx, os.Getenv("USDOF_GO_MYSQL_CDK_ADVANCED_SCHEMA"))
	season, err := strconv.ParseInt(os.Getenv("USDOF_GO_MYSQL_CDK_SEASON_START"), 10, 64)
	if err != nil || season <= 0 {
		t.Fatal("expected the selected synthetic season")
	}
	start := time.Unix(season, 0).UTC()
	launcher.manager.config.AdventureSeasonStart = start.Format(time.RFC3339)
	launcher.manager.config.AdventureSeasonEnd = start.Add(4 * 24 * time.Hour).Format(time.RFC3339)
	server, calls := startCDKHTTPFixture(t, launcher)
	sendCDKHTTP(t, ctx, server, "qa-foreign-peer-session", "QAADVFIRST", "1", 1001, 401, "AUTH_FAILED")
	if _, err = db.ExecContext(ctx, "INSERT INTO gmkit_bans(account_id) VALUES(101)"); err != nil {
		t.Fatalf("could not seed the synthetic account ban: %T", err)
	}
	sendCDKHTTP(t, ctx, server, "qa-alpha-session", "QAADVFIRST", "1", 1001, 403, "ACCOUNT_BANNED")
	if _, err = db.ExecContext(ctx, "DELETE FROM gmkit_bans WHERE account_id=101"); err != nil {
		t.Fatalf("could not restore the synthetic account policy: %T", err)
	}
	characters := callCDKHTTP(t, ctx, server, "GET", cdkCharactersRoute, "qa-alpha-session", nil, 200, "").Characters
	if len(characters) != 1 || characters[0].ID != 1001 {
		t.Fatal("the advanced launcher route did not scope characters to the authenticated account")
	}
	sendCDKHTTP(t, ctx, server, "qa-alpha-session", "QAADVEXPIRED", "1", 1001, 409, "CDK_UNAVAILABLE")
	first := sendCDKHTTP(t, ctx, server, "qa-alpha-session", "QAADVFIRST", "2", 1001, 200, "")
	replay := sendCDKHTTP(t, ctx, server, "qa-alpha-session", "QAADVFIRST", "2", 1001, 200, "")
	if first.Result.RedemptionID < 1 || !first.Result.Advanced || first.Result != replay.Result || calls.refresh.Load() != 1 {
		t.Fatal("launcher advanced receipt replay changed the entitlement result")
	}
	sendCDKHTTP(t, ctx, server, "qa-alpha-session", "QAADVDUP", "3", 1001, 409, "CDK_ALREADY_REDEEMED")
	testHTTPRollback(t, ctx, db, server, "QAADVFAULT", "4", "qa_http_adventure_mail", "character_id<>1002", func() {
		if count := number(t, db, "SELECT COUNT(*) FROM adventure_cn_advanced_entitlements WHERE account_id=102"); count != 0 {
			t.Fatal("the failed launcher notice left an advanced entitlement behind")
		}
	})
	if count := number(t, db, "SELECT COUNT(*) FROM adventure_cn_advanced_entitlements WHERE activity_start=?", season); count != 2 || calls.refresh.Load() != 2 {
		t.Fatal("the launcher advanced route did not preserve season entitlement or mailbox refresh counts")
	}
	history := callCDKHTTP(t, ctx, server, "GET", cdkHistoryRoute, "qa-beta-session", nil, 200, "").Redemptions
	if len(history) != 1 || history[0].Code != "QAADVFAULT" {
		t.Fatal("the advanced route exposed another account's redemption history")
	}
	t.Log("advanced CDK through real TLS HTTP routes passed using the isolated MySQL pool and loopback session resolver")
}

func testHTTPRollback(t *testing.T, ctx context.Context, db *sql.DB, server *httptest.Server, code, rid, name, check string, verifyRolledBack func()) {
	t.Helper()
	prior := mysqlCDKState(t, ctx, db)
	if _, err := db.ExecContext(ctx, "ALTER TABLE gmkit_mails ADD CONSTRAINT "+name+" CHECK("+check+")"); err != nil {
		t.Fatalf("could not inject the synthetic mailbox error: %T", err)
	}
	sendCDKHTTP(t, ctx, server, "qa-beta-session", code, rid, 1002, 500, "INTERNAL_ERROR")
	if mysqlCDKState(t, ctx, db) != prior {
		t.Fatal("a launcher HTTP mailbox failure did not roll back the writes")
	}
	if verifyRolledBack != nil {
		verifyRolledBack()
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE gmkit_mails DROP CHECK "+name); err != nil {
		t.Fatalf("could not remove the synthetic mailbox error: %T", err)
	}
	sendCDKHTTP(t, ctx, server, "qa-beta-session", code, rid, 1002, 200, "")
}
