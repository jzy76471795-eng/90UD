package manager

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestDeliveredAnnouncementUsesReadOnlyPoll(t *testing.T) {
	s, manager := newTestService(t)
	db := s.store.db
	db.SetMaxOpenConns(1)
	const section = "announcement.navigation"
	if _, err := db.Exec(`
		CREATE TABLE manager_job_rules(section TEXT PRIMARY KEY,value_json TEXT,baseline_id INTEGER,revision INTEGER);
		CREATE TABLE manager_job_failures(section TEXT PRIMARY KEY,message TEXT,updated_at TEXT);
		CREATE TABLE manager_job_receipts(section TEXT,target_id INTEGER,period TEXT,result_json TEXT,created_at TEXT,
			PRIMARY KEY(section,target_id,period));
		CREATE TABLE gmkit_announcements(content TEXT,color TEXT,source TEXT,created_at TEXT,expires_at TEXT);
		INSERT INTO manager_job_rules VALUES('announcement.navigation','{"enabled":true,"interval":60,"content":"isolated notice"}',0,1);
		INSERT INTO manager_job_rules VALUES('announcement.chat','{"enabled":false}',0,1);
	`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Unix(1_797_426_000, 0)
	if err := s.runJobs(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 12; i++ {
		if err := s.runJobs(ctx, now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatalf("delivered rule should poll successfully without a write transaction: %v", err)
		}
	}
	if _, err := db.Exec("PRAGMA query_only=OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO manager_job_failures VALUES(?,?,?)", section, "isolated recovery test", gameStamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.runJobs(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := number(t, db, "SELECT count(*) FROM gmkit_announcements"); got != 2 {
		t.Fatalf("got %d notices across two periods", got)
	}
	if got := number(t, db, "SELECT count(*) FROM manager_job_failures"); got != 0 {
		t.Fatalf("recovered failure was not cleared: %d", got)
	}
	status, result := call(t, manager, "GET", "/manage/v1/jobs?section="+section, "", nil)
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, result)
	}
	items := result["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["delivered"] != float64(2) {
		t.Fatalf("status must return the selected rule and receipt count: %v", result)
	}
}
