package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeAppEnv(t *testing.T) {
	cases := map[string]string{
		"":           "dev",
		"dev":        "dev",
		"DEV":        "dev",
		"uat":        "dev",
		"live":       "live",
		"LIVE":       "live",
		"production": "live",
		"Production": "live",
	}
	for in, want := range cases {
		if got := normalizeAppEnv(in); got != want {
			t.Errorf("normalizeAppEnv(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsDevDatabaseDSN(t *testing.T) {
	if !isDevDatabaseDSN("postgres://postgres:postgres123@localhost:5432/bpi_middleware_db?sslmode=disable") {
		t.Fatal("expected postgres URL targeting bpi_middleware_db to be flagged")
	}
	if !isDevDatabaseDSN("host=localhost port=5432 user=postgres dbname=bpi_middleware_db sslmode=disable") {
		t.Fatal("expected keyword/value DSN targeting bpi_middleware_db to be flagged")
	}
	if isDevDatabaseDSN("postgres://postgres:postgres123@localhost:5432/bpi_middleware_live?sslmode=disable") {
		t.Fatal("live database bpi_middleware_live must not be flagged as Dev DB")
	}
}

func TestValidateLiveEnv(t *testing.T) {
	valid := map[string]string{
		"SAP_BASE_URL":    "https://my999999-api.s4hana.cloud.sap",
		"SQL_CONN_STRING": "sqlserver://sa:pass@10.0.0.2:1433?database=MAXIMO",
		"ENGINE_API_KEY":  "",
		"PG_CONN_STRING":  "postgres://postgres:pass@10.0.0.3:5432/bpi_middleware_live?sslmode=require",
	}
	getenv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	if err := validateLiveEnv(getenv(valid)); err != nil {
		t.Fatalf("expected valid live config (including optional ENGINE_API_KEY), got %v", err)
	}

	badCases := []struct {
		key, val, wantSub string
	}{
		{"SAP_BASE_URL", "", "SAP_BASE_URL"},
		{"SAP_BASE_URL", "mock", "SAP_BASE_URL"},
		{"SQL_CONN_STRING", "", "SQL_CONN_STRING"},
		{"PG_CONN_STRING", "", "PG_CONN_STRING"},
		{"PG_CONN_STRING", "postgres://u:p@localhost:5432/bpi_middleware_db?sslmode=disable", "bpi_middleware_db"},
	}
	for _, tc := range badCases {
		m := make(map[string]string, len(valid))
		for k, v := range valid {
			m[k] = v
		}
		m[tc.key] = tc.val
		err := validateLiveEnv(getenv(m))
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("case (%s=%q): expected error containing %q, got %v", tc.key, tc.val, tc.wantSub, err)
		}
	}
}

func TestLoadEnvFiles_OverrideOrder(t *testing.T) {
	dir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("TEST_LOAD_KEY=from_default\nTEST_FALLBACK_KEY=only_in_default\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.live"), []byte("TEST_LOAD_KEY=from_live\n"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("APP_ENV", "production")
	// Clear target keys first so godotenv.Load populates them and t.Cleanup restores original env.
	t.Setenv("TEST_LOAD_KEY", "")
	_ = os.Unsetenv("TEST_LOAD_KEY")
	t.Setenv("TEST_FALLBACK_KEY", "")
	_ = os.Unsetenv("TEST_FALLBACK_KEY")

	gotEnv := loadEnvFiles()
	if gotEnv != "live" {
		t.Fatalf("expected live, got %q", gotEnv)
	}
	if got := os.Getenv("TEST_LOAD_KEY"); got != "from_live" {
		t.Fatalf("expected .env.live to take precedence over .env, got %q", got)
	}
	if got := os.Getenv("TEST_FALLBACK_KEY"); got != "only_in_default" {
		t.Fatalf("expected fallback from .env, got %q", got)
	}
}
