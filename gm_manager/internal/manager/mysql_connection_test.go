package manager

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestMySQLDriverConfigUsesExplicitSettings(t *testing.T) {
	const passwordEnv = "USDOF_TEST_MYSQL_CONNECTION_PASSWORD"
	const testPassword = "sample/@:?%#password"
	t.Setenv(passwordEnv, testPassword)
	config := mySQLConnectionConfig{
		Address:     "[::1]:3307",
		Database:    "game_test",
		User:        "test_reader",
		PasswordEnv: passwordEnv,
		TLSMode:     "required",
	}
	driverConfig, err := config.driverConfig()
	if err != nil {
		t.Fatal(err)
	}
	if driverConfig.Net != "tcp" || driverConfig.Addr != config.Address ||
		driverConfig.DBName != config.Database || driverConfig.User != config.User ||
		driverConfig.Passwd != testPassword || driverConfig.TLSConfig != "true" {
		t.Fatal("driver settings do not match the explicit connection configuration")
	}
	if driverConfig.ParseTime || driverConfig.InterpolateParams || driverConfig.MultiStatements {
		t.Fatal("connection unexpectedly changes legacy time decoding or SQL execution")
	}
	config.TLSMode = "disabled"
	driverConfig, err = config.driverConfig()
	if err != nil || driverConfig.TLSConfig != "false" {
		t.Fatal("explicit TLS opt-out was not applied")
	}
}

func TestMySQLDriverConfigRejectsMissingSettingsWithoutLeakingValues(t *testing.T) {
	const passwordEnv = "USDOF_TEST_MYSQL_CONNECTION_ABSENT"
	const dummy = "test-value-do-not-expose"
	t.Setenv(passwordEnv, dummy)
	if err := os.Unsetenv(passwordEnv); err != nil {
		t.Fatal(err)
	}
	for _, config := range []mySQLConnectionConfig{
		{},
		{Address: "[::1]:65536", Database: dummy, User: dummy, PasswordEnv: passwordEnv, TLSMode: "required"},
		{Address: "127.0.0.1:3307", Database: dummy, User: dummy, PasswordEnv: passwordEnv, TLSMode: "required"},
	} {
		_, err := config.driverConfig()
		if err == nil || strings.Contains(err.Error(), dummy) || strings.Contains(err.Error(), passwordEnv) {
			t.Fatal("connection settings were accepted or exposed unexpectedly")
		}
	}
	t.Setenv(passwordEnv, dummy)
	config := mySQLConnectionConfig{Address: "127.0.0.1:3307", Database: dummy, User: dummy, PasswordEnv: passwordEnv}
	if _, err := config.driverConfig(); err == nil || strings.Contains(err.Error(), dummy) {
		t.Fatal("unspecified TLS mode was accepted or configuration was exposed")
	}
}

func TestOpenMySQLDatabaseRespectsCancelledContext(t *testing.T) {
	const passwordEnv = "USDOF_TEST_MYSQL_CONNECTION_CANCELLED"
	t.Setenv(passwordEnv, "unused-test-password")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	db, err := openMySQLDatabase(ctx, mySQLConnectionConfig{
		Address: "127.0.0.1:3307", Database: "test_only", User: "test_only", PasswordEnv: passwordEnv, TLSMode: "required",
	})
	if db != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled context did not prevent connection setup")
	}
}
