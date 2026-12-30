package config

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

var DB *gorm.DB

// NormalizeAppEnv normalizes APP_ENV ("live"/"production" -> "live", empty -> "dev").
func NormalizeAppEnv(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "":
		return "dev"
	case "live", "production":
		return "live"
	default:
		return v
	}
}

// GetAppEnv returns the normalized active application environment ("live" or "dev"/etc.).
func GetAppEnv() string {
	return NormalizeAppEnv(os.Getenv("APP_ENV"))
}

// GetDBName returns the configured PostgreSQL database name or the dev default.
func GetDBName() string {
	dbname := strings.TrimSpace(os.Getenv("DB_NAME"))
	if dbname == "" {
		return "bpi_middleware_db"
	}
	return dbname
}

// GetSAPBaseURL returns the SAP_BASE_URL from environment if configured.
func GetSAPBaseURL() string {
	return strings.TrimSpace(os.Getenv("SAP_BASE_URL"))
}

// IsInsecureSessionSecret returns true when secret is empty or matches an example/default placeholder.
func IsInsecureSessionSecret(secret string) bool {
	s := strings.ToLower(strings.TrimSpace(secret))
	if s == "" {
		return true
	}
	insecureDefaults := map[string]bool{
		"kunci_rahasia_bpi_panel_2026": true,
		"kunci_rahasia_admin":          true,
		"secret":                       true,
		"changeme":                     true,
		"change_me":                    true,
		"change-me":                    true,
		"your_session_secret":          true,
		"dev_secret":                   true,
		"secret_key":                   true,
		"default":                      true,
	}
	if insecureDefaults[s] {
		return true
	}
	return strings.HasPrefix(s, "replace_") || strings.HasPrefix(s, "your_") || strings.HasPrefix(s, "<")
}

// LoadEnv loads .env.<APP_ENV> first if present, then .env (without overwriting existing OS env).
func LoadEnv() {
	appEnv := GetAppEnv()
	loadedAny := false

	envFile := ".env." + appEnv
	if _, err := os.Stat(envFile); err == nil {
		if err := godotenv.Load(envFile); err == nil {
			loadedAny = true
		}
	}
	if _, err := os.Stat(".env"); err == nil {
		if err := godotenv.Load(".env"); err == nil {
			loadedAny = true
		}
	}
	if !loadedAny {
		log.Println("Notice: File .env tidak ditemukan, menggunakan variabel environment sistem/docker.")
	}
}

// ValidateLiveConfig enforces fail-fast safety guards when APP_ENV resolves to "live".
func ValidateLiveConfig() error {
	if GetAppEnv() != "live" {
		return nil
	}
	dbName := GetDBName()
	if strings.EqualFold(dbName, "bpi_middleware_db") {
		return fmt.Errorf("live safety guard: DB_NAME must not be %q in live mode", dbName)
	}
	if IsInsecureSessionSecret(os.Getenv("SESSION_SECRET")) {
		return errors.New("live safety guard: SESSION_SECRET must not be empty or an insecure example default in live mode")
	}
	return nil
}

func ConnectDatabase() {
	LoadEnv()
	if err := ValidateLiveConfig(); err != nil {
		log.Fatalf("[FATAL] %v", err)
	}

	host := os.Getenv("DB_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	port := os.Getenv("DB_PORT")
	if port == "" {
		port = "5432"
	}
	user := os.Getenv("DB_USER")
	if user == "" {
		user = "postgres"
	}
	pass := os.Getenv("DB_PASSWORD")
	if pass == "" {
		pass = "postgres123"
	}
	dbname := GetDBName()

	dsn := fmt.Sprintf("host=%s user=%s password=%s dbname=%s port=%s sslmode=disable TimeZone=Asia/Jakarta",
		host, user, pass, dbname, port,
	)

	var database *gorm.DB
	var err error
	maxRetries := 15
	for i := 1; i <= maxRetries; i++ {
		database, err = gorm.Open(postgres.Open(dsn), &gorm.Config{})
		if err == nil {
			break
		}
		log.Printf("[WARN] Menunggu database PostgreSQL siap (%d/%d): %v", i, maxRetries, err)
		time.Sleep(2 * time.Second)
	}

	if err != nil {
		log.Fatal("Gagal terhubung ke database setelah beberapa percobaan:", err)
	}

	DB = database
	fmt.Println("Berhasil terhubung ke database PostgreSQL!")
}
