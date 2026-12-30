package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/controller"
	"golang-bpi-testing/internal/logger"
	"golang-bpi-testing/internal/repository"
	"golang-bpi-testing/internal/routes"
	"golang-bpi-testing/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
	_ "github.com/microsoft/go-mssqldb"
)

// @title           BPI Maximo to SAP Grow Middleware Engine API
// @version         1.0
// @description     Middleware integrasi enterprise: IBM Maximo <-> PostgreSQL Staging & State Machine <-> SAP Grow S/4HANA Cloud OData.
// @contact.name    BPI Middleware Development Team
// @host            
// @BasePath        /api/v1
// @schemes         http https
// @securityDefinitions.apikey ApiKeyAuth
// @in              header
// @name            X-API-Key
// @description     Masukkan nilai ENGINE_API_KEY dari .env (wajib saat APP_ENV=live)
// @Security        ApiKeyAuth
func normalizeAppEnv(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "live", "production":
		return "live"
	default:
		return "dev"
	}
}

func loadEnvFiles() string {
	appEnv := normalizeAppEnv(os.Getenv("APP_ENV"))
	envFile := ".env." + appEnv
	if _, err := os.Stat(envFile); err == nil {
		_ = godotenv.Load(envFile)
	}
	_ = godotenv.Load()
	return normalizeAppEnv(os.Getenv("APP_ENV"))
}

func extractPGDatabase(dsn string) string {
	if cfg, err := pgxpool.ParseConfig(dsn); err == nil && cfg != nil && cfg.ConnConfig != nil && cfg.ConnConfig.Database != "" {
		return cfg.ConnConfig.Database
	}
	if u, err := url.Parse(dsn); err == nil {
		if db := strings.Trim(u.Path, "/"); db != "" {
			return db
		}
	}
	return ""
}

func isDevDatabaseDSN(dsn string) bool {
	if strings.EqualFold(strings.TrimSpace(extractPGDatabase(dsn)), "bpi_middleware_db") {
		return true
	}
	lower := strings.ToLower(dsn)
	if idx := strings.Index(lower, "/bpi_middleware_db"); idx != -1 {
		rest := lower[idx+len("/bpi_middleware_db"):]
		if rest == "" || rest[0] == '?' || rest[0] == '/' || rest[0] == ' ' {
			return true
		}
	}
	return false
}

func validateLiveEnv(getenv func(string) string) error {
	var errs []string

	sapBaseURL := strings.TrimSpace(getenv("SAP_BASE_URL"))
	if sapBaseURL == "" || strings.EqualFold(sapBaseURL, "MOCK") {
		errs = append(errs, "SAP_BASE_URL must be configured and not MOCK when APP_ENV=live")
	}
	if strings.TrimSpace(getenv("SQL_CONN_STRING")) == "" {
		errs = append(errs, "SQL_CONN_STRING must be non-empty when APP_ENV=live")
	}
	pgConnString := strings.TrimSpace(getenv("PG_CONN_STRING"))
	if pgConnString == "" {
		errs = append(errs, "PG_CONN_STRING must be non-empty when APP_ENV=live")
	} else if isDevDatabaseDSN(pgConnString) {
		errs = append(errs, "PG_CONN_STRING must not target Dev database bpi_middleware_db when APP_ENV=live")
	}

	if len(errs) > 0 {
		return fmt.Errorf("live environment startup blocked: %s", strings.Join(errs, "; "))
	}
	return nil
}

func main() {
	appEnv := loadEnvFiles()

	if err := logger.Init(""); err != nil {
		log.Printf("[WARN] Gagal inisialisasi file log (%v); output hanya ke console.", err)
	} else {
		defer logger.Close()
		gin.DefaultWriter = logger.Writer()
		gin.DefaultErrorWriter = logger.Writer()
	}

	log.Println("=====================================================")
	log.Println("⚡ STARTING BPI MAXIMO TO SAP GROW MIDDLEWARE ENGINE ⚡")
	log.Printf("[INFO] Active environment (APP_ENV): %s", appEnv)
	log.Printf("[INFO] Direktori file log aktif: %s", logger.Dir())
	log.Println("=====================================================")

	if appEnv == "live" {
		if err := validateLiveEnv(os.Getenv); err != nil {
			log.Fatalf("[FATAL] %v", err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Inisialisasi Database PostgreSQL
	pgConnString := os.Getenv("PG_CONN_STRING")
	if pgConnString == "" {
		pgConnString = "postgres://postgres:postgres123@localhost:5432/bpi_middleware_db?sslmode=disable"
	}

	// Pool yang gagal ping ditutup DAN di-nil-kan; sebelumnya pool tertutup tetap dipakai worker
	// (pgRepo.Pool != nil) sehingga semua query gagal terus.
	var pgPool *pgxpool.Pool
	var err error
	for i := 1; i <= 15; i++ {
		var p *pgxpool.Pool
		p, err = pgxpool.New(ctx, pgConnString)
		if err == nil {
			if err = p.Ping(ctx); err == nil {
				pgPool = p
				log.Println("[INFO] Terhubung ke PostgreSQL Staging Engine.")
				break
			}
			p.Close()
		}
		log.Printf("[WARN] Menunggu PostgreSQL Staging Engine (%d/15): %v", i, err)
		time.Sleep(2 * time.Second)
	}
	if pgPool == nil {
		// Jangan cetak connection string (berisi password).
		log.Printf("[ERROR] PostgreSQL tidak dapat dihubungi setelah 15 percobaan: %v. Engine berjalan tanpa database (API mengembalikan 503).", err)
	}

	// 2. Inisialisasi Database SQL Server 2012 (Maximo Staging DB)
	sqlConnString := os.Getenv("SQL_CONN_STRING")
	var sqlDB *sql.DB
	if sqlConnString != "" {
		sqlDB, err = sql.Open("sqlserver", sqlConnString)
		if err != nil {
			log.Printf("[ERROR] SQL Server DSN tidak valid / gagal dibuka: %v", err)
		} else {
			// Batasi umur & idle connection pool SQL Server agar socket stale akibat firewall/VPN cepat direfresh (cegah wsarecv timeout).
			sqlDB.SetMaxOpenConns(10)
			sqlDB.SetMaxIdleConns(5)
			sqlDB.SetConnMaxIdleTime(2 * time.Minute)
			sqlDB.SetConnMaxLifetime(15 * time.Minute)

			pingCtx, pingCancel := context.WithTimeout(ctx, 3*time.Second)
			if pingErr := sqlDB.PingContext(pingCtx); pingErr != nil {
				log.Printf("[ERROR] SQL Server Maximo belum dapat dihubungi saat startup (%v). Pull Worker tetap jalan & akan retry otomatis tiap siklus.", pingErr)
			} else {
				log.Println("[INFO] Terhubung ke SQL Server Maximo (Ping OK).")
			}
			pingCancel()
		}
	} else {
		log.Println("[WARN] SQL_CONN_STRING tidak diatur. Menggunakan Mock Mode untuk SQL Server.")
	}

	// 3. Inisialisasi SAP Grow OData Client
	sapBaseURL := os.Getenv("SAP_BASE_URL")
	if sapBaseURL == "" {
		sapBaseURL = "MOCK" // Default ke Mock saat testing lokal
	}
	sapUser := os.Getenv("SAP_USER")
	sapPass := os.Getenv("SAP_PASS")
	sapClient := client.NewSAPClient(sapBaseURL, sapUser, sapPass)

	// 4. Inisialisasi Repositori & Service
	sqlRepo := repository.NewSQLServerRepository(sqlDB)
	pgRepo := repository.NewPostgresRepository(pgPool)
	syncSvc := service.NewSyncService(sqlRepo, pgRepo, sapClient)
	finSvc := service.NewFinanceService(pgRepo, sapClient)
	finSvc.SyncSvc = syncSvc
	syncSvc.FinSvc = finSvc
	if sqlDB != nil {
		finSvc.MaximoWriter = sqlRepo // tulis invoice/jurnal SAP ke dbo.mxinvoice
		finSvc.InventoryReader = sqlRepo
	}

	// 4b. Migrasi tabel & endpoint RICEF 1-9 (idempotent)
	if pgRepo.Pool != nil {
		if err := pgRepo.MigrateFinance(ctx); err != nil {
			log.Printf("[ERROR] Migrasi finance (RICEF 1-9) gagal: %v", err)
		} else {
			log.Println("[INFO] Migrasi finance (RICEF 1-9) selesai.")
		}
	}

	// 5. Jalankan Background Worker (Pull Maximo, Push SAP, Finance Pull SAP)
	// Tarik antrean Maximo, push ke SAP, tarik finance dari SAP, jurnal inventory & tulis ke Maximo diatur per
	// modul (mode Otomatis/Real time/Manual + interval) dari Panel > Scheduler; env lama hanya jadi nilai awal.
	modSched := service.NewModuleScheduler(pgRepo, syncSvc, finSvc)
	if err := modSched.Migrate(ctx); err != nil {
		log.Printf("[WARN] Migrasi scheduler per modul gagal: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go modSched.Start(ctx, &wg)

	// 6. Jalankan HTTP API Server
	webCtrl := controller.NewWebController(pgRepo, syncSvc)
	if !strings.EqualFold(os.Getenv("FIN_EXRATE_AUTO_PUSH"), "false") {
		webCtrl.OnExchangeRatesSaved = func(reqCtx context.Context, headerID int64) (*service.ExchangeRateQueueResult, error) {
			res, err := finSvc.QueueExchangeRateReceipt(reqCtx, headerID)
			if err != nil {
				log.Printf("[WARN] Antre kiriman kurs #%d ke SAP gagal: %v", headerID, err)
			} else {
				log.Printf("[INFO] Kiriman kurs #%d diantre ke SAP: %v (dilewati: %v)", headerID, res.Queued, res.SkippedCurrencies)
			}
			return res, err
		}
	}
	router := routes.SetupRouter(webCtrl)
	finCtrl := controller.NewFinanceController(finSvc)
	finCtrl.Scheduler = modSched
	routes.RegisterFinanceRoutes(router, finCtrl)

	appPort := os.Getenv("APP_PORT")
	if appPort == "" {
		appPort = "8085"
	}

	log.Printf("[INFO] Swagger OpenAPI UI: http://localhost:%s/swagger/index.html", appPort)

	srv := &http.Server{
		Addr:    ":" + appPort,
		Handler: router,
	}

	go func() {
		log.Printf("[INFO] HTTP API Server mendengarkan di port :%s", appPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Listen error: %s\n", err)
		}
	}()

	// Graceful Shutdown Handler
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("[INFO] Mematikan service secara graceful...")
	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	_ = srv.Shutdown(shutdownCtx)
	wg.Wait()
	log.Println("[INFO] Engine berhasil dimatikan dengan aman.")
}

// Background Worker 1: Pull dari SQL Server & Transform ke Core Documents



