package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/logger"
	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
	"golang-bpi-testing/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type WebController struct {
	PGRepo  *repository.PostgresRepository
	SyncSvc *service.SyncService
	// OnExchangeRatesSaved dipanggil setelah kiriman kurs KMK tercatat di log (RICEF 6 auto-queue ke SAP).
	OnExchangeRatesSaved func(ctx context.Context, headerID int64) (*service.ExchangeRateQueueResult, error)
}

func NewWebController(pgRepo *repository.PostgresRepository, syncSvc *service.SyncService) *WebController {
	return &WebController{
		PGRepo:  pgRepo,
		SyncSvc: syncSvc,
	}
}

// DTO Responses untuk Swagger Documentation
type HealthResponse struct {
	Service string `json:"service" example:"BPI Maximo-SAP Grow Middleware"`
	Status  string `json:"status" example:"running"`
}

type IngestManualPOResponse struct {
	Message     string `json:"message" example:"PO successfully ingested into staging_documents and transformed to core documents"`
	DocumentNo  string `json:"document_no" example:"PO-BPI-2026-001"`
	Transformed int    `json:"transformed" example:"1"`
}

type TriggerPushResponse struct {
	Message     string `json:"message" example:"Push trigger executed"`
	PushedCount int    `json:"pushed_count" example:"1"`
}

type TriggerPullResponse struct {
	Message     string `json:"message" example:"Pull trigger executed successfully"`
	PulledCount int    `json:"pulled_count" example:"1"`
	Transformed int    `json:"transformed" example:"1"`
	Limit       int    `json:"limit" example:"1"`
}

type DocumentItemDTO struct {
	ID            uuid.UUID   `json:"id" example:"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"`
	DocType       string      `json:"doc_type" example:"PO"`
	DocumentNo    string      `json:"document_no" example:"PO-BPI-2026-001"`
	GroupID       string      `json:"group_id" example:"GRP-PO-PO-BPI-2026-001"`
	Status        string      `json:"status" example:"pending"`
	RetryCount    int         `json:"retry_count" example:"0"`
	SAPDocumentNo *string     `json:"sap_document_no,omitempty" example:"SAP-PO-1730000000"`
	RawPayload    interface{} `json:"raw_payload" swaggertype:"object"`
	SAPPayload    interface{} `json:"sap_payload" swaggertype:"object"`
	CreatedAt     interface{} `json:"created_at" swaggertype:"string" example:"2026-10-12T14:00:00Z"`
}

type GetDocumentsResponse struct {
	Total int               `json:"total" example:"1"`
	Data  []DocumentItemDTO `json:"data"`
}

type ErrorResponse struct {
	Error string `json:"error" example:"invalid request body"`
}

// IngestManualPO godoc
// @Summary      Ingest Manual PO Maximo
// @Description  Simulasi webhook atau inject payload PO Maximo secara langsung ke staging_documents dan mentransformasikannya ke documents
// @Tags         Ingestion
// @Accept       json
// @Produce      json
// @Param        payload  body      model.MaximoPOHeader  true  "Maximo PO Header JSON Payload"
// @Success      200      {object}  IngestManualPOResponse
// @Failure      400      {object}  ErrorResponse
// @Failure      500      {object}  ErrorResponse
// @Failure      503      {object}  ErrorResponse
// @Router       /ingest/po [post]
func (c *WebController) IngestManualPO(ctx *gin.Context) {
	if c.PGRepo == nil || c.PGRepo.Pool == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "PostgreSQL database pool is not connected"})
		return
	}

	var maxPO model.MaximoPOHeader
	if err := ctx.ShouldBindJSON(&maxPO); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}

	payloadBytes, _ := json.Marshal(maxPO)
	stgDoc := model.StagingDocument{
		ID:         uuid.New(),
		DocType:    "PO",
		DocumentNo: maxPO.PONum,
		FlowType:   "forward",
		RawPayload: payloadBytes,
		Status:     "PENDING",
	}

	if err := c.PGRepo.UpsertStagingDocument(ctx.Request.Context(), stgDoc); err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}

	// Langsung trigger transform
	transformed := 0
	if c.SyncSvc != nil {
		transformed = c.SyncSvc.TransformStagingToCore(ctx.Request.Context())
	}

	ctx.JSON(http.StatusOK, IngestManualPOResponse{
		Message:     "PO successfully ingested into staging_documents and transformed to core documents",
		DocumentNo:  maxPO.PONum,
		Transformed: transformed,
	})
}

// IngestManualVendor godoc
// @Summary      Ingest Manual Vendor / Business Partner Maximo
// @Description  Simulasi webhook atau inject payload Vendor Maximo (atau transid) ke staging_documents dan mentransformasikannya ke documents siap kirim ke SAP Business Partner
// @Tags         Ingestion
// @Accept       json
// @Produce      json
// @Param        payload  body      model.MaximoVendorRecord  true  "Maximo Vendor JSON Payload"
// @Success      200      {object}  IngestManualPOResponse
// @Failure      400      {object}  ErrorResponse
// @Failure      500      {object}  ErrorResponse
// @Failure      503      {object}  ErrorResponse
// @Router       /ingest/vendor [post]
func (c *WebController) IngestManualVendor(ctx *gin.Context) {
	if c.PGRepo == nil || c.PGRepo.Pool == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "PostgreSQL database pool is not connected"})
		return
	}

	var req map[string]interface{}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}

	var docNo string
	var payloadBytes []byte

	// Jika diberikan transid dan database SQL Server tersedia, coba tarik dari axvendor
	if tidVal, ok := req["transid"]; ok && c.SyncSvc != nil && c.SyncSvc.SQLRepo != nil {
		var tid int64
		switch t := tidVal.(type) {
		case float64:
			tid = int64(t)
		case string:
			tid, _ = strconv.ParseInt(t, 10, 64)
		}
		if tid > 0 {
			rec, err := c.SyncSvc.SQLRepo.ExtractVendorByTransID(ctx.Request.Context(), tid)
			if err == nil && rec != nil {
				docNo = rec.DocumentNo
				payloadBytes = rec.PayloadJSON
			}
		}
	}

	if len(payloadBytes) == 0 {
		// Ambil langsung dari request body
		company := ""
		for _, k := range []string{"COMPANY", "company", "Company", "BusinessPartner"} {
			if v, ok := req[k].(string); ok && strings.TrimSpace(v) != "" {
				company = strings.TrimSpace(v)
				break
			}
		}
		if company == "" {
			ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "Field COMPANY / company / BusinessPartner wajib diisi"})
			return
		}
		docNo = company
		payloadBytes, _ = json.Marshal(req)
	}

	stgDoc := model.StagingDocument{
		ID:         uuid.New(),
		DocType:    "AXVENDOR",
		DocumentNo: docNo,
		FlowType:   "forward",
		RawPayload: payloadBytes,
		Status:     "PENDING",
	}

	if err := c.PGRepo.UpsertStagingDocument(ctx.Request.Context(), stgDoc); err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}

	transformed := 0
	if c.SyncSvc != nil {
		transformed = c.SyncSvc.TransformStagingToCore(ctx.Request.Context())
	}

	ctx.JSON(http.StatusOK, IngestManualPOResponse{
		Message:     "Vendor successfully ingested into staging_documents and transformed to core documents",
		DocumentNo:  docNo,
		Transformed: transformed,
	})
}

// IngestManualItem godoc
// @Summary      Ingest Manual Item / Product Master Maximo
// @Description  Simulasi webhook atau inject payload Item Maximo secara langsung ke staging_documents dan mentransformasikannya ke documents siap kirim ke SAP Product
// @Tags         Ingestion
// @Accept       json
// @Produce      json
// @Param        payload  body      model.MaximoItemPayload  true  "Maximo Item JSON Payload"
// @Success      200      {object}  IngestManualPOResponse
// @Failure      400      {object}  ErrorResponse
// @Failure      500      {object}  ErrorResponse
// @Failure      503      {object}  ErrorResponse
// @Router       /ingest/item [post]
func (c *WebController) IngestManualItem(ctx *gin.Context) {
	if c.PGRepo == nil || c.PGRepo.Pool == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "PostgreSQL database pool is not connected"})
		return
	}

	var req map[string]interface{}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}

	var docNo string
	var payloadBytes []byte

	if tidVal, ok := req["transid"]; ok && c.SyncSvc != nil && c.SyncSvc.SQLRepo != nil {
		var tid int64
		switch t := tidVal.(type) {
		case float64:
			tid = int64(t)
		case string:
			tid, _ = strconv.ParseInt(t, 10, 64)
		}
		if tid > 0 {
			rec, err := c.SyncSvc.SQLRepo.ExtractItemByTransID(ctx.Request.Context(), tid)
			if err == nil && rec != nil {
				docNo = rec.DocumentNo
				payloadBytes = rec.PayloadJSON
			}
		}
	}

	if len(payloadBytes) == 0 {
		itemNum := ""
		for _, k := range []string{"ITEMNUM", "itemnum", "ItemNum", "Product", "product"} {
			if v, ok := req[k].(string); ok && strings.TrimSpace(v) != "" {
				itemNum = strings.TrimSpace(v)
				break
			}
		}

		if itemNum == "" {
			ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "Field ITEMNUM or Product is required in payload"})
			return
		}

		docNo = fmt.Sprintf("ITEM-%s", itemNum)
		b, err := json.Marshal(req)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: fmt.Sprintf("Invalid JSON: %v", err)})
			return
		}
		payloadBytes = b
	}

	stageDoc := model.StagingDocument{
		ID:         uuid.New(),
		DocType:    "ITEM",
		DocumentNo: docNo,
		FlowType:   "forward",
		RawPayload: payloadBytes,
		Status:     "PENDING",
	}

	if err := c.PGRepo.UpsertStagingDocument(ctx.Request.Context(), stageDoc); err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: fmt.Sprintf("Failed to save to staging: %v", err)})
		return
	}

	transformed := 0
	if c.SyncSvc != nil {
		transformed = c.SyncSvc.TransformStagingToCore(ctx.Request.Context())
	}

	ctx.JSON(http.StatusOK, IngestManualPOResponse{
		Message:     "Item successfully ingested into staging_documents and transformed to core documents",
		DocumentNo:  docNo,
		Transformed: transformed,
	})
}

// TriggerPush godoc
// @Summary      Trigger Push Dispatcher ke SAP Grow
// @Description  Memicu eksekusi manual worker push untuk mengirim dokumen pending ke SAP Grow OData
// @Tags         Dispatching
// @Produce      json
// @Success      200  {object}  TriggerPushResponse
// @Failure      503  {object}  ErrorResponse
// @Router       /trigger/push [post]
func (c *WebController) TriggerPush(ctx *gin.Context) {
	if c.SyncSvc == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "Sync service is not initialized"})
		return
	}

	pushCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	count := c.SyncSvc.PushDocumentsToSAP(pushCtx)
	ctx.JSON(http.StatusOK, TriggerPushResponse{
		Message:     "Push trigger executed",
		PushedCount: count,
	})
}

// TriggerPull godoc
// @Summary      Trigger Pull Worker dari SQL Server Maximo
// @Description  Memicu eksekusi manual worker pull untuk menarik data antrean mxout_inter_trans dari SQL Server Maximo ke PostgreSQL staging_documents
// @Tags         Ingestion
// @Produce      json
// @Param        limit    query     int   false  "Jumlah data yang mau ditarik (Default: 1 untuk testing)"
// @Success      200      {object}  TriggerPullResponse
// @Failure      503      {object}  ErrorResponse
// @Router       /trigger/pull [post]
func (c *WebController) TriggerPull(ctx *gin.Context) {
	if c.SyncSvc == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "Sync service is not initialized"})
		return
	}

	limit := 1
	if lStr := ctx.Query("limit"); lStr != "" {
		if l, err := strconv.Atoi(lStr); err == nil && l > 0 {
			limit = l
		}
	}

	pulled, transformed := c.SyncSvc.PullDataFromSQLServer(ctx.Request.Context(), limit)
	ctx.JSON(http.StatusOK, TriggerPullResponse{
		Message:     "Pull trigger executed successfully",
		PulledCount: pulled,
		Transformed: transformed,
		Limit:       limit,
	})
}

// GetDocuments godoc
// @Summary      Lihat Daftar Core Documents
// @Description  Mengambil hingga 50 data dokumen antrean & status integrasi SAP dari tabel documents
// @Tags         Monitoring
// @Produce      json
// @Success      200  {object}  GetDocumentsResponse
// @Failure      500  {object}  ErrorResponse
// @Failure      503  {object}  ErrorResponse
// @Router       /documents [get]
func (c *WebController) GetDocuments(ctx *gin.Context) {
	if c.PGRepo == nil || c.PGRepo.Pool == nil {
		ctx.JSON(http.StatusOK, GetDocumentsResponse{
			Total: 0,
			Data:  []DocumentItemDTO{},
		})
		return
	}

	rows, err := c.PGRepo.Pool.Query(ctx.Request.Context(), `
		SELECT id, doc_type, document_no, group_id, status, retry_count, sap_document_no, raw_payload, sap_payload, created_at
		FROM documents
		ORDER BY created_at DESC
		LIMIT 50
	`)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	defer rows.Close()

	var list []DocumentItemDTO
	for rows.Next() {
		var id uuid.UUID
		var docType, docNo, grpID, status string
		var retryCount int
		var sapDocNo *string
		var rawPayload, sapPayload []byte
		var createdAt interface{}

		if err := rows.Scan(&id, &docType, &docNo, &grpID, &status, &retryCount, &sapDocNo, &rawPayload, &sapPayload, &createdAt); err == nil {
			var rawMap, sapMap map[string]interface{}
			_ = json.Unmarshal(rawPayload, &rawMap)
			_ = json.Unmarshal(sapPayload, &sapMap)

			list = append(list, DocumentItemDTO{
				ID:            id,
				DocType:       docType,
				DocumentNo:    docNo,
				GroupID:       grpID,
				Status:        status,
				RetryCount:    retryCount,
				SAPDocumentNo: sapDocNo,
				RawPayload:    rawMap,
				SAPPayload:    sapMap,
				CreatedAt:     createdAt,
			})
		}
	}

	if list == nil {
		list = []DocumentItemDTO{}
	}

	ctx.JSON(http.StatusOK, GetDocumentsResponse{Total: len(list), Data: list})
}

// GetIntegrationLogs godoc
// @Summary      Get integration audit trail logs
// @Description  Mendapatkan riwayat audit trail pertukaran data Maximo <-> Middleware <-> SAP
// @Tags         Logs
// @Produce      json
// @Param        document_type query string false "Filter Document Type"
// @Param        document_no   query string false "Filter Document No"
// @Success      200  {object}  map[string]interface{}
// @Router       /integration-logs [get]
func (c *WebController) GetIntegrationLogs(ctx *gin.Context) {
	docType := ctx.Query("document_type")
	if docType == "" {
		docType = ctx.Query("doc_type")
	}
	docNo := ctx.Query("document_no")
	if docNo == "" {
		docNo = ctx.Query("doc_no")
	}

	if c.PGRepo == nil || c.PGRepo.Pool == nil {
		ctx.JSON(http.StatusOK, gin.H{
			"status": "success",
			"data":   []interface{}{},
		})
		return
	}

	query := `
		SELECT id, trace_id, source_system, target_system, document_type, document_no, status, error_message, metadata, created_at
		FROM integration_logs
		WHERE 1=1
	`
	args := []interface{}{}
	argIdx := 1
	if docType != "" {
		query += fmt.Sprintf(" AND document_type = $%d", argIdx)
		args = append(args, docType)
		argIdx++
	}
	if docNo != "" {
		query += fmt.Sprintf(" AND document_no = $%d", argIdx)
		args = append(args, docNo)
		argIdx++
	}
	query += " ORDER BY created_at ASC"

	rows, err := c.PGRepo.Pool.Query(ctx.Request.Context(), query, args...)
	if err != nil {
		// Jika tabel belum di-create atau error, buatkan log sintetis dari documents
		logs := c.getSyntheticLogsFromDocuments(ctx.Request.Context(), docType, docNo)
		ctx.JSON(http.StatusOK, gin.H{
			"status": "success",
			"data":   logs,
		})
		return
	}
	defer rows.Close()

	var logs []map[string]interface{}
	for rows.Next() {
		var id int64
		var traceID, src, tgt, dType, dNo, status string
		var errMsg, meta *string
		var createdAt time.Time
		if err := rows.Scan(&id, &traceID, &src, &tgt, &dType, &dNo, &status, &errMsg, &meta, &createdAt); err == nil {
			errStr := ""
			if errMsg != nil {
				errStr = *errMsg
			}
			metaStr := ""
			if meta != nil {
				metaStr = *meta
			}

			// Pastikan jika log tujuan SAP GROW dan belum memiliki [Target API: ...], kita tambahkan URL API targetnya
			if tgt == "SAP GROW" && !strings.Contains(metaStr, "[Target API:") {
				targetService := dType
				if targetService == "" && docType != "" {
					targetService = docType
				}
				if targetService == "" {
					targetService = "PO"
				}
				if mapping, _ := c.PGRepo.GetTableAPIMapping(ctx.Request.Context(), targetService); mapping != nil && mapping.TargetServiceCode != "" {
					targetService = mapping.TargetServiceCode
				}
				targetURL := c.endpointTargetURL(ctx.Request.Context(), targetService)
				if strings.Contains(metaStr, "Successfully posted to SAP Grow") {
					metaStr = strings.Replace(metaStr, "Successfully posted to SAP Grow", fmt.Sprintf("Successfully posted to SAP Grow via %s [Target API: %s]", targetService, targetURL), 1)
				} else if metaStr != "" {
					metaStr = fmt.Sprintf("%s [Target API: %s]", metaStr, targetURL)
				}
			}

			var sapRespStr string
			if tgt == "SAP GROW" && dNo != "" {
				_ = c.PGRepo.Pool.QueryRow(ctx.Request.Context(), "SELECT COALESCE(sap_response::text, '') FROM documents WHERE document_no = $1", dNo).Scan(&sapRespStr)
			}

			logs = append(logs, map[string]interface{}{
				"id":               id,
				"trace_id":         traceID,
				"source_system":    src,
				"target_system":    tgt,
				"document_type":    dType,
				"document_no":      dNo,
				"status":           status,
				"error_message":    errStr,
				"metadata":         metaStr,
				"response_payload": sapRespStr,
				"created_at":       createdAt,
			})
		}
	}

	if len(logs) == 0 && docNo != "" {
		logs = c.getSyntheticLogsFromDocuments(ctx.Request.Context(), docType, docNo)
	}

	ctx.JSON(http.StatusOK, gin.H{
		"status": "success",
		"data":   logs,
	})
}

// endpointTargetURL menyusun URL target dari sap_endpoints untuk tampilan log; bila service tidak
// terdaftar dipakai endpoint PO (default lama), tanpa host/path literal di kode.
func (c *WebController) endpointTargetURL(ctx context.Context, serviceCode string) string {
	for _, code := range []string{serviceCode, "PO"} {
		if ep, _ := c.PGRepo.GetSAPEndpointByCode(ctx, code); ep != nil {
			return strings.TrimRight(ep.BaseURL, "/") + ep.EndpointPath
		}
	}
	return "(endpoint " + serviceCode + " tidak terdaftar di sap_endpoints)"
}

func (c *WebController) getSyntheticLogsFromDocuments(ctx context.Context, docType, docNo string) []map[string]interface{} {
	var logs []map[string]interface{}
	if c.PGRepo == nil || c.PGRepo.Pool == nil || docNo == "" {
		return logs
	}

	var dType, dNo, groupID, status string
	var sapDocNo, errMsg, sapResp *string
	var createdAt, updatedAt time.Time
	var query string
	var args []interface{}
	if docType != "" {
		query = `
			SELECT doc_type, document_no, group_id, status, sap_document_no, error_message, sap_response::text, created_at, updated_at
			FROM documents
			WHERE document_no = $1 AND doc_type = $2
			LIMIT 1
		`
		args = []interface{}{docNo, docType}
	} else {
		query = `
			SELECT doc_type, document_no, group_id, status, sap_document_no, error_message, sap_response::text, created_at, updated_at
			FROM documents
			WHERE document_no = $1
			LIMIT 1
		`
		args = []interface{}{docNo}
	}
	err := c.PGRepo.Pool.QueryRow(ctx, query, args...).Scan(&dType, &dNo, &groupID, &status, &sapDocNo, &errMsg, &sapResp, &createdAt, &updatedAt)
	if err != nil {
		return logs
	}

	// 1. Log Received Maximo
	logs = append(logs, map[string]interface{}{
		"source_system": "MAXIMO",
		"target_system": "MIDDLEWARE",
		"document_type": dType,
		"document_no":   dNo,
		"status":        "RECEIVED",
		"metadata":      fmt.Sprintf("Payload received from Maximo ERP (Group: %s)", groupID),
		"created_at":    createdAt,
	})

	// 2. Log Sent / Processing to SAP
	sapStatus := "SENT"
	metaMsg := "Waiting for confirmation from SAP"

	// Resolusi Target API URL secara dinamis dari table mapping & sap endpoints
	targetService := dType
	if mapping, _ := c.PGRepo.GetTableAPIMapping(ctx, dType); mapping != nil && mapping.TargetServiceCode != "" {
		targetService = mapping.TargetServiceCode
	}
	targetURL := c.endpointTargetURL(ctx, targetService)

	switch status {
	case "success":
		sapStatus = "SUCCESS"
		metaMsg = fmt.Sprintf("Successfully posted to SAP Grow via %s [Target API: %s]", targetService, targetURL)
		if sapDocNo != nil && *sapDocNo != "" {
			metaMsg = fmt.Sprintf("Successfully posted to SAP Grow via %s [Target API: %s] (SAP Doc: %s)", targetService, targetURL, *sapDocNo)
		}
	case "error", "error_data", "error_conn":
		sapStatus = "FAILED"
		if errMsg != nil {
			metaMsg = fmt.Sprintf("[Target API: %s] %s", targetURL, *errMsg)
		} else {
			metaMsg = fmt.Sprintf("Failed processing document to SAP Grow [Target API: %s]", targetURL)
		}
	case "pending", "requeued":
		sapStatus = "PENDING"
		metaMsg = fmt.Sprintf("Queued in middleware buffer [Target API: %s]", targetURL)
	}

	upTime := updatedAt
	if upTime.Equal(createdAt) {
		upTime = createdAt.Add(1 * time.Second)
	}

	logs = append(logs, map[string]interface{}{
		"source_system":    "MIDDLEWARE",
		"target_system":    "SAP GROW",
		"document_type":    dType,
		"document_no":      dNo,
		"status":           sapStatus,
		"error_message":    errMsg,
		"metadata":         metaMsg,
		"response_payload": sapResp,
		"created_at":       upTime,
	})

	return logs
}

// HealthCheck godoc
// @Summary      Health Check Service
// @Description  Memeriksa status service BPI Maximo-SAP Grow Middleware
// @Tags         System
// @Produce      json
// @Success      200  {object}  HealthResponse
// @Router       /health [get]
func (c *WebController) HealthCheck(ctx *gin.Context) {
	ctx.JSON(http.StatusOK, HealthResponse{
		Service: "BPI Maximo-SAP Grow Middleware",
		Status:  "running",
	})
}

// ==========================================
// SAP ENDPOINTS & MULTI-CREDENTIAL HANDLERS
// ==========================================

// GetSAPEndpoints godoc
// @Summary      Mengambil Daftar Semua Endpoint SAP Terdaftar
// @Description  Menampilkan semua konfigurasi endpoint, skenario komunikasi, dan kredensial SAP S/4HANA Cloud
// @Tags         SAP Endpoints
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Failure      500  {object}  ErrorResponse
// @Router       /sap/endpoints [get]
func (c *WebController) GetSAPEndpoints(ctx *gin.Context) {
	if c.PGRepo == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "Database repository is not available"})
		return
	}

	endpoints, err := c.PGRepo.GetSAPEndpoints(ctx.Request.Context())
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	// Password tidak pernah dikirim keluar; has_password hanya penanda. Panel mengirim password kosong
	// saat edit = password tersimpan dipertahankan.
	out := make([]gin.H, 0, len(endpoints))
	for _, ep := range endpoints {
		hasPassword := ep.Password != ""
		ep.Password = ""
		b, _ := json.Marshal(ep)
		var m gin.H
		_ = json.Unmarshal(b, &m)
		m["has_password"] = hasPassword
		out = append(out, m)
	}

	ctx.JSON(http.StatusOK, gin.H{
		"status": "success",
		"data":   out,
	})
}

// TestSAPEndpoint godoc
// @Summary      Uji Koneksi & Handshake CSRF Token ke SAP Grow
// @Description  Melakukan uji coba konektivitas HTTP dan handshake pengambilan x-csrf-token dari server SAP S/4HANA Cloud
// @Tags         SAP Endpoints
// @Accept       json
// @Produce      json
// @Param        service_code  query     string  false  "Kode Layanan SAP (PO, BP, PRODUCT, dll)"
// @Success      200           {object}  map[string]interface{}
// @Failure      404           {object}  ErrorResponse
// @Failure      502           {object}  map[string]interface{}
// @Router       /sap/endpoints/test [post]
func (c *WebController) TestSAPEndpoint(ctx *gin.Context) {
	if c.PGRepo == nil || c.SyncSvc == nil || c.SyncSvc.SAPClient == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "SAP client service is not initialized"})
		return
	}

	var req struct {
		ServiceCode string `json:"service_code"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil || req.ServiceCode == "" {
		req.ServiceCode = ctx.Query("service_code")
	}
	if req.ServiceCode == "" {
		req.ServiceCode = "PO"
	}

	ep, err := c.PGRepo.GetSAPEndpointByCode(ctx.Request.Context(), req.ServiceCode)
	if err != nil || ep == nil {
		ctx.JSON(http.StatusNotFound, ErrorResponse{Error: fmt.Sprintf("Service code '%s' tidak ditemukan", req.ServiceCode)})
		return
	}

	csrfToken, latency, connErr := c.SyncSvc.SAPClient.TestConnection(ep)
	status := "SUCCESS"
	respMsg := fmt.Sprintf("Handshake Berhasil! CSRF Token didapatkan (Latency: %dms)", latency)
	if connErr != nil {
		status = "FAILED"
		respMsg = fmt.Sprintf("Handshake Gagal: %v (Latency: %dms)", connErr, latency)
	}

	_ = c.PGRepo.UpdateSAPEndpointStatus(ctx.Request.Context(), ep.ServiceCode, status, respMsg)

	if connErr != nil {
		ctx.JSON(http.StatusBadGateway, gin.H{
			"status":       "error",
			"service_code": ep.ServiceCode,
			"scenario_id":  ep.ScenarioID,
			"username":     ep.Username,
			"latency_ms":   latency,
			"message":      respMsg,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"status":       "success",
		"service_code": ep.ServiceCode,
		"scenario_id":  ep.ScenarioID,
		"username":     ep.Username,
		"csrf_token":   csrfToken,
		"latency_ms":   latency,
		"message":      respMsg,
	})
}

// SaveSAPEndpoint godoc
// @Summary      Menyimpan atau Memperbarui Konfigurasi Endpoint SAP
// @Description  Menyimpan atau mengupdate URL, OData Version, dan kredensial Communication User untuk integrasi SAP
// @Tags         SAP Endpoints
// @Accept       json
// @Produce      json
// @Param        endpoint  body      model.SAPEndpoint  true  "Data Konfigurasi Endpoint SAP"
// @Success      200       {object}  map[string]interface{}
// @Failure      400       {object}  ErrorResponse
// @Failure      500       {object}  ErrorResponse
// @Router       /sap/endpoints [post]
func (c *WebController) SaveSAPEndpoint(ctx *gin.Context) {
	if c.PGRepo == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "Database repository is not available"})
		return
	}

	var ep model.SAPEndpoint
	if err := ctx.ShouldBindJSON(&ep); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "Format JSON tidak valid: " + err.Error()})
		return
	}

	if ep.ServiceCode == "" || ep.Username == "" {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "ServiceCode dan Username wajib diisi"})
		return
	}
	// Kredensial SAP dikirim ke base_url, jadi host wajib ada di FIN_SAP_ALLOWED_HOSTS (atau MOCK),
	// sama dengan aturan PUT /finance/sap-environment.
	if strings.TrimSpace(ep.BaseURL) == "" {
		ep.BaseURL = "MOCK" // kosong sudah diperlakukan sebagai MOCK oleh client.IsMock
	}
	cleanBase, err := service.NormalizeSAPBaseURL(ep.BaseURL)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	ep.BaseURL = cleanBase

	if err := c.PGRepo.SaveSAPEndpoint(ctx.Request.Context(), &ep); err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": fmt.Sprintf("Endpoint %s (%s) berhasil disimpan", ep.ServiceCode, ep.Username),
	})
}

// ExecuteSAPTest godoc
// @Summary      Eksekusi Payload Test ke SAP Grow (Sandbox Tester)
// @Description  Mengirimkan payload HTTP POST / PATCH / GET langsung ke server SAP Grow S/4HANA Cloud dengan auto CSRF handshake & Basic Auth
// @Tags         SAP Sandbox
// @Accept       json
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Failure      400  {object}  ErrorResponse
// @Failure      404  {object}  ErrorResponse
// @Router       /sap/execute-test [post]
func (c *WebController) ExecuteSAPTest(ctx *gin.Context) {
	if c.PGRepo == nil || c.SyncSvc == nil || c.SyncSvc.SAPClient == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "SAP client service is not initialized"})
		return
	}

	var req struct {
		ServiceCode string      `json:"service_code"`
		Method      string      `json:"method"`
		CustomPath  string      `json:"custom_path"`
		Payload     interface{} `json:"payload"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "Format request tidak valid: " + err.Error()})
		return
	}

	if req.ServiceCode == "" {
		req.ServiceCode = "PO"
	}
	if req.Method == "" {
		req.Method = "POST"
	}

	ep, err := c.PGRepo.GetSAPEndpointByCode(ctx.Request.Context(), req.ServiceCode)
	if err != nil || ep == nil {
		ctx.JSON(http.StatusNotFound, ErrorResponse{Error: fmt.Sprintf("Service '%s' tidak ditemukan di database", req.ServiceCode)})
		return
	}

	if custom := strings.TrimSpace(req.CustomPath); custom != "" {
		epCopy := *ep
		if strings.HasPrefix(custom, "/") || strings.HasPrefix(custom, "(") || strings.HasPrefix(custom, "?") {
			epCopy.EndpointPath = epCopy.EndpointPath + custom
		} else {
			epCopy.EndpointPath = epCopy.EndpointPath + "/" + custom
		}
		ep = &epCopy
	}

	var payloadBytes []byte
	if req.Payload != nil {
		payloadBytes, _ = json.Marshal(req.Payload)
	}

	statusCode, sapDocNo, respBody, sapErr := c.SyncSvc.SAPClient.ExecuteOData(ep, req.Method, payloadBytes)

	// Catat ke integration logs untuk audit trail
	logStatus := "SUCCESS"
	errMsg := ""
	if sapErr != nil {
		logStatus = "FAILED"
		errMsg = sapErr.Error()
	}
	_ = c.PGRepo.InsertIntegrationLog(
		ctx.Request.Context(),
		fmt.Sprintf("SANDBOX-%s-%d", ep.ServiceCode, time.Now().Unix()),
		"SANDBOX_PANEL",
		"SAP GROW",
		ep.ServiceCode,
		sapDocNo,
		logStatus,
		errMsg,
		fmt.Sprintf("Sandbox %s test execution via %s (%s)", req.Method, ep.ScenarioID, ep.Username),
	)

	ctx.JSON(http.StatusOK, gin.H{
		"status":         "executed",
		"http_code":      statusCode,
		"service_code":   ep.ServiceCode,
		"scenario_id":    ep.ScenarioID,
		"username":       ep.Username,
		"sap_document_no": sapDocNo,
		"response":       respBody,
		"error":          errMsg,
	})
}

// SchedulerStatusResponse merepresentasikan respons status scheduler
type SchedulerStatusResponse struct {
	Status          string `json:"status" example:"success"`
	AutoPullEnabled bool   `json:"auto_pull_enabled" example:"true"`
	EnvSetting      string `json:"env_setting" example:"true"`
	BatchLimit      int    `json:"batch_limit" example:"1"`
	Message         string `json:"message,omitempty" example:"Auto-pull status di database berhasil diatur"`
}

// GetSchedulerStatus godoc
// @Summary      Cek Status Pengaturan Auto-Pull
// @Description  Memeriksa status aktif/nonaktif fitur penarikan data otomatis dari Maximo (berdasarkan .env dan DB)
// @Tags         Scheduler
// @Produce      json
// @Success      200  {object}  SchedulerStatusResponse
// @Router       /scheduler/status [get]
func (c *WebController) GetSchedulerStatus(ctx *gin.Context) {
	if c.PGRepo == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "Database repository is not available"})
		return
	}

	isActive, batchLimit := c.PGRepo.IsAutoPullActive(ctx.Request.Context())
	envPull := os.Getenv("AUTO_PULL_ENABLED")
	if envPull == "" {
		envPull = os.Getenv("ENABLE_AUTO_PULL")
	}

	ctx.JSON(http.StatusOK, SchedulerStatusResponse{
		Status:          "success",
		AutoPullEnabled: isActive,
		EnvSetting:      envPull,
		BatchLimit:      batchLimit,
	})
}

// ToggleAutoPull godoc
// @Summary      Ubah Status On/Off Auto-Pull di Database
// @Description  Mengubah status aktif/nonaktif auto get data from Maximo pada database runtime
// @Tags         Scheduler
// @Accept       json
// @Produce      json
// @Param        active  query     bool  false  "Status aktif (true/false)"
// @Success      200     {object}  SchedulerStatusResponse
// @Router       /scheduler/toggle [post]
func (c *WebController) ToggleAutoPull(ctx *gin.Context) {
	if c.PGRepo == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "Database repository is not available"})
		return
	}

	var targetActive bool = true
	hasParam := false

	var body struct {
		Active *bool `json:"active"`
	}
	if err := ctx.ShouldBindJSON(&body); err == nil && body.Active != nil {
		targetActive = *body.Active
		hasParam = true
	}

	if !hasParam {
		q := ctx.DefaultQuery("active", "")
		if q != "" {
			targetActive = (q == "true" || q == "1" || q == "on")
			hasParam = true
		}
	}

	if !hasParam {
		currentActive, _ := c.PGRepo.IsAutoPullActive(ctx.Request.Context())
		targetActive = !currentActive
	}

	if err := c.PGRepo.SetAutoPullActive(ctx.Request.Context(), targetActive); err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}

	effectiveActive, limit := c.PGRepo.IsAutoPullActive(ctx.Request.Context())
	envPull := os.Getenv("AUTO_PULL_ENABLED")
	if envPull == "" {
		envPull = os.Getenv("ENABLE_AUTO_PULL")
	}

	ctx.JSON(http.StatusOK, SchedulerStatusResponse{
		Status:          "success",
		AutoPullEnabled: effectiveActive,
		EnvSetting:      envPull,
		BatchLimit:      limit,
		Message:         fmt.Sprintf("Auto-pull status di database berhasil diatur ke: %v", targetActive),
	})
}

// ReceiveExchangeRate godoc
// @Summary      Menerima Update Kurs Pajak / Exchange Rate (KMK)
// @Description  Mencatat setiap kiriman ke exchange_rate_log_headers + exchange_rate_logs (1 baris per rate), lalu mengantre
// @Description  pengiriman ke SAP secara async (push worker). Kurs yang dikonfirmasi SAP disalin ke exchange_rate_transactions
// @Description  dengan log_id menunjuk baris rate asal. Kiriman identik dengan kiriman aktif sebelumnya dicatat sebagai DUPLICATE.
// @Tags         Exchange Rate
// @Accept       json
// @Produce      json
// @Param        payload       body   model.MaximoExchangeRatePayload  true   "Payload Kurs Pajak dari Maximo / Kemenkeu"
// @Param        received_via  query  string  false  "Asal kiriman: WEBHOOK (default) / PANEL"
// @Param        received_by   query  string  false  "User pengirim (diisi Panel)"
// @Success      202     {object}  map[string]interface{}
// @Failure      400     {object}  ErrorResponse
// @Failure      500     {object}  ErrorResponse
// @Router       /exchange-rate [post]
func (c *WebController) ReceiveExchangeRate(ctx *gin.Context) {
	if c.PGRepo == nil || c.PGRepo.Pool == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "PostgreSQL database pool is not connected"})
		return
	}

	rawBytes, err := ctx.GetRawData()
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "Failed reading request payload: " + err.Error()})
		return
	}

	var payload model.MaximoExchangeRatePayload
	if err := json.Unmarshal(rawBytes, &payload); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "Invalid JSON format: " + err.Error()})
		return
	}
	if errs := validateExchangeRatePayload(&payload); len(errs) > 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "payload kurs tidak valid", "details": errs})
		return
	}

	receipt, err := c.PGRepo.InsertExchangeRateReceipt(ctx.Request.Context(), &payload, rawBytes, repository.ExchangeRateReceiptMeta{
		ReceivedVia: ctx.Query("received_via"),
		ReceivedBy:  ctx.Query("received_by"),
	})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	meta := fmt.Sprintf(`{"kmk_number":%q,"receipt_no":%q,"rates_count":%d,"source":%q,"duplicate":%v}`,
		payload.Period.KMKNumber, receipt.ReceiptNo, len(payload.Rates), payload.Source, receipt.Duplicate)
	_ = c.PGRepo.InsertIntegrationLog(ctx.Request.Context(), uuid.New().String(), "MAXIMO", "POSTGRESQL", "EXCHANGE_RATE", receipt.ReceiptNo, "SUCCESS", "", meta)

	resp := gin.H{
		"status":          "accepted",
		"message":         fmt.Sprintf("%d kurs KMK %s tercatat di log (%s)", len(receipt.LogIDs), payload.Period.KMKNumber, receipt.ReceiptNo),
		"event":           payload.Event,
		"kmk_number":      payload.Period.KMKNumber,
		"valid_from":      payload.Period.ValidFrom,
		"valid_to":        payload.Period.ValidTo,
		"receipt_no":      receipt.ReceiptNo,
		"header_id":       receipt.HeaderID,
		"log_ids":         receipt.LogIDs,
		"rates_logged":    len(receipt.LogIDs),
		"duplicate":       receipt.Duplicate,
		"superseded_logs": receipt.SupersededLog,
	}
	if receipt.Duplicate {
		resp["message"] = fmt.Sprintf("Kiriman identik dengan %s; dicatat sebagai DUPLICATE dan tidak diantre ulang ke SAP", receipt.DuplicateOf)
		resp["duplicate_of"] = receipt.DuplicateOf
	} else if c.OnExchangeRatesSaved != nil {
		// Hanya membuat dokumen antrean; pengiriman ke SAP dilakukan push worker (async).
		if qres, qerr := c.OnExchangeRatesSaved(ctx.Request.Context(), receipt.HeaderID); qerr != nil {
			resp["queue_error"] = qerr.Error()
			if qres != nil {
				resp["queue"] = qres
			}
		} else {
			resp["queue"] = qres
		}
	} else {
		resp["queue"] = "auto-queue nonaktif (FIN_EXRATE_AUTO_PUSH=false); antre manual dari panel"
	}
	ctx.JSON(http.StatusAccepted, resp)
}

// validateExchangeRatePayload memeriksa field wajib payload kurs sebelum dicatat.
func validateExchangeRatePayload(p *model.MaximoExchangeRatePayload) []string {
	var errs []string
	if strings.TrimSpace(p.Period.KMKNumber) == "" {
		errs = append(errs, "period.kmk_number wajib diisi")
	}
	for _, f := range []struct{ name, val string }{{"period.valid_from", p.Period.ValidFrom}, {"period.valid_to", p.Period.ValidTo}} {
		if v := strings.TrimSpace(f.val); v != "" {
			if _, err := time.Parse("2006-01-02", v); err != nil {
				errs = append(errs, f.name+" harus berformat YYYY-MM-DD")
			}
		}
	}
	if len(p.Rates) == 0 {
		errs = append(errs, "rates tidak boleh kosong")
	}
	seen := map[string]bool{}
	for i, rt := range p.Rates {
		ccy := model.NormalizeExchangeRateCurrencyCode(rt.CurrencyCode)
		switch {
		case ccy == "":
			errs = append(errs, fmt.Sprintf("rates[%d].currency_code wajib diisi", i))
		case seen[ccy]:
			errs = append(errs, fmt.Sprintf("rates[%d].currency_code %s duplikat dalam satu kiriman", i, ccy))
		}
		seen[ccy] = true
		if rt.Rate <= 0 {
			errs = append(errs, fmt.Sprintf("rates[%d].rate %s harus lebih dari 0", i, ccy))
		}
		if rt.Unit < 0 {
			errs = append(errs, fmt.Sprintf("rates[%d].unit %s tidak boleh negatif", i, ccy))
		}
	}
	return errs
}

// GetExchangeRates godoc
// @Summary      Daftar kurs yang sudah dikonfirmasi SAP (exchange_rate_transactions)
// @Description  Setiap baris membawa log_id dan receipt_no kiriman asalnya.
// @Tags         Exchange Rate
// @Produce      json
// @Param        kmk_number  query  string  false  "Filter nomor KMK"
// @Param        limit       query  int     false  "Jumlah baris (default 100)"
// @Router       /exchange-rates [get]
func (c *WebController) GetExchangeRates(ctx *gin.Context) {
	if c.PGRepo == nil || c.PGRepo.Pool == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "Database repository is not available"})
		return
	}
	limit := 100
	if l := ctx.Query("limit"); l != "" {
		if val, err := strconv.Atoi(l); err == nil && val > 0 {
			limit = val
		}
	}
	rates, total, err := c.PGRepo.ListExchangeRateTransactions(ctx.Request.Context(), repository.ExchangeRateLogFilter{
		KMK: ctx.Query("kmk_number"), PageSize: limit,
	})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "total": total, "data": rates})
}

// GetUOMMappings godoc
// @Summary      Mengambil Daftar Master Data Pemetaan UOM Maximo ke SAP
// @Tags         UOM Mapping
// @Produce      json
// @Router       /uom-mappings [get]
func (c *WebController) GetUOMMappings(ctx *gin.Context) {
	if c.PGRepo == nil || c.PGRepo.Pool == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "Database repository is not available"})
		return
	}

	list, err := c.PGRepo.GetUOMMappings(ctx.Request.Context())
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"status": "success",
		"total":  len(list),
		"data":   list,
	})
}

// GetSAPMaterialDocumentDetail godoc
// @Summary      Mengecek Live Detail Material Document / Goods Receipt dari SAP Grow
// @Tags         SAP Inspection
// @Produce      json
// @Param        doc_no   path      string  true  "Material Document No (e.g. 202500000001 or 5000000000)"
// @Param        year     query     string  false "Material Document Year (default: 2025)"
// @Router       /sap/material-document/{doc_no} [get]
func (c *WebController) GetSAPMaterialDocumentDetail(ctx *gin.Context) {
	docNo := ctx.Param("doc_no")
	if docNo == "" {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "Parameter doc_no is required"})
		return
	}

	year := ctx.DefaultQuery("year", "2025")

	// Ambil endpoint konfigurasi untuk Material Document
	ep, err := c.PGRepo.GetSAPEndpointByCode(ctx.Request.Context(), "MATERIAL_DOC_DETAIL")
	if err != nil || ep == nil {
		ep, err = c.PGRepo.GetSAPEndpointByCode(ctx.Request.Context(), "GR_WITH_PO")
	}

	if ep == nil {
		// Host, path & kredensial wajib dari sap_endpoints (Panel), tidak ada fallback literal di kode.
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "Endpoint SAP MATERIAL_DOC_DETAIL / GR_WITH_PO tidak terdaftar di sap_endpoints"})
		return
	}

	// Root layanan Material Document diambil dari endpoint_path (default .../API_MATERIAL_DOCUMENT_SRV).
	headerPath, pErr := client.ServicePath(ep, "A_MaterialDocumentHeader")
	if pErr != nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: pErr.Error()})
		return
	}
	customEP := *ep
	if strings.Contains(docNo, "(") {
		customEP.EndpointPath = headerPath + docNo
	} else if len(docNo) == 12 && (strings.HasPrefix(docNo, "2024") || strings.HasPrefix(docNo, "2025") || strings.HasPrefix(docNo, "2026")) {
		// Contoh nomor 12 digit: 202500000001 (Tahun 2025, Dokumen 00000001)
		customEP.EndpointPath = fmt.Sprintf("%s(MaterialDocumentYear='%s',MaterialDocument='%s')?$expand=to_MaterialDocumentItem", headerPath, docNo[:4], docNo[4:])
	} else {
		// Standar composite key SAP OData v2: MaterialDocumentYear & MaterialDocument
		customEP.EndpointPath = fmt.Sprintf("%s(MaterialDocumentYear='%s',MaterialDocument='%s')?$expand=to_MaterialDocumentItem", headerPath, year, docNo)
	}

	statusCode, sapDocNo, respBody, sapErr := c.SyncSvc.SAPClient.ExecuteOData(&customEP, "GET", nil)

	errMsg := ""
	if sapErr != nil {
		errMsg = sapErr.Error()
	}

	var parsedBody interface{}
	if err := json.Unmarshal([]byte(respBody), &parsedBody); err == nil {
		ctx.JSON(http.StatusOK, gin.H{
			"status":          "success",
			"http_code":       statusCode,
			"material_doc_no": docNo,
			"year":            year,
			"endpoint_path":   customEP.EndpointPath,
			"sap_document_no": sapDocNo,
			"data":            parsedBody,
			"error":           errMsg,
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"status":          "success",
		"http_code":       statusCode,
		"material_doc_no": docNo,
		"year":            year,
		"endpoint_path":   customEP.EndpointPath,
		"sap_document_no": sapDocNo,
		"raw_response":    respBody,
		"error":           errMsg,
	})
}

// DBConnectionInfo holds sanitized database connection metadata derived from ENV/defaults (passwords are never exposed).
type DBConnectionInfo struct {
	Name      string `json:"name"`
	Driver    string `json:"driver"`
	Host      string `json:"host"`
	Port      string `json:"port"`
	Database  string `json:"database"`
	Username  string `json:"username"`
	Params    string `json:"params,omitempty"`
	MaskedDSN string `json:"masked_dsn"`
	Source    string `json:"source"`
	Status    string `json:"status"` // connected, disconnected, mock
	Error     string `json:"error,omitempty"`
}

// SystemConnectionsResponse returns active database & environment targets of the Middleware Engine.
type SystemConnectionsResponse struct {
	EnginePort          string           `json:"engine_port"`
	Postgres            DBConnectionInfo `json:"postgres"`
	SQLServer           DBConnectionInfo `json:"sql_server"`
	SAPBaseURL          string           `json:"sap_base_url"`
	SAPUser             string           `json:"sap_user"`
	SAPPlants           string           `json:"sap_product_plants"`
	AutoPullEnabled     string           `json:"auto_pull_enabled"`
	PullIntervalMinutes string           `json:"pull_interval_minutes"`
	PullBatchLimit      string           `json:"pull_batch_limit"`
	PullOnlyTables      []string         `json:"pull_only_tables"`
	PullIgnoreTables    []string         `json:"pull_ignore_tables"`
}

// parseConnStringInfo extracts host/port/database/username and masks credentials cleanly,
// including URLs whose passwords contain unescaped '@' characters (e.g. sqlserver://user:P@ss@host:1433?database=db).
func parseConnStringInfo(name, driver, defaultScheme, raw, source string) DBConnectionInfo {
	info := DBConnectionInfo{
		Name:   name,
		Driver: driver,
		Source: source,
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return info
	}

	scheme := defaultScheme
	rest := trimmed
	if idx := strings.Index(trimmed, "://"); idx != -1 {
		scheme = trimmed[:idx]
		rest = trimmed[idx+3:]
	} else if strings.Contains(trimmed, ";") && strings.Contains(trimmed, "=") {
		// Key-value ADO/ODBC format: server=host,port;user id=u;password=p;database=db
		var maskedParts []string
		for _, part := range strings.Split(trimmed, ";") {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			kv := strings.SplitN(p, "=", 2)
			if len(kv) != 2 {
				maskedParts = append(maskedParts, p)
				continue
			}
			k := strings.ToLower(strings.TrimSpace(kv[0]))
			v := strings.TrimSpace(kv[1])
			switch k {
			case "server", "data source", "host":
				hp := strings.ReplaceAll(v, ",", ":")
				if h, pt, ok := strings.Cut(hp, ":"); ok {
					info.Host = h
					info.Port = pt
				} else {
					info.Host = hp
				}
				maskedParts = append(maskedParts, kv[0]+"="+v)
			case "port":
				info.Port = v
				maskedParts = append(maskedParts, kv[0]+"="+v)
			case "database", "initial catalog", "dbname":
				info.Database = v
				maskedParts = append(maskedParts, kv[0]+"="+v)
			case "user", "user id", "uid":
				info.Username = v
				maskedParts = append(maskedParts, kv[0]+"="+v)
			case "password", "pwd":
				maskedParts = append(maskedParts, kv[0]+"=***")
			default:
				maskedParts = append(maskedParts, kv[0]+"="+v)
			}
		}
		info.MaskedDSN = strings.Join(maskedParts, ";")
		return info
	}

	authorityPath := rest
	rawQuery := ""
	if qIdx := strings.Index(rest, "?"); qIdx != -1 {
		authorityPath = rest[:qIdx]
		rawQuery = rest[qIdx+1:]
	}

	hostPath := authorityPath
	if atIdx := strings.LastIndex(authorityPath, "@"); atIdx != -1 {
		userInfo := authorityPath[:atIdx]
		hostPath = authorityPath[atIdx+1:]
		if colonIdx := strings.Index(userInfo, ":"); colonIdx != -1 {
			info.Username = userInfo[:colonIdx]
		} else {
			info.Username = userInfo
		}
	}

	hostPort := hostPath
	if slashIdx := strings.Index(hostPath, "/"); slashIdx != -1 {
		hostPort = hostPath[:slashIdx]
		info.Database = strings.TrimPrefix(hostPath[slashIdx:], "/")
	}

	if h, pt, ok := strings.Cut(hostPort, ":"); ok {
		info.Host = h
		info.Port = pt
	} else {
		info.Host = hostPort
	}

	if rawQuery != "" {
		info.Params = rawQuery
		if qVals, err := url.ParseQuery(rawQuery); err == nil {
			if db := qVals.Get("database"); db != "" && info.Database == "" {
				info.Database = db
			}
		}
	}

	maskedAuth := ""
	if info.Username != "" {
		maskedAuth = info.Username + ":***@"
	}
	maskedPath := hostPort
	if slashIdx := strings.Index(hostPath, "/"); slashIdx != -1 {
		maskedPath += hostPath[slashIdx:]
	}
	info.MaskedDSN = scheme + "://" + maskedAuth + maskedPath
	if rawQuery != "" {
		info.MaskedDSN += "?" + rawQuery
	}
	return info
}

// GetSystemConnections godoc
// @Summary      Informasi Koneksi Database & ENV Middleware Engine
// @Description  Mengembalikan target database PostgreSQL, SQL Server Maximo, dan konfigurasi ENV aktif (password disensor)
// @Tags         System
// @Produce      json
// @Success      200  {object}  SystemConnectionsResponse
// @Router       /system/connections [get]
func (c *WebController) GetSystemConnections(ctx *gin.Context) {
	pingCtx, cancel := context.WithTimeout(ctx.Request.Context(), 2*time.Second)
	defer cancel()

	// 1. PostgreSQL Staging DB
	pgRaw := strings.TrimSpace(os.Getenv("PG_CONN_STRING"))
	pgSource := "ENV (PG_CONN_STRING)"
	if pgRaw == "" {
		pgRaw = "postgres://postgres:postgres123@localhost:5432/bpi_middleware_db?sslmode=disable"
		pgSource = "Default (PG_CONN_STRING kosong)"
	}
	pgInfo := parseConnStringInfo("Engine PostgreSQL (Staging DB)", "PostgreSQL", "postgres", pgRaw, pgSource)
	if c.PGRepo != nil && c.PGRepo.Pool != nil {
		if err := c.PGRepo.Pool.Ping(pingCtx); err != nil {
			pgInfo.Status = "disconnected"
			pgInfo.Error = err.Error()
		} else {
			pgInfo.Status = "connected"
		}
	} else {
		pgInfo.Status = "disconnected"
		pgInfo.Error = "PostgreSQL pool is not initialized"
	}

	// 2. SQL Server Maximo DB
	sqlRaw := strings.TrimSpace(os.Getenv("SQL_CONN_STRING"))
	sqlInfo := DBConnectionInfo{
		Name:   "Maximo SQL Server",
		Driver: "SQL Server",
	}
	if sqlRaw == "" {
		sqlInfo.Source = "Mock Mode (SQL_CONN_STRING kosong)"
		sqlInfo.Status = "mock"
		sqlInfo.MaskedDSN = "(Mock Mode)"
	} else {
		sqlInfo = parseConnStringInfo("Maximo SQL Server", "SQL Server", "sqlserver", sqlRaw, "ENV (SQL_CONN_STRING)")
		if c.SyncSvc != nil && c.SyncSvc.SQLRepo != nil && c.SyncSvc.SQLRepo.DB != nil {
			if err := c.SyncSvc.SQLRepo.DB.PingContext(pingCtx); err != nil {
				sqlInfo.Status = "disconnected"
				sqlInfo.Error = err.Error()
			} else {
				sqlInfo.Status = "connected"
			}
		} else {
			sqlInfo.Status = "disconnected"
			sqlInfo.Error = "SQL Server DB handle is not initialized"
		}
	}

	enginePort := strings.TrimSpace(os.Getenv("APP_PORT"))
	if enginePort == "" {
		enginePort = "8085"
	}
	sapBaseURL := strings.TrimSpace(os.Getenv("SAP_BASE_URL"))
	if sapBaseURL == "" {
		sapBaseURL = "MOCK"
	}
	autoPull := strings.TrimSpace(os.Getenv("AUTO_PULL_ENABLED"))
	if autoPull == "" {
		autoPull = strings.TrimSpace(os.Getenv("ENABLE_AUTO_PULL"))
	}
	if autoPull == "" {
		autoPull = "true (default)"
	}

	ctx.JSON(http.StatusOK, SystemConnectionsResponse{
		EnginePort:          enginePort,
		Postgres:            pgInfo,
		SQLServer:           sqlInfo,
		SAPBaseURL:          sapBaseURL,
		SAPUser:             strings.TrimSpace(os.Getenv("SAP_USER")),
		SAPPlants:           strings.TrimSpace(os.Getenv("SAP_PRODUCT_PLANTS")),
		AutoPullEnabled:     autoPull,
		PullIntervalMinutes: strings.TrimSpace(os.Getenv("PULL_INTERVAL_MINUTES")),
		PullBatchLimit:      strings.TrimSpace(os.Getenv("PULL_BATCH_LIMIT")),
		PullOnlyTables:      repository.ParseOnlyIfaceTables(),
		PullIgnoreTables:    repository.ParseIgnoredIfaceTables(),
	})
}

// GetSystemLogs godoc
// @Summary      Membaca Trailing Log File Middleware Engine (error.log / scheduler.log / app.log)
// @Description  Mengembalikan baris log terbaru dari file error.log, scheduler.log, atau app.log pada direktori LOG_DIR
// @Tags         System
// @Produce      json
// @Param        type   query     string  false  "Jenis log: error (default), scheduler, app"
// @Param        lines  query     int     false  "Jumlah baris terakhir (default 200, max 1000)"
// @Success      200  {object}  map[string]interface{}
// @Failure      400  {object}  ErrorResponse
// @Router       /system/logs [get]
func (c *WebController) GetSystemLogs(ctx *gin.Context) {
	logType := ctx.DefaultQuery("type", "error")
	linesCount, _ := strconv.Atoi(ctx.DefaultQuery("lines", "200"))

	lines, filePath, err := logger.ReadTailLines(logType, linesCount)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"status":    "success",
		"type":      logType,
		"file_path": filePath,
		"count":     len(lines),
		"lines":     lines,
	})
}

