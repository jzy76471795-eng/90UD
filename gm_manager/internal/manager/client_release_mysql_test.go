package manager

import (
	"context"
	"net/http/httptest"
	"os"
	"regexp"
	"testing"
	"time"
)

func TestMySQLManagedClientReleaseLifecycle(t *testing.T) {
	withMySQLClientRelease(t, runClientReleaseLifecycle)
}

func TestMySQLURLOnlyClientReleaseSequence(t *testing.T) {
	withMySQLClientRelease(t, runURLOnlyClientReleaseSequence)
}

func withMySQLClientRelease(t *testing.T, run func(*testing.T, *Service, *httptest.Server)) {
	schema := os.Getenv("US90_CLIENT_RELEASE_TEST_SCHEMA")
	if schema == "" {
		t.Skip("requires dedicated loopback MySQL release fixture")
	}
	if !regexp.MustCompile("^us90_rehearsal_client_[a-f0-9]{8}$").MatchString(schema) {
		t.Fatal("release test refuses a non-isolated MySQL schema")
	}
	config := mySQLConnectionConfig{Address: "127.0.0.1:13326", Database: schema, User: "client_release_test",
		PasswordEnv: "US90_CLIENT_RELEASE_TEST_PASSWORD", TLSMode: "disabled"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := openMySQLDatabase(ctx, config)
	if err != nil {
		t.Fatalf("isolated MySQL connection: %T", err)
	}
	defer db.Close()
	s, server := newTestService(t)
	s.config.DirectDatabase = true
	s.config.MySQLRehearsal = &config
	previousDB := s.store.db
	s.store.db = db
	defer func() { s.store.db = previousDB }()
	s.mysqlPVF = &mySQLPVFRegistry{db: db}
	run(t, s, server)
}
