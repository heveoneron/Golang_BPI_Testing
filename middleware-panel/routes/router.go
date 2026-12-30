package routes

import (
	"html/template"
	"log"
	"middleware-panel/config"
	"middleware-panel/controllers"
	"middleware-panel/repository"
	"middleware-panel/services"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/render"
	"gorm.io/gorm"
)

// envHTMLRender wraps Gin's HTMLRender so every rendered template automatically receives
// AppEnv, ActiveDBName, DBName, SAPBaseURL, EnginePort, and EnginePublicURL without missing any page.
type envHTMLRender struct {
	base           render.HTMLRender
	sapBaseURLFunc func() string
}

func resolveEnginePublicURL() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("MIDDLEWARE_PUBLIC_URL")), "/")
}

func resolveEnginePort(appEnv string) string {
	if pub := resolveEnginePublicURL(); pub != "" {
		if u, err := url.Parse(pub); err == nil && u.Port() != "" {
			return u.Port()
		}
	}
	if p := strings.TrimSpace(os.Getenv("MIDDLEWARE_PORT")); p != "" {
		return p
	}
	for _, key := range []string{"MIDDLEWARE_API_URL", "API_URL"} {
		if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
			if u, err := url.Parse(raw); err == nil && u.Port() != "" {
				return u.Port()
			}
		}
	}
	if appEnv == "live" {
		return "8086"
	}
	return "8085"
}

func enrichTemplateMap(src map[string]any, appEnv, dbName, sapBase string) gin.H {
	enriched := make(gin.H, len(src)+6)
	for k, val := range src {
		enriched[k] = val
	}
	if _, ok := enriched["AppEnv"]; !ok {
		enriched["AppEnv"] = appEnv
	}
	if _, ok := enriched["ActiveDBName"]; !ok {
		enriched["ActiveDBName"] = dbName
	}
	if _, ok := enriched["DBName"]; !ok {
		enriched["DBName"] = dbName
	}
	if _, ok := enriched["SAPBaseURL"]; !ok {
		if gb, hasGB := enriched["GlobalBaseURL"].(string); hasGB && strings.TrimSpace(gb) != "" {
			enriched["SAPBaseURL"] = strings.TrimSpace(gb)
		} else {
			enriched["SAPBaseURL"] = sapBase
		}
	}
	if _, ok := enriched["EnginePort"]; !ok {
		enriched["EnginePort"] = resolveEnginePort(appEnv)
	}
	if _, ok := enriched["EnginePublicURL"]; !ok {
		enriched["EnginePublicURL"] = resolveEnginePublicURL()
	}
	return enriched
}

func (e *envHTMLRender) Instance(name string, data any) render.Render {
	sapBase := ""
	if e.sapBaseURLFunc != nil {
		sapBase = e.sapBaseURLFunc()
	}

	appEnv := config.GetAppEnv()
	dbName := config.GetDBName()

	switch v := data.(type) {
	case nil:
		data = enrichTemplateMap(nil, appEnv, dbName, sapBase)
	case gin.H:
		data = enrichTemplateMap(v, appEnv, dbName, sapBase)
	case map[string]any:
		data = enrichTemplateMap(v, appEnv, dbName, sapBase)
	}

	return e.base.Instance(name, data)
}

// requireMenuGuard returns a Gin middleware ensuring the authenticated user has access to menuKey.
func requireMenuGuard(menuKey string) gin.HandlerFunc {
	return func(c *gin.Context) {
		session := sessions.Default(c)
		userId := session.Get("user_id")
		if userId == nil {
			if strings.HasPrefix(c.Request.URL.Path, "/api/") || strings.HasPrefix(c.Request.URL.Path, "/sync/") || strings.HasPrefix(c.Request.URL.Path, "/documents/") {
				c.JSON(http.StatusUnauthorized, gin.H{"status": "error", "message": "Session expired. Please sign in again."})
			} else {
				c.Redirect(http.StatusFound, "/login")
			}
			c.Abort()
			return
		}

		role, _ := session.Get("role").(string)
		if role == "admin" {
			c.Next()
			return
		}

		allowed, _ := session.Get("allowed_menus").(string)
		if allowed == "*" || allowed == "" {
			c.Next()
			return
		}

		parts := strings.Split(allowed, ",")
		hasAccess := false
		for _, p := range parts {
			if strings.TrimSpace(p) == menuKey {
				hasAccess = true
				break
			}
		}

		if !hasAccess {
			if strings.HasPrefix(c.Request.URL.Path, "/api/") || strings.HasPrefix(c.Request.URL.Path, "/sync/") || strings.HasPrefix(c.Request.URL.Path, "/documents/") {
				c.JSON(http.StatusForbidden, gin.H{
					"status":  "error",
					"message": "Access denied: your account cannot use " + menuKey,
				})
			} else {
				fallback := "/dashboard"
				if menuKey == "dashboard" {
					fallback = getFirstAllowedPath(allowed)
				}
				c.Redirect(http.StatusFound, fallback+"?err=unauthorized")
			}
			c.Abort()
			return
		}

		c.Next()
	}
}

func getFirstAllowedPath(allowed string) string {
	parts := strings.Split(allowed, ",")
	for _, p := range parts {
		switch strings.TrimSpace(p) {
		case "dashboard":
			return "/dashboard"
		case "finance":
			return "/finance"
		case "exchange_rates":
			return "/exchange-rates"
		case "uom_mapping":
			return "/uom-mapping"
		case "bp_group_mapping", "recon_account_mapping":
			return "/recon-account-mapping"
		case "material_mapping":
			return "/material-mapping"
		case "vendor_master":
			return "/vendor-master"
		case "config":
			return "/config"
		case "sap_endpoints":
			return "/sap-endpoints"
		case "default_values":
			return "/default-values"
		case "close_period":
			return "/close-period"
		case "po_outstanding":
			return "/po-outstanding"
		case "table_mapping":
			return "/table-api-mapping"
		case "scheduler":
			return "/scheduler-config"
		case "backup":
			return "/backup-config"
		case "users":
			return "/users"
		}
	}
	return "/login"
}

func SetupRouter(db *gorm.DB) *gin.Engine {
	r := gin.Default()

	// 1. Ambil Port yang sedang digunakan oleh instance ini
	port := os.Getenv("APP_PORT")
	if port == "" {
		port = "8091" // Fallback ke dev port
	}

	// 2. Buat nama cookie sesi menjadi SANGAT SPESIFIK berdasarkan port
	// Hasil: "mw_session_8091", "mw_session_8092", "mw_session_8093"
	sessionName := "mw_session_" + port

	sessionSecret := strings.TrimSpace(os.Getenv("SESSION_SECRET"))
	if config.GetAppEnv() == "live" && config.IsInsecureSessionSecret(sessionSecret) {
		log.Fatalf("[FATAL] live safety guard: SESSION_SECRET must not be empty or an insecure example default in live mode")
	}
	if sessionSecret == "" {
		sessionSecret = "kunci_rahasia_admin"
	}

	store := cookie.NewStore([]byte(sessionSecret))
	store.Options(sessions.Options{MaxAge: 3600, Path: "/", HttpOnly: true})
	r.Use(sessions.Sessions(sessionName, store))

	// Static & Templates
	r.SetFuncMap(template.FuncMap{
		"add": func(a, b int) int { return a + b },
	})
	r.Static("/static", "./static")
	r.LoadHTMLGlob("templates/*")
	sapEndpointRepo := repository.NewSAPEndpointRepository(db)
	sapEndpointService := services.NewSAPEndpointService(sapEndpointRepo)
	r.HTMLRender = &envHTMLRender{
		base: r.HTMLRender,
		sapBaseURLFunc: func() string {
			if db != nil {
				if base, err := sapEndpointService.GetGlobalBaseURL(); err == nil && strings.TrimSpace(base) != "" {
					return strings.TrimSpace(base)
				}
			}
			return config.GetSAPBaseURL()
		},
	}
	r.GET("/", func(c *gin.Context) { c.Redirect(302, "/login") })

	// 0. User Access Domain
	userRepo := repository.NewUserRepository(db)
	userService := services.NewUserService(userRepo)
	userController := controllers.NewUserController(userService)

	// 1. Auth Domain (Terhubung ke User Access Database)
	authRepo := repository.NewAuthRepository(userRepo)
	authService := services.NewAuthService(authRepo)
	authController := controllers.NewAuthController(authService)

	// 7. SAP Integration Endpoints & Sandbox Domain
	sapEndpointController := controllers.NewSAPEndpointController(sapEndpointService)

	// 2. Dashboard & Sync Domain
	dashRepo := repository.NewDashboardRepository(db)
	dashService := services.NewDashboardService(dashRepo)
	syncService := services.NewSyncService(dashRepo)
	dashController := controllers.NewDashboardController(dashService, syncService, sapEndpointService)

	// 3. App Config Domain (.env / runtime configs)
	appConfigRepo := repository.NewAppConfigRepository(db)
	appConfigService := services.NewAppConfigService(appConfigRepo)
	appConfigController := controllers.NewAppConfigController(appConfigService, sapEndpointService)

	// 4. Scheduler Automasi Domain
	schedController := controllers.NewSchedulerController()

	// 5. Backup Config Domain
	backupRepo := repository.NewBackupScheduleRepository(db)
	backupService := services.NewBackupScheduleService(backupRepo)
	backupController := controllers.NewBackupScheduleController(backupService)

	// 6. Material GL Mapping Domain
	glMappingRepo := repository.NewGLMappingRepository(db)
	glMappingService := services.NewGLMappingService(glMappingRepo)
	glMappingController := controllers.NewGLMappingController(glMappingService)

	// 8. Table-to-API Mapping Domain
	tableMappingRepo := repository.NewTableAPIMappingRepository(db)
	tableMappingService := services.NewTableAPIMappingService(tableMappingRepo, sapEndpointRepo)
	tableMappingController := controllers.NewTableAPIMappingController(tableMappingService)

	// 9. Exchange Rate Domain
	exchangeRateRepo := repository.NewExchangeRateRepository(db)
	exchangeRateService := services.NewExchangeRateService(exchangeRateRepo)
	exchangeRateController := controllers.NewExchangeRateController(exchangeRateService)

	// 10. UOM Mapping Domain
	uomMappingRepo := repository.NewUOMMappingRepository(db)
	uomMappingService := services.NewUOMMappingService(uomMappingRepo)
	uomMappingController := controllers.NewUOMMappingController(uomMappingService)

	// 11. Recon Account Mapping Domain
	reconAccountMappingRepo := repository.NewReconAccountMappingRepository(db)
	reconAccountMappingService := services.NewReconAccountMappingService(reconAccountMappingRepo)
	reconAccountMappingController := controllers.NewReconAccountMappingController(reconAccountMappingService)

	// 12. Material Config Mapping Domain
	materialConfigMappingRepo := repository.NewMaterialConfigMappingRepository(db)
	materialConfigMappingService := services.NewMaterialConfigMappingService(materialConfigMappingRepo)
	materialConfigMappingController := controllers.NewMaterialConfigMappingController(materialConfigMappingService)

	// 13. Vendor Master Data Domain (Outbound Master Data Vendor)
	vendorMasterRepo := repository.NewVendorMasterRepository(db)
	vendorMasterService := services.NewVendorMasterService(vendorMasterRepo)
	vendorMasterController := controllers.NewVendorMasterController(vendorMasterService)

	// 14. Default Value (nilai default transform Maximo -> SAP, tabel sap_default_values)
	defaultValueController := controllers.NewDefaultValueController(repository.NewDefaultValueRepository(db))
	// 15. Close Period (FSD Close Period Service) & PO Outstanding < 2025 (PRD enhancement)
	closePeriodController := controllers.NewClosePeriodController(repository.NewClosePeriodRepository(db))
	poOutstandingController := controllers.NewPOOutstandingController()

	// ==========================================
	// ROUTES MAPPING
	// ==========================================

	// Auth
	r.GET("/login", authController.ShowLogin)
	r.POST("/login", authController.ProcessLogin)
	r.GET("/logout", authController.ProcessLogout)

	// Dashboard & SAP Sync (menu: dashboard)
	r.GET("/dashboard", requireMenuGuard("dashboard"), dashController.ShowDashboard)
	r.POST("/sync/send", requireMenuGuard("dashboard"), dashController.HandleSendToSAP)
	r.POST("/sync/send-bulk", requireMenuGuard("dashboard"), dashController.HandleBulkSendToSAP)
	r.POST("/documents/delete", requireMenuGuard("dashboard"), dashController.HandleDeleteDocument)
	r.POST("/documents/delete-bulk", requireMenuGuard("dashboard"), dashController.HandleBulkDelete)
	r.POST("/documents/clear-all", requireMenuGuard("dashboard"), dashController.HandleClearAll)
	r.POST("/api/trigger-push", requireMenuGuard("dashboard"), dashController.HandleTriggerPush)
	r.POST("/api/ingest-po", requireMenuGuard("dashboard"), dashController.HandleIngestTestPO)
	r.GET("/api/documents/:parent_no/children", requireMenuGuard("dashboard"), dashController.GetChildrenAPI)
	r.POST("/api/documents/update-payload", requireMenuGuard("dashboard"), dashController.HandleUpdatePayload)
	r.POST("/api/documents/transform-preview", requireMenuGuard("dashboard"), controllers.HandleTransformPreview)

	// Proxy Audit Trail API (Sudah dinamis membaca BACKUP_API_URL dari .env)
	r.GET("/api/audit-trail", requireMenuGuard("dashboard"), dashController.GetAuditTrailAPI)

	// App Config (.env) (menu: config)
	r.GET("/config", requireMenuGuard("config"), appConfigController.ShowConfig)
	r.POST("/api/config", requireMenuGuard("config"), appConfigController.SaveConfig)
	r.DELETE("/api/config/:key", requireMenuGuard("config"), appConfigController.DeleteConfig)

	// Default Value (menu: default_values)
	r.GET("/default-values", requireMenuGuard("default_values"), defaultValueController.ShowDefaultValues)
	r.POST("/api/default-values", requireMenuGuard("default_values"), defaultValueController.HandleSave)
	r.POST("/api/default-values/reset/:key", requireMenuGuard("default_values"), defaultValueController.HandleReset)

	// Close Period (menu: close_period)
	r.GET("/close-period", requireMenuGuard("close_period"), closePeriodController.ShowClosePeriod)
	r.POST("/api/close-period", requireMenuGuard("close_period"), closePeriodController.HandleSave)

	// PO Outstanding < 2025 & Upload DP/DRG1 (menu: po_outstanding) — upload & sync diteruskan ke Engine
	r.GET("/po-outstanding", requireMenuGuard("po_outstanding"), poOutstandingController.ShowPage)
	r.Any("/api/po-outstanding/*path", requireMenuGuard("po_outstanding"), poOutstandingController.Proxy)
	r.Any("/api/po-dp-condition/*path", requireMenuGuard("po_outstanding"), poOutstandingController.ProxyDPCondition)

	// SAP Integration Endpoints & Sandbox (menu: sap_endpoints)
	r.GET("/sap-endpoints", requireMenuGuard("sap_endpoints"), sapEndpointController.ShowEndpoints)
	r.POST("/api/sap-endpoints", requireMenuGuard("sap_endpoints"), sapEndpointController.HandleSaveEndpoint)
	r.POST("/api/sap-endpoints/global-base-url", requireMenuGuard("sap_endpoints"), sapEndpointController.HandleUpdateGlobalBaseURL)
	r.POST("/api/sap-endpoints/test", requireMenuGuard("sap_endpoints"), sapEndpointController.HandleTestHandshake)
	r.POST("/api/sap-endpoints/execute-sandbox", requireMenuGuard("sap_endpoints"), sapEndpointController.HandleExecuteSandbox)
	r.GET("/api/sap/material-document/:doc_no", requireMenuGuard("sap_endpoints"), sapEndpointController.HandleGetMaterialDocument)
	r.DELETE("/api/sap-endpoints/:code", requireMenuGuard("sap_endpoints"), sapEndpointController.HandleDeleteEndpoint)

	// Exchange Rate (Kurs Pajak) (menu: exchange_rates)
	r.GET("/exchange-rates", requireMenuGuard("exchange_rates"), exchangeRateController.ShowExchangeRates)
	r.POST("/api/exchange-rates/upload", requireMenuGuard("exchange_rates"), exchangeRateController.HandleUploadJSON)
	r.GET("/api/exchange-rates", requireMenuGuard("exchange_rates"), exchangeRateController.GetRatesAPI)

	// UOM Mapping (menu: uom_mapping)
	r.GET("/uom-mapping", requireMenuGuard("uom_mapping"), uomMappingController.ShowUOMMappings)
	r.POST("/api/uom-mapping", requireMenuGuard("uom_mapping"), uomMappingController.HandleSave)
	r.POST("/api/uom-mapping/toggle/:id", requireMenuGuard("uom_mapping"), uomMappingController.HandleToggleActive)
	r.DELETE("/api/uom-mapping/:id", requireMenuGuard("uom_mapping"), uomMappingController.HandleDelete)

	// BP Group Mapping legacy redirect to Recon & BP Grouping
	r.GET("/bp-group-mapping", func(c *gin.Context) {
		c.Redirect(http.StatusMovedPermanently, "/recon-account-mapping")
	})

	// Recon Account Mapping (menu: recon_account_mapping)
	r.GET("/recon-account-mapping", requireMenuGuard("recon_account_mapping"), reconAccountMappingController.ShowReconAccountMappings)
	r.POST("/api/recon-account-mapping", requireMenuGuard("recon_account_mapping"), reconAccountMappingController.HandleSave)
	r.POST("/api/recon-account-mapping/toggle/:id", requireMenuGuard("recon_account_mapping"), reconAccountMappingController.HandleToggleActive)
	r.DELETE("/api/recon-account-mapping/:id", requireMenuGuard("recon_account_mapping"), reconAccountMappingController.HandleDelete)

	// Material Config Mapping (menu: material_mapping)
	r.GET("/material-mapping", requireMenuGuard("material_mapping"), materialConfigMappingController.ShowMaterialMappings)
	r.POST("/api/material-mapping", requireMenuGuard("material_mapping"), materialConfigMappingController.HandleSave)
	r.POST("/api/material-mapping/toggle/:id", requireMenuGuard("material_mapping"), materialConfigMappingController.HandleToggleActive)
	r.DELETE("/api/material-mapping/:id", requireMenuGuard("material_mapping"), materialConfigMappingController.HandleDelete)

	// Vendor Master Data (menu: vendor_master)
	r.GET("/vendor-master", requireMenuGuard("vendor_master"), vendorMasterController.ShowVendorMaster)
	r.GET("/api/vendor-master/:code", requireMenuGuard("vendor_master"), vendorMasterController.HandleGetByCode)
	r.POST("/api/vendor-master", requireMenuGuard("vendor_master"), vendorMasterController.HandleSave)
	r.POST("/api/vendor-master/toggle/:code", requireMenuGuard("vendor_master"), vendorMasterController.HandleToggleActive)
	r.DELETE("/api/vendor-master/:code", requireMenuGuard("vendor_master"), vendorMasterController.HandleDelete)
	r.POST("/api/vendor-master/sync-sap", requireMenuGuard("vendor_master"), vendorMasterController.HandleSyncSAP)

	// Scheduler: jadwal per modul integrasi (menu: scheduler)
	r.GET("/scheduler-config", requireMenuGuard("scheduler"), schedController.ShowSchedulerConfig)

	// Backup Scheduler Config (menu: backup)
	r.GET("/backup-config", requireMenuGuard("backup"), backupController.ShowConfigPage)
	r.POST("/backup-config/update", requireMenuGuard("backup"), backupController.UpdateSchedule)
	r.POST("/backup-config/run", requireMenuGuard("backup"), backupController.HandleBackupNow)

	// Material GL Mapping (menu: config)
	r.GET("/gl-mapping", requireMenuGuard("config"), glMappingController.ShowPage)
	r.POST("/api/gl-mapping", requireMenuGuard("config"), glMappingController.Save)
	r.DELETE("/api/gl-mapping/:id", requireMenuGuard("config"), glMappingController.Delete)

	// Table-to-API Mapping Matrix (menu: table_mapping)
	r.GET("/table-api-mapping", requireMenuGuard("table_mapping"), tableMappingController.ShowMappings)
	r.POST("/api/table-mapping", requireMenuGuard("table_mapping"), tableMappingController.HandleSaveMapping)
	r.POST("/api/table-mapping/toggle/:id", requireMenuGuard("table_mapping"), tableMappingController.HandleToggleActive)
	r.DELETE("/api/table-mapping/:id", requireMenuGuard("table_mapping"), tableMappingController.HandleDeleteMapping)

	// Finance Integration (RICEF 1-9) — halaman + proxy ke Middleware Engine
	financeController := controllers.NewFinanceController()
	r.GET("/finance", requireMenuGuard("finance"), financeController.ShowPage)
	r.Any("/api/finance/*path", requireMenuGuard("finance"), financeController.Proxy)
	r.Any("/api/scheduler/modules/*path", requireMenuGuard("scheduler"), financeController.SchedulerModulesProxy)
	r.GET("/api/scheduler/modules", requireMenuGuard("scheduler"), financeController.SchedulerModulesProxy)

	// User Access Management (menu: users)
	r.GET("/users", requireMenuGuard("users"), userController.ShowUsers)
	r.POST("/api/users", requireMenuGuard("users"), userController.CreateUser)
	r.POST("/api/users/update", requireMenuGuard("users"), userController.UpdateUser)
	r.POST("/api/users/toggle/:id", requireMenuGuard("users"), userController.ToggleActive)
	r.DELETE("/api/users/:id", requireMenuGuard("users"), userController.DeleteUser)

	return r
}
