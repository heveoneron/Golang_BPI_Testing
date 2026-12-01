package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"middleware-panel/config"
	"middleware-panel/models"
	"middleware-panel/services"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

type EnvDBCard struct {
	Label     string `json:"label"`
	Host      string `json:"host"`
	Port      string `json:"port"`
	Database  string `json:"database"`
	Username  string `json:"username"`
	MaskedDSN string `json:"masked_dsn"`
	Source    string `json:"source"`
	Status    string `json:"status"`
	Error     string `json:"error"`
}

type SystemEnvView struct {
	PanelPort           string
	MiddlewareAPIURL    string
	BackupAPIURL        string
	PanelDB             EnvDBCard
	EngineOnline        bool
	EngineError         string
	EnginePort          string
	EnginePG            EnvDBCard
	EngineSQLServer     EnvDBCard
	SAPBaseURL          string
	SAPUser             string
	SAPPlants           string
	AutoPullEnabled     string
	PullIntervalMinutes string
	PullBatchLimit      string
	PullOnlyTables      string
	PullIgnoreTables    string
}

type engineConnectionsDTO struct {
	EnginePort string `json:"engine_port"`
	Postgres   struct {
		Host      string `json:"host"`
		Port      string `json:"port"`
		Database  string `json:"database"`
		Username  string `json:"username"`
		MaskedDSN string `json:"masked_dsn"`
		Source    string `json:"source"`
		Status    string `json:"status"`
		Error     string `json:"error"`
	} `json:"postgres"`
	SQLServer struct {
		Host      string `json:"host"`
		Port      string `json:"port"`
		Database  string `json:"database"`
		Username  string `json:"username"`
		MaskedDSN string `json:"masked_dsn"`
		Source    string `json:"source"`
		Status    string `json:"status"`
		Error     string `json:"error"`
	} `json:"sql_server"`
	SAPBaseURL          string `json:"sap_base_url"`
	SAPUser             string `json:"sap_user"`
	SAPPlants           string `json:"sap_product_plants"`
	AutoPullEnabled     string `json:"auto_pull_enabled"`
	PullIntervalMinutes string `json:"pull_interval_minutes"`
	PullBatchLimit      string `json:"pull_batch_limit"`
	PullOnlyTables      []string `json:"pull_only_tables"`
	PullIgnoreTables    []string `json:"pull_ignore_tables"`
}

type AppConfigController struct {
	service services.AppConfigService
	sapSvc  services.SAPEndpointService
}

func NewAppConfigController(s services.AppConfigService, sapSvc services.SAPEndpointService) *AppConfigController {
	return &AppConfigController{service: s, sapSvc: sapSvc}
}

func envOrDefault(key, def string) (string, string) {
	if val := strings.TrimSpace(os.Getenv(key)); val != "" {
		return val, "ENV (" + key + ")"
	}
	return def, "Default"
}

func (c *AppConfigController) collectSystemEnvView() SystemEnvView {
	panelPort, _ := envOrDefault("APP_PORT", "8091")
	mwURL, _ := envOrDefault("MIDDLEWARE_API_URL", "http://localhost:8085/api/v1")
	mwURL = strings.TrimRight(mwURL, "/")
	backupURL, _ := envOrDefault("BACKUP_API_URL", "http://localhost:8085/api/backup")

	dbHost, hostSrc := envOrDefault("DB_HOST", "127.0.0.1")
	dbPort, _ := envOrDefault("DB_PORT", "5432")
	dbUser, _ := envOrDefault("DB_USER", "postgres")
	dbName, nameSrc := envOrDefault("DB_NAME", "bpi_middleware_db")

	panelDBSrc := "ENV (DB_HOST / DB_NAME)"
	if hostSrc == "Default" && nameSrc == "Default" {
		panelDBSrc = "Default (DB_* kosong)"
	}

	panelDB := EnvDBCard{
		Label:     "Web Panel PostgreSQL",
		Host:      dbHost,
		Port:      dbPort,
		Database:  dbName,
		Username:  dbUser,
		MaskedDSN: fmt.Sprintf("postgres://%s:***@%s:%s/%s?sslmode=disable", dbUser, dbHost, dbPort, dbName),
		Source:    panelDBSrc,
		Status:    "disconnected",
	}

	if config.DB != nil {
		if sqlDB, err := config.DB.DB(); err == nil {
			pingCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := sqlDB.PingContext(pingCtx); err == nil {
				panelDB.Status = "connected"
			} else {
				panelDB.Error = err.Error()
			}
		} else {
			panelDB.Error = err.Error()
		}
	}

	view := SystemEnvView{
		PanelPort:        panelPort,
		MiddlewareAPIURL: mwURL,
		BackupAPIURL:     backupURL,
		PanelDB:          panelDB,
		EnginePG: EnvDBCard{
			Label:  "Engine PostgreSQL (Staging DB)",
			Status: "offline",
		},
		EngineSQLServer: EnvDBCard{
			Label:  "Maximo SQL Server",
			Status: "offline",
		},
	}

	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(mwURL + "/system/connections")
	if err != nil {
		view.EngineError = err.Error()
		return view
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		view.EngineError = fmt.Sprintf("HTTP %d from %s/system/connections", resp.StatusCode, mwURL)
		return view
	}

	var dto engineConnectionsDTO
	if err := json.NewDecoder(resp.Body).Decode(&dto); err != nil {
		view.EngineError = "Invalid JSON from Engine: " + err.Error()
		return view
	}

	view.EngineOnline = true
	view.EnginePort = dto.EnginePort
	view.EnginePG = EnvDBCard{
		Label:     "Engine PostgreSQL (Staging DB)",
		Host:      dto.Postgres.Host,
		Port:      dto.Postgres.Port,
		Database:  dto.Postgres.Database,
		Username:  dto.Postgres.Username,
		MaskedDSN: dto.Postgres.MaskedDSN,
		Source:    dto.Postgres.Source,
		Status:    dto.Postgres.Status,
		Error:     dto.Postgres.Error,
	}
	view.EngineSQLServer = EnvDBCard{
		Label:     "Maximo SQL Server",
		Host:      dto.SQLServer.Host,
		Port:      dto.SQLServer.Port,
		Database:  dto.SQLServer.Database,
		Username:  dto.SQLServer.Username,
		MaskedDSN: dto.SQLServer.MaskedDSN,
		Source:    dto.SQLServer.Source,
		Status:    dto.SQLServer.Status,
		Error:     dto.SQLServer.Error,
	}
	view.SAPBaseURL = dto.SAPBaseURL
	view.SAPUser = dto.SAPUser
	view.SAPPlants = dto.SAPPlants
	view.AutoPullEnabled = dto.AutoPullEnabled
	view.PullIntervalMinutes = dto.PullIntervalMinutes
	view.PullBatchLimit = dto.PullBatchLimit
	if len(dto.PullOnlyTables) > 0 {
		view.PullOnlyTables = strings.Join(dto.PullOnlyTables, ", ")
	}
	if len(dto.PullIgnoreTables) > 0 {
		view.PullIgnoreTables = strings.Join(dto.PullIgnoreTables, ", ")
	}
	return view
}

// Page Config
func (c *AppConfigController) ShowConfig(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.Redirect(http.StatusFound, "/login")
		return
	}

	configs, _ := c.service.GetAllConfigs()
	envInfo := c.collectSystemEnvView()

	ctx.HTML(http.StatusOK, "config.html", gin.H{
		"Configs":    configs,
		"EnvInfo":    envInfo,
		"Username":   session.Get("username"),
		"ActiveMenu": "config",
	})
}

// API Create / Update Config
func (c *AppConfigController) SaveConfig(ctx *gin.Context) {
	var req models.Config
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": err.Error()})
		return
	}

	//Agar password tidak tertimpa kosong jika form dikosongkan
	if (req.Key == "sap_password" || req.Key == "admin_password") && req.Value == "" {
		ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Password dipertahankan (tidak diubah)"})
		return
	}

	if err := c.service.SaveConfig(req); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": err.Error()})
		return
	}

	if req.Key == "sap_base_url" && strings.TrimSpace(req.Value) != "" && c.sapSvc != nil {
		_, _ = c.sapSvc.UpdateGlobalBaseURL(req.Value)
	}

	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Konfigurasi berhasil disimpan"})
}

// API Delete Config
func (c *AppConfigController) DeleteConfig(ctx *gin.Context) {
	key := ctx.Param("key")

	if key == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Key tidak valid"})
		return
	}

	if err := c.service.DeleteConfig(key); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": err.Error()})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Konfigurasi berhasil dihapus"})
}
