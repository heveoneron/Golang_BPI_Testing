package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeAppEnv(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "dev"},
		{"   ", "dev"},
		{"dev", "dev"},
		{"DEV", "dev"},
		{"uat", "uat"},
		{"live", "live"},
		{"LIVE", "live"},
		{"production", "live"},
		{" Production ", "live"},
	}

	for _, tc := range cases {
		if got := NormalizeAppEnv(tc.in); got != tc.want {
			t.Errorf("NormalizeAppEnv(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestValidateLiveConfig(t *testing.T) {
	t.Run("dev mode allows default values", func(t *testing.T) {
		t.Setenv("APP_ENV", "dev")
		t.Setenv("DB_NAME", "bpi_middleware_db")
		t.Setenv("ENGINE_API_KEY", "")
		t.Setenv("SESSION_SECRET", "")

		if err := ValidateLiveConfig(); err != nil {
			t.Fatalf("expected nil error in dev mode, got %v", err)
		}
	})

	t.Run("live mode rejects dev database name", func(t *testing.T) {
		t.Setenv("APP_ENV", "live")
		t.Setenv("DB_NAME", "bpi_middleware_db")
		t.Setenv("ENGINE_API_KEY", "live-engine-key-123")
		t.Setenv("SESSION_SECRET", "super-strong-live-secret-xyz")

		if err := ValidateLiveConfig(); err == nil {
			t.Fatal("expected error when DB_NAME is bpi_middleware_db in live mode")
		}
	})

	t.Run("live mode rejects empty DB_NAME defaulting to dev db", func(t *testing.T) {
		t.Setenv("APP_ENV", "production")
		t.Setenv("DB_NAME", "")
		t.Setenv("ENGINE_API_KEY", "live-engine-key-123")
		t.Setenv("SESSION_SECRET", "super-strong-live-secret-xyz")

		if err := ValidateLiveConfig(); err == nil {
			t.Fatal("expected error when DB_NAME is empty in live mode")
		}
	})

	t.Run("live mode allows empty ENGINE_API_KEY on VPN-private server", func(t *testing.T) {
		t.Setenv("APP_ENV", "live")
		t.Setenv("DB_NAME", "bpi_middleware_live")
		t.Setenv("ENGINE_API_KEY", "")
		t.Setenv("SESSION_SECRET", "super-strong-live-secret-xyz")

		if err := ValidateLiveConfig(); err != nil {
			t.Fatalf("expected empty ENGINE_API_KEY to be allowed in live mode, got %v", err)
		}
	})

	t.Run("live mode rejects empty or default SESSION_SECRET", func(t *testing.T) {
		for _, badSecret := range []string{
			"",
			"kunci_rahasia_bpi_panel_2026",
			"kunci_rahasia_admin",
			"REPLACE_WITH_SECRET",
			"your_session_secret",
		} {
			t.Setenv("APP_ENV", "live")
			t.Setenv("DB_NAME", "bpi_middleware_live")
			t.Setenv("ENGINE_API_KEY", "live-engine-key-123")
			t.Setenv("SESSION_SECRET", badSecret)

			if err := ValidateLiveConfig(); err == nil {
				t.Fatalf("expected error for insecure SESSION_SECRET %q in live mode", badSecret)
			}
		}
	})

	t.Run("live mode passes with valid isolated config", func(t *testing.T) {
		t.Setenv("APP_ENV", "production")
		t.Setenv("DB_NAME", "bpi_middleware_live")
		t.Setenv("ENGINE_API_KEY", "live-engine-key-123")
		t.Setenv("SESSION_SECRET", "9f2c8d1e7b4a6c305e8f9a1b2c3d4e5f")

		if err := ValidateLiveConfig(); err != nil {
			t.Fatalf("expected valid live config to pass, got %v", err)
		}
	})
}

func TestLoadEnv_Precedence(t *testing.T) {
	tmpDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	if err := os.WriteFile(filepath.Join(tmpDir, ".env.live"), []byte("TEST_PANEL_ENV_KEY=from_live\nTEST_PANEL_LIVE_ONLY=yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, ".env"), []byte("TEST_PANEL_ENV_KEY=from_dot_env\nTEST_PANEL_BASE_ONLY=base\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("APP_ENV", "production")
	// Clear target keys after test completes
	t.Setenv("TEST_PANEL_ENV_KEY", "")
	t.Setenv("TEST_PANEL_LIVE_ONLY", "")
	t.Setenv("TEST_PANEL_BASE_ONLY", "")
	_ = os.Unsetenv("TEST_PANEL_ENV_KEY")
	_ = os.Unsetenv("TEST_PANEL_LIVE_ONLY")
	_ = os.Unsetenv("TEST_PANEL_BASE_ONLY")

	LoadEnv()

	if got := os.Getenv("TEST_PANEL_ENV_KEY"); got != "from_live" {
		t.Errorf("TEST_PANEL_ENV_KEY = %q, want %q (.env.live must load before .env)", got, "from_live")
	}
	if got := os.Getenv("TEST_PANEL_LIVE_ONLY"); got != "yes" {
		t.Errorf("TEST_PANEL_LIVE_ONLY = %q, want %q", got, "yes")
	}
	if got := os.Getenv("TEST_PANEL_BASE_ONLY"); got != "base" {
		t.Errorf("TEST_PANEL_BASE_ONLY = %q, want %q", got, "base")
	}
}
