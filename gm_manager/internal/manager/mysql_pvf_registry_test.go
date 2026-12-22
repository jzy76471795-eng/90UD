package manager

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

const pvfQASource = "isolated registry fixture without game resources"

func setupPVFQASource(t *testing.T, service *Service) string {
	t.Helper()
	service.config.ServerRoot = t.TempDir()
	path := filepath.Join(service.config.ServerRoot, "Script.pvf")
	if err := os.WriteFile(path, []byte(pvfQASource), 0600); err != nil {
		t.Fatal(err)
	}
	sha, _, err := fileSHA(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

type pvfQACounts struct {
	current, releases, sharedReceipts, goReceipts, managerAudit, gameAudit, revision int64
	managerConfig, nativeConfig                                                      string
}

func snapshotPVFQA(t *testing.T, db *sql.DB) pvfQACounts {
	t.Helper()
	var v pvfQACounts
	err := db.QueryRow(`SELECT
COALESCE((SELECT release_id FROM gmkit_pvf_current WHERE slot=1),0),
(SELECT COUNT(*) FROM gmkit_pvf_releases),(SELECT COUNT(*) FROM gmkit_pvf_publish_receipts),
(SELECT COUNT(*) FROM manager_requests),(SELECT COUNT(*) FROM manager_audit),(SELECT COUNT(*) FROM gmkit_audit),
COALESCE((SELECT revision FROM manager_config WHERE section='publishing'),0),
COALESCE((SELECT value_json FROM manager_config WHERE section='publishing'),''),
COALESCE((SELECT value FROM gmkit_config WHERE section='gm_manager.publishing'),'')`).Scan(
		&v.current, &v.releases, &v.sharedReceipts, &v.goReceipts, &v.managerAudit, &v.gameAudit,
		&v.revision, &v.managerConfig, &v.nativeConfig)
	if err != nil {
		t.Fatalf("cannot inspect the registry fixture: %T", err)
	}
	return v
}

func TestMySQLQAPVFRegistryPublication(t *testing.T) {
	if os.Getenv("USDOF_GO_MYSQL_PVF_QA") != "1" {
		t.Skip("requires a dedicated loopback PVF publication fixture")
	}
	schema := os.Getenv("USDOF_GO_MYSQL_PVF_SCHEMA")
	if !regexp.MustCompile(`^us90_rehearsal_go_pvf_[a-f0-9]{8}$`).MatchString(schema) {
		t.Fatal("refusing to use a non-rehearsal schema")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := openMySQLDatabase(ctx, mySQLConnectionConfig{
		Address: "127.0.0.1:13306", Database: schema, User: os.Getenv("USDOF_GO_MYSQL_QA_USER"),
		PasswordEnv: "USDOF_GO_MYSQL_QA_PASSWORD", TLSMode: "disabled",
	})
	if err != nil {
		t.Fatalf("cannot connect to the PVF rehearsal schema: %T", err)
	}
	defer db.Close()

	s, httpServer := newTestService(t)
	s.config.DirectDatabase = true
	s.mysqlPVF = &mySQLPVFRegistry{db: db}
	sourceSHA := setupPVFQASource(t, s)
	const route = "/manage/v1/pvf/releases"
	before := snapshotPVFQA(t, db)
	if before.current <= 0 || before.releases != 1 || before.sharedReceipts != 1 {
		t.Fatal("Python seed did not establish the current registry state")
	}
	status, list := call(t, httpServer, "GET", route, "", nil)
	if status != 200 || list["data"].(map[string]any)["items"].([]any)[0].(map[string]any)["current"] != true {
		t.Fatal("GET did not read the existing MySQL release pointer")
	}
	seeded := pvfRelease{Version: "go-pvf-existing", SHA: strings.Repeat("a", 64), Key: strings.Repeat("b", 96),
		URL: "https://example.test/旧版.zip", SourceSHA: sourceSHA, Confirm: true, Enabled: true}
	if status, _ = call(t, httpServer, "POST", route, "qa-pvf-existing", seeded); status != 200 || snapshotPVFQA(t, db) != before {
		t.Fatal("Go did not replay Python's canonical receipt without writing")
	}

	updated := seeded
	updated.Version, updated.SHA, updated.URL = "go-pvf-published", strings.Repeat("c", 64), "https://example.test/新版.zip"
	status, first := call(t, httpServer, "POST", route, "qa-pvf-go-ok", updated)
	if status != 200 {
		t.Fatalf("Go MySQL registry publication returned %d", status)
	}
	after := snapshotPVFQA(t, db)
	if after.current == before.current || after.releases != before.releases+1 || after.sharedReceipts != before.sharedReceipts+1 ||
		after.goReceipts != before.goReceipts+1 || after.managerAudit != before.managerAudit+1 ||
		after.gameAudit != before.gameAudit+1 || after.revision != before.revision+1 ||
		after.managerConfig != after.nativeConfig || after.managerConfig == before.managerConfig {
		t.Fatal("publication did not update the pointer, registry, config, receipts and audit together")
	}
	status, replay := call(t, httpServer, "POST", route, "qa-pvf-go-ok", updated)
	if status != 200 || !reflect.DeepEqual(first, replay) || snapshotPVFQA(t, db) != after {
		t.Fatal("same Go request was not replayed with the original response")
	}
	conflict := updated
	conflict.SHA = strings.Repeat("d", 64)
	for _, request := range []string{"qa-pvf-go-ok", "qa-pvf-go-version-conflict"} {
		if status, _ = call(t, httpServer, "POST", route, request, conflict); status != 409 || snapshotPVFQA(t, db) != after {
			t.Fatal("a changed request or an immutable version was accepted")
		}
	}
	seedConflict := seeded
	seedConflict.URL = "https://example.test/changed.zip"
	if status, _ = call(t, httpServer, "POST", route, "qa-pvf-existing", seedConflict); status != 409 {
		t.Fatal("a changed request ID owned by Python was accepted")
	}
	status, config := call(t, httpServer, "GET", "/manage/v1/config/publishing", "", nil)
	if status != 200 || config["data"].(map[string]any)["value"].(map[string]any)["update_url"] != updated.URL {
		t.Fatal("publishing config did not read back the active MySQL release URL")
	}
	if status, _ = call(t, httpServer, "PUT", "/manage/v1/config/publishing", "qa-unrouted-config", nil); status != 503 {
		t.Fatal("a publishing configuration write could bypass the injected registry")
	}
	badSource := updated
	badSource.Version, badSource.SourceSHA = "go-pvf-bad-source", strings.Repeat("e", 64)
	if status, _ = call(t, httpServer, "POST", route, "qa-pvf-bad-source", badSource); status != 409 {
		t.Fatal("PVF source binding was bypassed")
	}
	for _, address := range []string{"https://example.test:65536/wrong.zip", "https://example.test/" + strings.Repeat("a", 4096)} {
		invalid := updated
		invalid.URL = address
		if status, _ = call(t, httpServer, "POST", route, "qa-pvf-bad-address", invalid); status != 400 || snapshotPVFQA(t, db) != after {
			t.Fatal("a URL rejected by the Python registry was persisted")
		}
	}

	if _, err = db.ExecContext(ctx, "ALTER TABLE gmkit_pvf_publish_receipts ADD CONSTRAINT qa_reject_receipt CHECK(request_id <> 'qa-pvf-rollback')"); err != nil {
		t.Fatalf("cannot install the isolated receipt failure constraint: %T", err)
	}
	rollback := updated
	rollback.Version, rollback.SHA, rollback.URL = "go-pvf-rollback", strings.Repeat("f", 64), "https://example.test/retry.zip"
	if status, _ = call(t, httpServer, "POST", route, "qa-pvf-rollback", rollback); status != 503 || snapshotPVFQA(t, db) != after {
		t.Fatal("failure at the final receipt insert did not roll back all writes")
	}
	if _, err = db.ExecContext(ctx, "ALTER TABLE gmkit_pvf_publish_receipts DROP CHECK qa_reject_receipt"); err != nil {
		t.Fatalf("cannot remove the isolated receipt failure constraint: %T", err)
	}
	if status, _ = call(t, httpServer, "POST", route, "qa-pvf-rollback", rollback); status != 200 {
		t.Fatalf("retry after rollback returned %d", status)
	}
	final := snapshotPVFQA(t, db)
	if final.current == after.current || final.releases != after.releases+1 || final.sharedReceipts != after.sharedReceipts+1 {
		t.Fatal("the original request ID was not reusable after rollback")
	}
	edit := rollback
	edit.URL = "https://example.test/retry-edited.zip"
	if status, _ = call(t, httpServer, "POST", route, "qa-pvf-edit", edit); status != 200 {
		t.Fatalf("existing-version URL update returned %d", status)
	}
	edited := snapshotPVFQA(t, db)
	if edited.current != final.current || edited.releases != final.releases || edited.sharedReceipts != final.sharedReceipts+1 {
		t.Fatal("editing an existing version changed its identity or duplicated the release")
	}
	inactive := edit
	inactive.Version, inactive.SHA, inactive.Enabled = "go-pvf-inactive", strings.Repeat("9", 64), false
	if status, _ = call(t, httpServer, "POST", route, "qa-pvf-inactive", inactive); status != 200 {
		t.Fatalf("disabled-release registration returned %d", status)
	}
	inactiveState := snapshotPVFQA(t, db)
	if inactiveState.current != edited.current || inactiveState.releases != edited.releases+1 ||
		number(t, db, "SELECT COUNT(*) FROM gmkit_pvf_releases WHERE pvf_version='go-pvf-inactive' AND enabled=0") != 1 {
		t.Fatal("disabled release did not preserve the current active pointer")
	}
	if count := number(t, s.store.db, "SELECT COUNT(*) FROM manager_requests"); count != 0 {
		t.Fatal("injected PVF registry wrote into the fallback SQLite store")
	}
	t.Log("Go MySQL PVF current readback, receipt replay, conflicts, source binding, rollback, URL edit and disabled release passed")
}

func TestSQLitePVFRegistryLateWriteRollback(t *testing.T) {
	s, httpServer, _, _ := directFixture(t)
	const route = "/manage/v1/pvf/releases"
	sourceSHA := setupPVFQASource(t, s)
	before := snapshotPVFQA(t, s.store.db)
	if _, err := s.store.db.Exec(`CREATE TRIGGER qa_go_pvf_reject_audit BEFORE INSERT ON gmkit_audit
WHEN NEW.request_id='qa-sqlite-pvf-rollback' BEGIN SELECT RAISE(ABORT,'fixture failure'); END`); err != nil {
		t.Fatal(err)
	}
	body := pvfRelease{Version: "qa-sqlite-pvf-rollback", SHA: strings.Repeat("7", 64), Key: strings.Repeat("8", 96),
		URL: "https://example.test/sqlite.zip", SourceSHA: sourceSHA, Confirm: true, Enabled: true}
	if status, _ := call(t, httpServer, "POST", route, "qa-sqlite-pvf-rollback", body); status != 500 || snapshotPVFQA(t, s.store.db) != before {
		t.Fatal("existing SQLite publication did not roll back after a late failure")
	}
	if _, err := s.store.db.Exec("DROP TRIGGER qa_go_pvf_reject_audit"); err != nil {
		t.Fatal(err)
	}
	if status, _ := call(t, httpServer, "POST", route, "qa-sqlite-pvf-rollback", body); status != 200 {
		t.Fatalf("SQLite retry after rollback returned %d", status)
	}
	final := snapshotPVFQA(t, s.store.db)
	if final.current == before.current || final.releases != before.releases+1 || final.goReceipts != before.goReceipts+1 {
		t.Fatal("SQLite publication did not preserve its default registry and receipt behavior")
	}
}
