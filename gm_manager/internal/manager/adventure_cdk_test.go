package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"newadmin/internal/adminapi"
)

func TestAdvancedExplorerCDKAtomicActivation(t *testing.T) {
	l, aid, cid := launcherFixture(t)
	s := l.manager
	httpServer := httptest.NewServer(s.Handler())
	t.Cleanup(httpServer.Close)
	local := time.Now().In(time.FixedZone("Asia/Shanghai", 8*3600))
	start := time.Date(local.Year(), local.Month(), local.Day(), 6, 0, 0, 0, local.Location()).AddDate(0, 0, -21)
	window := start.AddDate(0, 0, 100)
	name := "探险记专用测试"
	req := adminapi.CodeRequest{Kind: "cdk", Name: name, Quantity: 3, AdventureAdvanced: true}
	path := "/manage/v1/codes"
	if status, _ := call(t, httpServer, "POST", path, "closed-window-generation", req); status != 409 {
		t.Fatalf("generated in an unconfigured window, HTTP %d", status)
	}
	s.config.AdventureSeasonStart = start.Format(time.RFC3339)
	s.config.AdventureSeasonEnd = window.Format(time.RFC3339)
	req.Reward.Points = 1000
	if status, _ := call(t, httpServer, "POST", path, "incorrect-composite-code", req); status != 400 {
		t.Fatalf("mixed a dedicated code with ordinary rewards, HTTP %d", status)
	}
	req.Reward = adminapi.Reward{}
	status, generated := call(t, httpServer, "POST", path, "three-season-codes", req)
	if status != 200 {
		t.Fatal(status, generated)
	}
	batch := generated["data"].([]any)
	ids := make([]string, len(batch))
	for i, value := range batch {
		row := value.(map[string]any)
		ids[i] = row["code"].(string)
		if len(ids[i]) != 16 || row["adventure_season_start"] != float64(start.Unix()) {
			t.Fatal("generation omitted the native code or its season")
		}
	}
	status, catalog := call(t, httpServer, "GET", path+"?kind=cdk&keyword="+name, "", nil)
	if status != 200 || catalog["data"].(map[string]any)["total"] != float64(3) {
		t.Fatal("generated codes missing from the management catalog", status)
	}
	for _, value := range catalog["data"].(map[string]any)["items"].([]any) {
		if value.(map[string]any)["adventure_season_start"] != float64(start.Unix()) {
			t.Fatal("catalog omitted the campaign season")
		}
	}

	db := s.store.db
	used := func(code string) int64 {
		return number(t, db, "SELECT used FROM gmkit_cdks WHERE code=?", code)
	}
	entitlements := func() int64 {
		return number(t, db, "SELECT COUNT(*) FROM adventure_cn_advanced_entitlements WHERE activity_start=? AND account_id=?", start.Unix(), aid)
	}
	if _, err := db.Exec(`CREATE TRIGGER qa_reject_adventure_mail BEFORE INSERT ON gmkit_mails
		WHEN NEW.title='阿拉德探险记' BEGIN SELECT RAISE(ABORT,'mail failure'); END`); err != nil {
		t.Fatal(err)
	}
	redeemLauncher := func(account int, code, requestID string) (any, error) {
		body, _ := json.Marshal(map[string]any{"code": code, "character_id": cid, "request_id": requestID})
		request := httptest.NewRequest("POST", "https://localhost/launcher/v1/cdk/redemptions", bytes.NewReader(body))
		return l.redeemWithRefresh(context.Background(), request, account, false)
	}
	mailCount := number(t, db, "SELECT COUNT(*) FROM gmkit_mails WHERE character_id=?", cid)
	if _, err := redeemLauncher(aid+100000, ids[0], strings.Repeat("a", 32)); err == nil || used(ids[0]) != 0 {
		t.Fatal("foreign ownership accepted")
	}
	if _, err := redeemLauncher(aid, ids[0], strings.Repeat("a", 32)); err == nil || used(ids[0]) != 0 || entitlements() != 0 {
		t.Fatal("mail failure did not roll back the entitlement and code counter")
	}
	if _, err := db.Exec("DROP TRIGGER qa_reject_adventure_mail"); err != nil {
		t.Fatal(err)
	}
	receipt := couponData(t, s, aid, cid, ids[0])
	retry := couponData(t, s, aid, cid, ids[0])
	if receipt["result"].(map[string]any)["adventureAdvanced"] != true ||
		jsonText(receipt) != jsonText(retry) || used(ids[0]) != 1 || entitlements() != 1 ||
		number(t, db, "SELECT COUNT(*) FROM gmkit_mails WHERE character_id=?", cid) != mailCount+1 {
		t.Fatal("native coupon activation or retry was not exactly once")
	}
	if _, err := redeemLauncher(aid, ids[1], strings.Repeat("b", 32)); nativeCouponFailure(err) != 1 || used(ids[1]) != 0 {
		t.Fatal("a second code was consumed for an already qualified account")
	}
	s.config.AdventureSeasonStart = window.Format(time.RFC3339)
	s.config.AdventureSeasonEnd = window.AddDate(0, 0, 100).Format(time.RFC3339)
	if _, err := redeemLauncher(aid, ids[2], strings.Repeat("c", 32)); err == nil || used(ids[2]) != 0 {
		t.Fatal("a code was consumed outside its season")
	}
}
