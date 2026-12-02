package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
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
func main() {
	_ = godotenv.Load()

	if err := logger.Init(""); err != nil {
		log.Printf("[WARN] Gagal inisialisasi file log (%v); output hanya ke console.", err)
	} else {
		defer logger.Close()
		gin.DefaultWriter = logger.Writer()
		gin.DefaultErrorWriter = logger.Writer()
	}

	log.Println("=====================================================")
	log.Println("⚡ STARTING BPI MAXIMO TO SAP GROW MIDDLEWARE ENGINE ⚡")
	log.Printf("[INFO] Direktori file log aktif: %s", logger.Dir())
	log.Println("=====================================================")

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
	// Push ke SAP, tarik finance dari SAP, jurnal inventory & tulis ke Maximo diatur per modul
	// (mode AUTO/MANUAL + interval) dari Panel > Scheduler; env lama hanya jadi nilai awal.
	modSched := service.NewModuleScheduler(pgRepo, syncSvc, finSvc)
	if err := modSched.Migrate(ctx); err != nil {
		log.Printf("[WARN] Migrasi scheduler per modul gagal: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go startPullWorker(ctx, syncSvc, pgRepo, &wg)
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
func startPullWorker(ctx context.Context, svc *service.SyncService, pgRepo *repository.PostgresRepository, wg *sync.WaitGroup) {
	defer wg.Done()

	intervalMin := 3
	if envInterval := os.Getenv("PULL_INTERVAL_MINUTES"); envInterval != "" {
		if m, err := strconv.Atoi(envInterval); err == nil && m > 0 {
			intervalMin = m
		}
	}

	initActive, initLimit := pgRepo.IsAutoPullActive(ctx)
	statusStr := "AKTIF (ON)"
	if !initActive {
		statusStr = "NONAKTIF (OFF)"
	}
	envPull := strings.TrimSpace(os.Getenv("AUTO_PULL_ENABLED"))
	if envPull == "" {
		envPull = strings.TrimSpace(os.Getenv("ENABLE_AUTO_PULL"))
	}
	sqlReady := svc != nil && svc.SQLRepo != nil && svc.SQLRepo.DB != nil
	onlyTables := repository.ParseOnlyIfaceTables()
	ignoreTables := repository.ParseIgnoredIfaceTables()
	log.Printf("[WORKER] Pull Worker aktif (Interval: %d Menit, Status Auto-Pull: %s, ENV AUTO_PULL_ENABLED=%q, BatchLimit: %d, SQLServerConfigured: %v, OnlyTables: %v, IgnoreTables: %v)...", intervalMin, statusStr, envPull, initLimit, sqlReady, onlyTables, ignoreTables)

	ticker := time.NewTicker(time.Duration(intervalMin) * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if pgRepo.Pool == nil {
				log.Println("[WARN] [WORKER-PULL] PostgreSQL Staging Pool belum terhubung, siklus dilewati.")
				continue
			}

			// Pengecekan status dinamis: Apakah fitur Auto-Pull ON atau OFF (via .env atau Panel)
			isActive, dbLimit := pgRepo.IsAutoPullActive(ctx)
			if !isActive {
				log.Println("[WORKER-PULL] Auto get data dari Maximo sedang NONAKTIF / OFF (via .env atau Panel). Siklus penarikan otomatis dilewati.")
				continue
			}
			if svc == nil || svc.SQLRepo == nil || svc.SQLRepo.DB == nil {
				log.Println("[WARN] [WORKER-PULL] SQL Server Maximo tidak aktif (Mock Mode / SQL_CONN_STRING kosong), penarikan dilewati.")
				continue
			}

			pullLimit := dbLimit
			if pullLimit <= 0 {
				pullLimit = 1
			}
			if envLimit := os.Getenv("PULL_BATCH_LIMIT"); envLimit != "" {
				if l, err := strconv.Atoi(envLimit); err == nil && l > 0 {
					pullLimit = l
				}
			}

			pulled, transformed := svc.PullDataFromSQLServer(ctx, pullLimit)
			if pulled > 0 {
				log.Printf("[WORKER-PULL] Berhasil menarik %d record dari SQL Server (Transformed: %d).", pulled, transformed)
			} else {
				log.Println("[WORKER-PULL] Siklus cek antrean Maximo selesai: 0 record baru.")
			}
		}
	}
}



