package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"golang-bpi-testing/internal/repository"

	"github.com/gin-gonic/gin"
)

func init() {
	gin.SetMode(gin.TestMode)
}

func TestWebController_HealthCheck(t *testing.T) {
	ctrl := NewWebController(nil, nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	ctrl.HealthCheck(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var resp HealthResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if resp.Status != "running" {
		t.Errorf("expected status 'running', got %q", resp.Status)
	}
}

func TestWebController_TriggerPush_NilService(t *testing.T) {
	ctrl := NewWebController(nil, nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	ctrl.TriggerPush(c)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when SyncSvc is nil, got %d", w.Code)
	}
}

func TestWebController_IngestManualPO_NilDB(t *testing.T) {
	ctrl := NewWebController(nil, nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	req, _ := http.NewRequest("POST", "/api/v1/ingest/po", bytes.NewBufferString(`{}`))
	c.Request = req

	ctrl.IngestManualPO(c)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when PGRepo is nil, got %d", w.Code)
	}
}

func TestWebController_SaveSAPEndpoint_HostAllowlist(t *testing.T) {
	ctrl := NewWebController(repository.NewPostgresRepository(nil), nil)
	post := func(body string) int {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("POST", "/api/v1/sap/endpoints", bytes.NewBufferString(body))
		c.Request.Header.Set("Content-Type", "application/json")
		ctrl.SaveSAPEndpoint(c)
		return w.Code
	}
	if code := post(`{"service_code":"PO","username":"u","base_url":"https://evil.example.com"}`); code != http.StatusBadRequest {
		t.Fatalf("host outside allowlist must be rejected, got %d", code)
	}
	if code := post(`{"service_code":"PO","username":"u","base_url":"https://my446174-api.s4hana.cloud.sap"}`); code != http.StatusOK {
		t.Fatalf("allowed host must be accepted, got %d", code)
	}
	if code := post(`{"service_code":"PO","username":"u","base_url":""}`); code != http.StatusOK {
		t.Fatalf("empty base_url (MOCK) must be accepted, got %d", code)
	}
}

func TestWebController_GetDocuments_NilDB(t *testing.T) {
	ctrl := NewWebController(nil, nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	ctrl.GetDocuments(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with empty list, got %d", w.Code)
	}

	var resp GetDocumentsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	if resp.Total != 0 || len(resp.Data) != 0 {
		t.Errorf("expected total 0 and empty data, got total %d", resp.Total)
	}
}

func TestParseConnStringInfo_HandlesAtInPasswordAndPostgres(t *testing.T) {
	sqlInfo := parseConnStringInfo(
		"Maximo SQL Server",
		"SQL Server",
		"sqlserver",
		"sqlserver://maximo:P@ssw0rd.1@192.168.214.89:1433?database=maxIntegration&encrypt=disable",
		"ENV (SQL_CONN_STRING)",
	)
	if sqlInfo.Host != "192.168.214.89" || sqlInfo.Port != "1433" || sqlInfo.Database != "maxIntegration" || sqlInfo.Username != "maximo" {
		t.Fatalf("unexpected sqlserver parse result: %+v", sqlInfo)
	}
	if sqlInfo.MaskedDSN != "sqlserver://maximo:***@192.168.214.89:1433?database=maxIntegration&encrypt=disable" {
		t.Fatalf("unexpected masked DSN: %q", sqlInfo.MaskedDSN)
	}

	pgInfo := parseConnStringInfo(
		"Engine PostgreSQL",
		"PostgreSQL",
		"postgres",
		"postgres://postgres:postgres123@postgres:5432/bpi_middleware_db?sslmode=disable",
		"ENV (PG_CONN_STRING)",
	)
	if pgInfo.Host != "postgres" || pgInfo.Port != "5432" || pgInfo.Database != "bpi_middleware_db" || pgInfo.Username != "postgres" {
		t.Fatalf("unexpected postgres parse result: %+v", pgInfo)
	}
	if pgInfo.MaskedDSN != "postgres://postgres:***@postgres:5432/bpi_middleware_db?sslmode=disable" {
		t.Fatalf("unexpected masked postgres DSN: %q", pgInfo.MaskedDSN)
	}
}

func TestWebController_GetSystemConnections_ReadsEnvAndMasksPassword(t *testing.T) {
	t.Setenv("PG_CONN_STRING", "postgres://pguser:secretpg@10.0.0.5:5432/bpi_prod?sslmode=disable")
	t.Setenv("SQL_CONN_STRING", "sqlserver://maximo:P@ssw0rd.1@192.168.214.89:1433?database=maxIntegration&encrypt=disable")
	t.Setenv("SAP_BASE_URL", "https://my446666-api.s4hana.cloud.sap")
	t.Setenv("SAP_USER", "CU_SAP_COM_0053")
	t.Setenv("AUTO_PULL_ENABLED", "true")

	ctrl := NewWebController(nil, nil)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req, _ := http.NewRequest("GET", "/api/v1/system/connections", nil)
	c.Request = req

	ctrl.GetSystemConnections(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if bytes.Contains([]byte(body), []byte("secretpg")) || bytes.Contains([]byte(body), []byte("P@ssw0rd.1")) {
		t.Fatalf("raw database passwords must not be exposed in response: %s", body)
	}

	var resp SystemConnectionsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if resp.Postgres.Host != "10.0.0.5" || resp.Postgres.Database != "bpi_prod" {
		t.Errorf("unexpected postgres info: %+v", resp.Postgres)
	}
	if resp.SQLServer.Host != "192.168.214.89" || resp.SQLServer.Database != "maxIntegration" || resp.SQLServer.Username != "maximo" {
		t.Errorf("unexpected sql server info: %+v", resp.SQLServer)
	}
	if resp.SAPBaseURL != "https://my446666-api.s4hana.cloud.sap" || resp.SAPUser != "CU_SAP_COM_0053" {
		t.Errorf("unexpected SAP env info: %+v", resp)
	}
}

func TestWebController_GetSystemLogs_ReadsTailAndValidatesType(t *testing.T) {
	t.Setenv("LOG_DIR", t.TempDir())
	ctrl := NewWebController(nil, nil)

	// Valid empty log directory returns 200 with empty lines slice
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request, _ = http.NewRequest("GET", "/api/v1/system/logs?type=error&lines=50", nil)
	ctrl.GetSystemLogs(c)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}

	// Invalid type returns 400
	wBad := httptest.NewRecorder()
	cBad, _ := gin.CreateTestContext(wBad)
	cBad.Request, _ = http.NewRequest("GET", "/api/v1/system/logs?type=unknown", nil)
	ctrl.GetSystemLogs(cBad)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid log type, got %d", wBad.Code)
	}
}
