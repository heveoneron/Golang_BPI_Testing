package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
	"golang-bpi-testing/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// maxUploadBytes membatasi ukuran file upload Excel/CSV (10 MB).
const maxUploadBytes = 10 << 20

// FinanceController menangani endpoint RICEF 1-9 di bawah /api/v1/finance.
type FinanceController struct {
	Svc       *service.FinanceService
	Scheduler *service.ModuleScheduler // scheduler per modul (opsional; nil = endpoint scheduler 503)
}

func NewFinanceController(svc *service.FinanceService) *FinanceController {
	return &FinanceController{Svc: svc}
}

// ValidationErrorResponse dipakai untuk error validasi (HTTP 422).
type ValidationErrorResponse struct {
	Error   string   `json:"error" example:"validation failed"`
	Details []string `json:"details"`
}

func (c *FinanceController) ready(ctx *gin.Context) bool {
	if c.Svc == nil || c.Svc.PGRepo == nil || c.Svc.PGRepo.Pool == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "PostgreSQL database pool is not connected"})
		return false
	}
	return true
}

func respondFinanceError(ctx *gin.Context, err error) {
	var vErr *service.ValidationError
	switch {
	case errors.As(err, &vErr):
		ctx.JSON(http.StatusUnprocessableEntity, ValidationErrorResponse{Error: "validation failed", Details: vErr.Messages})
	case errors.Is(err, repository.ErrInUse):
		ctx.JSON(http.StatusConflict, ErrorResponse{Error: err.Error()})
	case errors.Is(err, repository.ErrAlreadyPosted):
		ctx.JSON(http.StatusConflict, ErrorResponse{Error: err.Error()})
	case errors.Is(err, repository.ErrNotFound):
		ctx.JSON(http.StatusNotFound, ErrorResponse{Error: err.Error()})
	default:
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
	}
}

func queryInt(ctx *gin.Context, key string, def int) int {
	if v, err := strconv.Atoi(ctx.Query(key)); err == nil && v > 0 {
		return v
	}
	return def
}

// ===================== RICEF 1 =====================

// ListBudgetMasters godoc
// @Summary      [RICEF 1] Daftar pagu budget
// @Description  Pagu per kombinasi CostCenter-BudgetCode beserta sisa (approved - lock RESERVED/COMMITTED)
// @Tags         Finance - Budget
// @Produce      json
// @Param        year  query  int  false  "Tahun budget (kosong = semua)"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/budget/masters [get]
func (c *FinanceController) ListBudgetMasters(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	year, _ := strconv.Atoi(ctx.Query("year"))
	masters, err := c.Svc.PGRepo.ListBudgetMasters(ctx.Request.Context(), year)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	adjustments, _ := c.Svc.PGRepo.ListBudgetAdjustments(ctx.Request.Context(), 100)
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": masters, "adjustments": adjustments})
}

type budgetMasterRequest struct {
	MainAccount                 string   `json:"main_account" example:"513043"`
	BudgetCode                  string   `json:"budget_code" example:"28011"`
	Year                        int      `json:"year" example:"2026"`
	ApprovedBudget              float64  `json:"approved_budget" example:"500000000"`
	Type                        string   `json:"type,omitempty" example:"OPX"`
	RemainingBudgetPaymentBased *float64 `json:"remaining_budget_payment_based,omitempty"`
	Status                      string   `json:"status,omitempty" example:"APPR"`
}

// SaveBudgetMaster godoc
// @Summary      [RICEF 1] Simpan pagu budget
// @Tags         Finance - Budget
// @Accept       json
// @Produce      json
// @Param        payload  body  budgetMasterRequest  true  "Pagu"
// @Success      200  {object}  map[string]interface{}
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/budget/masters [post]
func (c *FinanceController) SaveBudgetMaster(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req budgetMasterRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	var errs []string
	if strings.TrimSpace(req.MainAccount) == "" || strings.TrimSpace(req.BudgetCode) == "" || req.Year <= 0 || req.ApprovedBudget < 0 {
		errs = append(errs, "main_account, budget_code and year are required and approved_budget cannot be negative")
	}
	req.Type = strings.ToUpper(strings.TrimSpace(req.Type))
	if req.Type != "" && req.Type != "OPX" && req.Type != "CPX" {
		errs = append(errs, "type must be OPX or CPX")
	}
	if len(errs) > 0 {
		respondFinanceError(ctx, &service.ValidationError{Messages: errs})
		return
	}
	combo := service.BudgetCombination(req.MainAccount, req.BudgetCode)
	if err := c.Svc.PGRepo.UpsertBudgetMaster(ctx.Request.Context(), model.BudgetMaster{
		BudgetCombination: combo, BudgetYear: req.Year, BudgetCode: strings.TrimSpace(req.BudgetCode), Type: req.Type,
		ApprovedBudget: req.ApprovedBudget, RemainingBudgetPaymentBased: req.RemainingBudgetPaymentBased,
		Status: strings.ToUpper(strings.TrimSpace(req.Status)),
	}); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "budget_combination": combo})
}

// SupplementBudget godoc
// @Summary      [RICEF 1] Supplement budget cost center
// @Tags         Finance - Budget
// @Accept       json
// @Produce      json
// @Param        payload  body  model.BudgetSupplementRequest  true  "Supplement"
// @Success      202  {object}  model.BudgetAdjustment
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/budget/supplement [post]
func (c *FinanceController) SupplementBudget(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req model.BudgetSupplementRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	adj, err := c.Svc.SupplementBudget(ctx.Request.Context(), req)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusAccepted, adj)
}

// TransferBudget godoc
// @Summary      [RICEF 1] Transfer budget antar cost center
// @Tags         Finance - Budget
// @Accept       json
// @Produce      json
// @Param        payload  body  model.BudgetTransferRequest  true  "Transfer"
// @Success      202  {object}  model.BudgetAdjustment
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/budget/transfer [post]
func (c *FinanceController) TransferBudget(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req model.BudgetTransferRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	adj, err := c.Svc.TransferBudget(ctx.Request.Context(), req)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusAccepted, adj)
}

// ListBudgetLocks godoc
// @Summary      [RICEF 1] Daftar budget lock
// @Tags         Finance - Budget
// @Produce      json
// @Param        status  query  string  false  "RESERVED / COMMITTED / RELEASED"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/budget/locks [get]
func (c *FinanceController) ListBudgetLocks(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	locks, err := c.Svc.PGRepo.ListBudgetLocks(ctx.Request.Context(), ctx.Query("status"), queryInt(ctx, "limit", 200))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": locks})
}

type releaseLockRequest struct {
	ReferenceDocType string `json:"reference_doc_type" example:"PO"`
	ReferenceDocNo   string `json:"reference_doc_no" example:"4500016528"`
}

// ReleaseBudgetLock godoc
// @Summary      [RICEF 1] Lepas budget lock manual
// @Tags         Finance - Budget
// @Accept       json
// @Produce      json
// @Param        payload  body  releaseLockRequest  true  "Referensi dokumen"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/budget/locks/release [post]
func (c *FinanceController) ReleaseBudgetLock(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req releaseLockRequest
	if err := ctx.ShouldBindJSON(&req); err != nil || req.ReferenceDocType == "" || req.ReferenceDocNo == "" {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "reference_doc_type and reference_doc_no are required"})
		return
	}
	n, err := c.Svc.PGRepo.ReleaseBudgetLocksManual(ctx.Request.Context(), strings.ToUpper(req.ReferenceDocType), req.ReferenceDocNo)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	if n == 0 {
		ctx.JSON(http.StatusNotFound, ErrorResponse{Error: "no active lock for that reference"})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "released": n})
}

// ===================== RICEF 2 =====================

// CreateJournalEntry godoc
// @Summary      [RICEF 2] Buat Journal Entry GI (dikirim via SOAP)
// @Description  Validasi keseimbangan debit/kredit, tahan pagu per cost center + budget code, lalu antre kirim SOAP
// @Tags         Finance - Journal
// @Accept       json
// @Produce      json
// @Param        payload  body  model.JournalEntryRequest  true  "Jurnal"
// @Success      202  {object}  map[string]interface{}
// @Failure      409  {object}  ErrorResponse
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/journal-entries [post]
func (c *FinanceController) CreateJournalEntry(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req model.JournalEntryRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	ref, err := c.Svc.CreateJournalEntry(ctx.Request.Context(), req)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusAccepted, gin.H{"status": "queued", "doc_type": model.DocTypeJournalGI, "document_no": ref})
}

// ProcessGoodsIssueOrAdjustment godoc
// @Summary      [DJ-MM-ENH-ZME003] Determinasi & Buat Journal Entry GI / Stock Adjustment
// @Description  Determinasi akun GL & Cost Center berdasarkan Valuation Class, validasi pagu, antre kirim SOAP
// @Tags         Finance - Journal
// @Accept       json
// @Produce      json
// @Param        payload  body  model.GIOrAdjustmentInput  true  "Transaksi GI / Stock Adj"
// @Success      202  {object}  map[string]interface{}
// @Failure      400  {object}  ErrorResponse
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/goods-issue-adjustment [post]
func (c *FinanceController) ProcessGoodsIssueOrAdjustment(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var input model.GIOrAdjustmentInput
	if err := ctx.ShouldBindJSON(&input); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	ref, err := c.Svc.ProcessGoodsIssueOrAdjustment(ctx.Request.Context(), input)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusAccepted, gin.H{
		"status":      "queued",
		"doc_type":    model.DocTypeJournalGI,
		"document_no": ref,
		"message":     "Journal entry determined and queued",
	})
}

// ListJournalEntries godoc
// @Summary      [RICEF 2] Daftar Journal Entry GI
// @Tags         Finance - Journal
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/journal-entries [get]
func (c *FinanceController) ListJournalEntries(ctx *gin.Context) {
	c.listDocuments(ctx, model.DocTypeJournalGI)
}

func (c *FinanceController) listDocuments(ctx *gin.Context, docType string) {
	if !c.ready(ctx) {
		return
	}
	docs, err := c.Svc.PGRepo.ListDocumentsByType(ctx.Request.Context(), docType, queryInt(ctx, "limit", 200))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	out := make([]gin.H, 0, len(docs))
	for _, d := range docs {
		out = append(out, gin.H{
			"id": d.ID, "document_no": d.DocumentNo, "status": d.Status, "retry_count": d.RetryCount,
			"sap_document_no": d.SAPDocumentNo, "error_message": d.ErrorMessage,
			"raw_payload": d.RawPayload, "sap_payload": d.SAPPayload, "sap_response": d.SAPResponse,
			"created_at": d.CreatedAt, "updated_at": d.UpdatedAt,
		})
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": out})
}

// ===================== RICEF 3/4, 5, 9 =====================

// glPullTypes: tanpa kategori = nil (service memakai semua tipe aktif), dengan kategori = tipe aktif kategori itu.
func glPullTypes(ctx context.Context, svc *service.FinanceService, category string) []string {
	if strings.TrimSpace(category) == "" {
		return nil
	}
	return svc.GLPullDocTypes(ctx, category)
}

// glRequestedTypes mempersempit tipe dokumen ke query doc_type (kode dipisah koma, mis. "KR,RE").
// raw kosong = allowed apa adanya. Kode di luar allowed ditolak supaya user tahu tipe itu belum dipetakan/aktif.
func glRequestedTypes(allowed []string, raw, purpose string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return allowed, nil
	}
	ok := map[string]bool{}
	for _, c := range allowed {
		ok[c] = true
	}
	var out, bad []string
	seen := map[string]bool{}
	for _, p := range strings.Split(raw, ",") {
		c := strings.ToUpper(strings.TrimSpace(p))
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		if ok[c] {
			out = append(out, c)
		} else {
			bad = append(bad, c)
		}
	}
	if len(bad) > 0 || len(out) == 0 {
		avail := strings.Join(allowed, ", ")
		if avail == "" {
			avail = "-"
		}
		return nil, &service.ValidationError{Messages: []string{fmt.Sprintf(
			"document type %s is not registered or active for %s in G/L document types (available: %s)",
			strings.Join(bad, ", "), purpose, avail)}}
	}
	return out, nil
}

type glDocumentTypeRequest struct {
	Code           string `json:"code" example:"KR"`
	Description    string `json:"description" example:"Vendor Invoice"`
	Category       string `json:"category" example:"invoice"`
	PullFromSAP    *bool  `json:"pull_from_sap"`
	ExportToMaximo *bool  `json:"export_to_maximo"`
	IsActive       *bool  `json:"is_active"`
	UpdatedBy      string `json:"updated_by"`
}

// ListGLDocumentTypes godoc
// @Summary      [RICEF 3/4] Master tipe dokumen G/L (AccountingDocumentType)
// @Description  Tipe dokumen SAP yang ditarik dari SAP (pull_from_sap) dan diekspor ke Maximo (export_to_maximo).
// @Tags         Finance - SAP Pull
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/gl-document-types [get]
func (c *FinanceController) ListGLDocumentTypes(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	items, err := c.Svc.PGRepo.ListGLDocumentTypes(ctx.Request.Context())
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items})
}

// SaveGLDocumentType godoc
// @Summary      [RICEF 3/4] Tambah / ubah tipe dokumen G/L
// @Tags         Finance - SAP Pull
// @Accept       json
// @Produce      json
// @Param        payload  body  glDocumentTypeRequest  true  "Tipe dokumen G/L"
// @Success      200  {object}  map[string]interface{}
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/gl-document-types [post]
func (c *FinanceController) SaveGLDocumentType(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req glDocumentTypeRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid JSON: " + err.Error()})
		return
	}
	boolOr := func(b *bool) bool { return b == nil || *b }
	t := repository.GLDocumentType{
		Code: req.Code, Description: req.Description, Category: req.Category,
		PullFromSAP: boolOr(req.PullFromSAP), ExportToMaximo: boolOr(req.ExportToMaximo), IsActive: boolOr(req.IsActive),
		UpdatedBy: strings.TrimSpace(req.UpdatedBy),
	}
	if errs := repository.NormalizeGLDocumentType(&t); len(errs) > 0 {
		respondFinanceError(ctx, &service.ValidationError{Messages: errs})
		return
	}
	if err := c.Svc.PGRepo.SaveGLDocumentType(ctx.Request.Context(), t); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Document type " + t.Code + " (" + t.Category + ") saved", "data": t})
}

// DeleteGLDocumentType godoc
// @Summary      [RICEF 3/4] Hapus tipe dokumen G/L
// @Tags         Finance - SAP Pull
// @Produce      json
// @Param        code      path   string  true   "Kode tipe dokumen"
// @Param        category  query  string  false  "Kategori (journal / invoice)"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/gl-document-types/{code} [delete]
func (c *FinanceController) DeleteGLDocumentType(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	if err := c.Svc.PGRepo.DeleteGLDocumentType(ctx.Request.Context(), ctx.Param("code"), ctx.Query("category")); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Document type deleted"})
}

// ListGLLineItems godoc
// @Summary      [RICEF 3/4] Daftar header dokumen GL Line Item (Gambar 3 - 15 Kolom)
// @Tags         Finance - SAP Pull
// @Produce      json
// @Param        category      query  string  false  "journal (RICEF 3) / invoice (RICEF 4)"
// @Param        company_code  query  string  false  "Company code"
// @Param        from          query  string  false  "Posting date dari (YYYY-MM-DD)"
// @Param        to            query  string  false  "Posting date sampai (YYYY-MM-DD)"
// @Param        q             query  string  false  "Cari nomor dokumen / GL / teks"
// @Param        doc_type      query  string  false  "Tipe dokumen, pisahkan koma (mis. KR,RE)"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/gl-line-items [get]
func (c *FinanceController) ListGLLineItems(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	docTypes := c.Svc.GLViewDocTypes(ctx.Request.Context(), ctx.Query("category"))
	if raw := ctx.Query("doc_type"); strings.TrimSpace(raw) != "" {
		var err error
		if docTypes, err = glRequestedTypes(c.Svc.GLDocTypes(ctx.Request.Context(), ctx.Query("category"), ""), raw, "ditampilkan"); err != nil {
			respondFinanceError(ctx, err)
			return
		}
	}
	headers, err := c.Svc.PGRepo.ListGLDocumentHeaders(ctx.Request.Context(), repository.GLLineItemFilter{
		CompanyCode: ctx.Query("company_code"),
		Category:    ctx.Query("category"),
		FromDate:    ctx.Query("from"),
		ToDate:      ctx.Query("to"),
		DocTypes:    docTypes,
		Search:      ctx.Query("q"),
		Limit:       queryInt(ctx, "limit", 500),
	})
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": headers, "count": len(headers)})
}

// GetGLLineItemDetail godoc
// @Summary      [RICEF 3/4] Detail line items dokumen GL (Gambar 4 - 30 Kolom)
// @Tags         Finance - SAP Pull
// @Produce      json
// @Param        doc           query  string  false  "Accounting Document Number"
// @Param        key           query  string  false  "Composite key GLAccountLineItem"
// @Param        company_code  query  string  false  "Company Code"
// @Param        fiscal_year   query  string  false  "Fiscal Year"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/gl-line-items/detail [get]
func (c *FinanceController) GetGLLineItemDetail(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}

	doc := strings.TrimSpace(ctx.Query("doc"))
	key := strings.TrimSpace(ctx.Query("key"))
	companyCode := strings.TrimSpace(ctx.Query("company_code"))
	fiscalYear := strings.TrimSpace(ctx.Query("fiscal_year"))

	targetDoc := doc
	if targetDoc == "" && key != "" {
		targetDoc = key
	}

	// 1. Coba ambil seluruh 30 kolom line items dari database lokal
	if targetDoc != "" {
		items, err := c.Svc.PGRepo.GetGLDocumentLineItems(ctx.Request.Context(), companyCode, fiscalYear, targetDoc)
		if err == nil && len(items) > 0 {
			ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items, "count": len(items)})
			return
		}
	}

	// 2. Jika tidak ditemukan di database dan key tersedia, fallback ambil langsung ke SAP OData
	if key != "" {
		body, err := c.Svc.GetGLLineItemDetail(ctx.Request.Context(), key)
		if err != nil {
			respondFinanceError(ctx, err)
			return
		}
		ctx.Data(http.StatusOK, "application/json", body)
		return
	}

	ctx.JSON(http.StatusNotFound, gin.H{"status": "error", "message": "No line items for this document"})
}

// ListPaymentProposals godoc
// @Summary      [RICEF 5] Daftar payment proposal tersimpan
// @Tags         Finance - SAP Pull
// @Produce      json
// @Param        q  query  string  false  "Cari payment run / supplier / dokumen"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/payment-proposals [get]
func (c *FinanceController) ListPaymentProposals(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	items, err := c.Svc.PGRepo.ListPaymentProposals(ctx.Request.Context(), ctx.Query("q"), queryInt(ctx, "limit", 500))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items})
}

// GetSAPEnvironment godoc
// @Summary      Tenant SAP aktif: base URL per endpoint, host yang diizinkan, company code default
// @Tags         Finance - Config
// @Produce      json
// @Success      200  {object}  service.SAPEnvironment
// @Router       /finance/sap-environment [get]
func (c *FinanceController) GetSAPEnvironment(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	env, err := c.Svc.GetSAPEnvironment(ctx.Request.Context())
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, env)
}

// SetSAPBaseURLRequest memindahkan semua endpoint SAP ke base URL baru.
type SetSAPBaseURLRequest struct {
	BaseURL     string `json:"base_url" example:"https://my445160-api.s4hana.cloud.sap"`
	IncludeMock bool   `json:"include_mock"`
}

// SetSAPEnvironment godoc
// @Summary      Pindahkan semua endpoint SAP ke tenant lain (host harus ada di FIN_SAP_ALLOWED_HOSTS, atau MOCK)
// @Tags         Finance - Config
// @Accept       json
// @Produce      json
// @Param        payload  body  SetSAPBaseURLRequest  true  "Base URL baru"
// @Success      200  {object}  map[string]interface{}
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/sap-environment [put]
func (c *FinanceController) SetSAPEnvironment(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req SetSAPBaseURLRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	n, err := c.Svc.SetSAPBaseURL(ctx.Request.Context(), req.BaseURL, req.IncludeMock)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "updated_endpoints": n})
}

// DownloadBankFile godoc
// @Summary      [RICEF 5] Generate file pembayaran bank (MUFG / MUFG_V2 / BRI)
// @Tags         Finance - SAP Pull
// @Produce      text/csv
// @Param        bank        query  string  true   "MUFG, MUFG_V2, atau BRI"
// @Param        run_id      query  string  false  "Filter Payment Run ID"
// @Param        q           query  string  false  "Cari payment run / supplier / dokumen"
// @Param        value_date  query  string  false  "Tanggal efektif YYYY-MM-DD (default: tanggal payment run)"
// @Success      200  {string}  string
// @Router       /finance/payment-proposals/bank-file [get]
func (c *FinanceController) DownloadBankFile(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	bank := strings.ToUpper(strings.TrimSpace(ctx.Query("bank")))
	var valueDate time.Time
	if v := strings.TrimSpace(ctx.Query("value_date")); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			ctx.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "message": "value_date must be YYYY-MM-DD"})
			return
		}
		valueDate = t
	}
	const maxBankRows = 2000
	run := strings.TrimSpace(ctx.Query("run_id"))
	search := ctx.Query("q")
	if run != "" {
		search = run
	}

	var items []model.PaymentProposal
	var err error
	keysParam := strings.TrimSpace(ctx.Query("keys"))
	if keysParam != "" {
		var cleanKeys []string
		for _, k := range strings.Split(keysParam, ",") {
			if trimmed := strings.TrimSpace(k); trimmed != "" {
				cleanKeys = append(cleanKeys, trimmed)
			}
		}
		if len(cleanKeys) > 0 {
			items, err = c.Svc.PGRepo.ListPaymentProposalsByKeys(ctx.Request.Context(), cleanKeys)
		}
	} else {
		items, err = c.Svc.PGRepo.ListPaymentProposals(ctx.Request.Context(), search, maxBankRows)
	}
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	if len(items) >= maxBankRows {
		ctx.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "message": "more than 2000 rows; narrow it with run_id or q so the file is not cut off"})
		return
	}
	if run != "" && keysParam == "" {
		filtered := items[:0]
		for _, p := range items {
			if strings.EqualFold(p.PaymentRunID, run) {
				filtered = append(filtered, p)
			}
		}
		items = filtered
	}
	if len(items) == 0 {
		ctx.JSON(http.StatusNotFound, gin.H{"status": "error", "message": "no payment proposals for this filter or selection"})
		return
	}
	vendorList, err := c.Svc.PGRepo.ListEmployeeVendors(ctx.Request.Context(), "", 5000)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	vendors := service.VendorBankLookupFromList(vendorList)
	var data []byte
	ext := "csv"
	contentType := "text/csv; charset=utf-8"
	switch bank {
	case "MUFG", "BTMU":
		bank = "MUFG"
		data, err = service.BuildMUFGFile(items, valueDate, vendors)
	case "MUFG_V2", "MUFGV2", "BTMU_V2", "BTMUV2":
		bank = "MUFG_V2"
		ext = "txt"
		contentType = "text/plain; charset=utf-8"
		data, err = service.BuildMUFGV2File(items, valueDate, vendors)
	case "BRI":
		data, err = service.BuildBRIFile(items, valueDate, vendors)
	default:
		ctx.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "message": "bank must be MUFG, MUFG_V2, or BRI"})
		return
	}
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}

	// Tandai record yang berhasil di-generate ke database
	var genKeys []string
	for _, it := range items {
		if it.RecordKey != "" {
			genKeys = append(genKeys, it.RecordKey)
		}
	}
	if len(genKeys) > 0 {
		_ = c.Svc.PGRepo.MarkPaymentProposalsGenerated(ctx.Request.Context(), genKeys, bank)
	}

	name := fmt.Sprintf("%s-Generate_Text_File-%s.%s", bank, time.Now().Format("2006-01-02"), ext)
	ctx.Header("Access-Control-Expose-Headers", "Content-Disposition")
	ctx.Header("Content-Disposition", `attachment; filename="`+name+`"`)
	ctx.Data(http.StatusOK, contentType, data)
}

// GetPaymentJournalPrintData menyiapkan data cetak Payment Journal Form (RICEF 5 - v.15).
func (c *FinanceController) GetPaymentJournalPrintData(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var keys []string
	if rawKeys := strings.TrimSpace(ctx.Query("keys")); rawKeys != "" {
		for _, k := range strings.Split(rawKeys, ",") {
			if k = strings.TrimSpace(k); k != "" {
				keys = append(keys, k)
			}
		}
	}
	forms, err := c.Svc.GetPaymentJournalPrintData(ctx.Request.Context(), keys, ctx.Query("q"))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": forms})
}

// SyncInventoryJournals godoc
// @Summary      [RICEF 2] Tarik GI (axinvissue) & Stock Adj (axinvtrans) dari Maximo lalu antre Journal Entry SOAP
// @Tags         Finance - Journal
// @Produce      json
// @Param        days  query  int  false  "Lookback hari (default 7)"
// @Success      200  {object}  service.InventorySyncResult
// @Router       /finance/inventory/sync [post]
func (c *FinanceController) SyncInventoryJournals(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	if c.Svc.InventoryReader == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": "Maximo SQL Server connection is not available"})
		return
	}
	days := queryInt(ctx, "days", 7)
	res := c.Svc.SyncInventoryJournals(ctx.Request.Context(), c.Svc.InventoryReader, time.Now().AddDate(0, 0, -days), queryInt(ctx, "limit", 500))
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": res})
}

// ListFixedAssets godoc
// @Summary      [RICEF 9] Daftar fixed asset tersimpan
// @Tags         Finance - SAP Pull
// @Produce      json
// @Param        company_code  query  string  false  "Company code"
// @Param        q             query  string  false  "Cari nomor / deskripsi aset"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/fixed-assets [get]
func (c *FinanceController) ListFixedAssets(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	items, err := c.Svc.PGRepo.ListFixedAssets(ctx.Request.Context(), ctx.Query("company_code"), ctx.Query("q"), queryInt(ctx, "limit", 500))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items})
}

// GetFixedAssetDetail godoc
// @Summary      [RICEF 9] Detail fixed asset langsung dari SAP
// @Tags         Finance - SAP Pull
// @Produce      json
// @Param        company_code        query  string  false  "Company code (default 5110)"
// @Param        master_fixed_asset  query  string  true   "Master fixed asset"
// @Param        fixed_asset         query  string  false  "Sub-number (default 0)"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/fixed-assets/detail [get]
func (c *FinanceController) GetFixedAssetDetail(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	body, err := c.Svc.GetFixedAssetDetail(ctx.Request.Context(), ctx.Query("company_code"), ctx.Query("master_fixed_asset"), ctx.Query("fixed_asset"))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.Data(http.StatusOK, "application/json", body)
}

// TriggerSync godoc
// @Summary      [RICEF 3/4, 5, 9] Tarik data dari SAP sekarang
// @Tags         Finance - SAP Pull
// @Produce      json
// @Param        target        path   string  true   "gl / payment / asset / all"
// @Param        company_code  query  string  false  "Company code (gl, asset)"
// @Param        from          query  string  false  "gl: posting date dari (YYYY-MM-DD)"
// @Param        to            query  string  false  "gl: posting date sampai (YYYY-MM-DD)"
// @Param        category      query  string  false  "gl: journal / invoice"
// @Param        doc_type      query  string  false  "gl: tipe dokumen, pisahkan koma (mis. KR,RE)"
// @Param        filter        query  string  false  "payment: \$filter OData opsional"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/sync/{target} [post]
func (c *FinanceController) TriggerSync(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	reqCtx := ctx.Request.Context()
	var results []model.SyncResult
	switch strings.ToLower(ctx.Param("target")) {
	case "gl":
		from, to := ctx.Query("from"), ctx.Query("to")
		for _, d := range []string{from, to} {
			if d != "" && !isISODate(d) {
				respondFinanceError(ctx, &service.ValidationError{Messages: []string{"from/to must be YYYY-MM-DD"}})
				return
			}
		}
		docTypes := glPullTypes(reqCtx, c.Svc, ctx.Query("category"))
		if raw := ctx.Query("doc_type"); strings.TrimSpace(raw) != "" {
			var err error
			if docTypes, err = glRequestedTypes(c.Svc.GLPullDocTypes(reqCtx, ctx.Query("category")), raw, "pulled from SAP"); err != nil {
				respondFinanceError(ctx, err)
				return
			}
		}
		results = append(results, c.Svc.SyncGLLineItems(reqCtx, service.GLSyncOptions{
			CompanyCode: ctx.Query("company_code"), FromDate: from, ToDate: to, DocTypes: docTypes,
		}))
	case "payment":
		filter := ctx.Query("filter")
		if runID := strings.TrimSpace(ctx.Query("run_id")); runID != "" {
			runFilter := fmt.Sprintf("PaymentRunID eq '%s'", runID)
			if filter == "" {
				filter = runFilter
			} else {
				filter = fmt.Sprintf("(%s) and (%s)", filter, runFilter)
			}
		}
		results = append(results, c.Svc.SyncPaymentProposals(reqCtx, filter))
	case "invoice":
		from, to := ctx.Query("from"), ctx.Query("to")
		for _, d := range []string{from, to} {
			if d != "" && !isISODate(d) {
				respondFinanceError(ctx, &service.ValidationError{Messages: []string{"from/to must be YYYY-MM-DD"}})
				return
			}
		}
		// RICEF 4: invoice diambil dari GLAccountLineItem tipe RE/KR (sumber ekspor mxinvoice).
		results = append(results, c.Svc.SyncGLLineItems(reqCtx, service.GLSyncOptions{
			CompanyCode: ctx.Query("company_code"), FromDate: from, ToDate: to,
			DocTypes: c.Svc.GLPullDocTypes(reqCtx, "invoice"),
		}))
	case "asset":
		results = append(results, c.Svc.SyncFixedAssets(reqCtx, ctx.Query("company_code")))
	case "vendor", "vendor-master", "vendor_master":
		results = append(results, c.Svc.SyncVendorMasterFromSAP(reqCtx))
	case "all":
		results = c.Svc.SyncAll(reqCtx)
	default:
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "target must be gl, payment, asset, invoice or all"})
		return
	}
	status := http.StatusOK
	for _, r := range results {
		if r.Error != "" {
			status = http.StatusBadGateway
		}
	}
	ctx.JSON(status, gin.H{"status": map[bool]string{true: "success", false: "error"}[status == http.StatusOK], "results": results})
}

func isISODate(s string) bool {
	return len(s) == 10 && s[4] == '-' && s[7] == '-'
}

// ===================== RICEF 6 =====================

type queueExchangeRateRequest struct {
	KMKNumber string `json:"kmk_number" example:"KMK 52/KM.10/2026"`
}

// QueueExchangeRates godoc
// @Summary      [RICEF 6] Antre kirim kurs KMK ke SAP
// @Tags         Finance - Exchange Rate
// @Accept       json
// @Produce      json
// @Param        payload  body  queueExchangeRateRequest  false  "Nomor KMK (kosong = terbaru)"
// @Success      202  {object}  service.ExchangeRateQueueResult
// @Router       /finance/exchange-rates/queue [post]
func (c *FinanceController) QueueExchangeRates(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req queueExchangeRateRequest
	_ = ctx.ShouldBindJSON(&req)
	if req.KMKNumber == "" {
		req.KMKNumber = ctx.Query("kmk_number")
	}
	res, err := c.Svc.QueueExchangeRates(ctx.Request.Context(), req.KMKNumber)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusAccepted, res)
}

// ListExchangeRateDocuments godoc
// @Summary      [RICEF 6] Status pengiriman kurs ke SAP
// @Tags         Finance - Exchange Rate
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/exchange-rates/documents [get]
func (c *FinanceController) ListExchangeRateDocuments(ctx *gin.Context) {
	c.listDocuments(ctx, model.DocTypeExchangeRate)
}

// ListExchangeRateKMKs mengembalikan daftar nomor KMK yang tersedia untuk selector RICEF 6.
func (c *FinanceController) ListExchangeRateKMKs(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	list, err := c.Svc.PGRepo.ListKMKSummaries(ctx.Request.Context(), queryInt(ctx, "limit", 50))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": list})
}

func exchangeRateFilter(ctx *gin.Context) repository.ExchangeRateLogFilter {
	return repository.ExchangeRateLogFilter{
		KMK:      ctx.Query("kmk_number"),
		Status:   ctx.Query("status"),
		Search:   ctx.Query("q"),
		HeaderID: int64(queryInt(ctx, "header_id", 0)),
		LogID:    int64(queryInt(ctx, "log_id", 0)),
		Page:     queryInt(ctx, "page", 1),
		PageSize: queryInt(ctx, "page_size", 25),
	}
}

// ListExchangeRateLogs godoc
// @Summary      [RICEF 6] Log kurs masuk (1 baris per rate per kiriman)
// @Description  Menampilkan status per rate (RECEIVED/QUEUED/SENT/FAILED/SKIPPED/SUPERSEDED/DUPLICATE), status dokumen antrean, dan id transaksi hasilnya.
// @Tags         Finance - Exchange Rate
// @Produce      json
// @Param        kmk_number  query  string  false  "Filter nomor KMK"
// @Param        status      query  string  false  "Filter status log"
// @Param        q           query  string  false  "Cari mata uang / KMK / receipt"
// @Param        header_id   query  int     false  "Filter id kiriman"
// @Param        log_id      query  int     false  "Filter id log rate"
// @Param        page        query  int     false  "Halaman (default 1)"
// @Param        page_size   query  int     false  "Baris per halaman (default 25, maks 500)"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/exchange-rates/logs [get]
func (c *FinanceController) ListExchangeRateLogs(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	f := exchangeRateFilter(ctx)
	items, total, err := c.Svc.PGRepo.ListExchangeRateLogs(ctx.Request.Context(), f)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "total": total, "page": f.Page, "page_size": f.PageSize, "data": items})
}

// ListExchangeRateTransactions godoc
// @Summary      [RICEF 6] Transaksi kurs yang sudah dikonfirmasi SAP
// @Description  Setiap baris membawa log_id (baris rate asal di exchange_rate_logs) dan receipt_no kirimannya.
// @Tags         Finance - Exchange Rate
// @Produce      json
// @Param        kmk_number  query  string  false  "Filter nomor KMK"
// @Param        q           query  string  false  "Cari mata uang / KMK / receipt / dokumen SAP"
// @Param        header_id   query  int     false  "Filter id kiriman"
// @Param        log_id      query  int     false  "Filter id log rate"
// @Param        page        query  int     false  "Halaman (default 1)"
// @Param        page_size   query  int     false  "Baris per halaman (default 25, maks 500)"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/exchange-rates/transactions [get]
func (c *FinanceController) ListExchangeRateTransactions(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	f := exchangeRateFilter(ctx)
	items, total, err := c.Svc.PGRepo.ListExchangeRateTransactions(ctx.Request.Context(), f)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "total": total, "page": f.Page, "page_size": f.PageSize, "data": items})
}

// RetryExchangeRateDocument mereset status dokumen kurs KMK agar dikirim ulang worker.
func (c *FinanceController) RetryExchangeRateDocument(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := uuid.Parse(ctx.Param("id"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid document id"})
		return
	}
	if err := c.Svc.PGRepo.RetryExchangeRateDocument(ctx.Request.Context(), id); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "KMK document queued again for SAP"})
}

// DeleteExchangeRateDocument menghapus satu dokumen antrean kurs KMK.
func (c *FinanceController) DeleteExchangeRateDocument(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := uuid.Parse(ctx.Param("id"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid document id"})
		return
	}
	if err := c.Svc.PGRepo.DeleteExchangeRateDocument(ctx.Request.Context(), id); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "KMK document removed from the queue"})
}

// ===================== RICEF 7 =====================

// UploadSupplierInvoices godoc
// @Summary      [RICEF 7] Upload Excel (.xlsx) reimbursement & business trip
// @Description  Hanya menerima file .xlsx. Seluruh file ditolak bila ada baris tidak valid (HTTP 422 dengan daftar error per baris)
// @Tags         Finance - Supplier Invoice
// @Accept       multipart/form-data
// @Produce      json
// @Param        file         formData  file    true   "File .xlsx"
// @Param        uploaded_by  formData  string  false  "Pengunggah"
// @Success      202  {object}  service.UploadResult
// @Failure      422  {object}  service.UploadResult
// @Router       /finance/supplier-invoices/upload [post]
func (c *FinanceController) UploadSupplierInvoices(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, maxUploadBytes+1<<20)
	fh, err := ctx.FormFile("file")
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "field 'file' must contain an Excel .xlsx file"})
		return
	}
	if !strings.EqualFold(path.Ext(fh.Filename), ".xlsx") {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "file must be Excel .xlsx (.xls and .csv are not accepted)"})
		return
	}
	if fh.Size > maxUploadBytes {
		ctx.JSON(http.StatusRequestEntityTooLarge, ErrorResponse{Error: "file size limit is 10 MB"})
		return
	}
	f, err := fh.Open()
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUploadBytes))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	// Query uploaded_by (diisi Panel dari sesi login) diutamakan di atas field form.
	uploadedBy := ctx.Query("uploaded_by")
	if uploadedBy == "" {
		uploadedBy = ctx.PostForm("uploaded_by")
	}
	res, err := c.Svc.UploadSupplierInvoices(ctx.Request.Context(), fh.Filename, uploadedBy, data)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	if res.Batch.Status == "REJECTED" {
		ctx.JSON(http.StatusUnprocessableEntity, res)
		return
	}
	ctx.JSON(http.StatusAccepted, res)
}

// SupplierInvoiceTemplate godoc
// @Summary      [RICEF 7] Unduh template upload reimbursement & business trip (.xlsx)
// @Tags         Finance - Supplier Invoice
// @Produce      application/vnd.openxmlformats-officedocument.spreadsheetml.sheet
// @Success      200  {file}  file
// @Router       /finance/supplier-invoices/template [get]
func (c *FinanceController) SupplierInvoiceTemplate(ctx *gin.Context) {
	data, err := service.SupplierInvoiceTemplateXLSX(time.Now())
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	ctx.Header("Content-Disposition", `attachment; filename="template_reimbursement.xlsx"`)
	ctx.Data(http.StatusOK, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", data)
}

// PreviewExchangeRateBatch godoc
// @Summary      [RICEF 6] Preview format OData v4 Batch JSON Kurs KMK
// @Tags         Finance - Exchange Rate
// @Produce      json
// @Param        kmk_number  query     string  false  "Nomor KMK (kosong = terbaru)"
// @Success      200         {object}  map[string]interface{}
// @Router       /finance/exchange-rates/batch-preview [get]
func (c *FinanceController) PreviewExchangeRateBatch(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	kmk := ctx.Query("kmk_number")
	kmkNo, batch, codes, err := c.Svc.PreviewExchangeRateBatch(ctx.Request.Context(), kmk)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"status":              "success",
		"kmk_number":          kmkNo,
		"total_requests":      len(batch.Requests),
		"filtered_currencies": codes,
		"batch":               batch,
	})
}

// ListAllowedCurrencies menampilkan daftar mata uang whitelist KMK ke SAP beserta quotation & scale divisor.
func (c *FinanceController) ListAllowedCurrencies(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	items, err := c.Svc.PGRepo.ListAllowedCurrencies(ctx.Request.Context())
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items})
}

type saveAllowedCurrencyRequest struct {
	CurrencyCode string  `json:"currency_code"`
	CurrencyName string  `json:"currency_name"`
	Quotation    string  `json:"quotation"`
	ScaleDivisor float64 `json:"scale_divisor"`
	IsActive     *bool   `json:"is_active"`
}

// SaveAllowedCurrency menambah atau memperbarui aturan mata uang KMK yang boleh dikirim ke SAP.
func (c *FinanceController) SaveAllowedCurrency(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req saveAllowedCurrencyRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	code := model.NormalizeExchangeRateCurrencyCode(req.CurrencyCode)
	if code == "" {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "currency_code is required"})
		return
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	if req.ScaleDivisor <= 0 {
		req.ScaleDivisor = 1
	}
	saved, err := c.Svc.PGRepo.UpsertAllowedCurrency(ctx.Request.Context(), model.AllowedExchangeRateCurrency{
		CurrencyCode: code,
		CurrencyName: req.CurrencyName,
		Quotation:    req.Quotation,
		ScaleDivisor: req.ScaleDivisor,
		IsActive:     active,
	})
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": saved})
}

// DeleteAllowedCurrency menghapus mata uang dari whitelist KMK ke SAP.
func (c *FinanceController) DeleteAllowedCurrency(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	code := ctx.Param("code")
	if err := c.Svc.PGRepo.DeleteAllowedCurrency(ctx.Request.Context(), code); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Currency removed"})
}

// ListSupplierInvoices godoc
// @Summary      [RICEF 7] Monitoring supplier invoice hasil upload
// @Tags         Finance - Supplier Invoice
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/supplier-invoices [get]
func (c *FinanceController) ListSupplierInvoices(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	batchID := int64(queryInt(ctx, "batch_id", 0))
	items, err := c.Svc.ListSupplierInvoices(ctx.Request.Context(), batchID, queryInt(ctx, "limit", 200))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	batches, _ := c.Svc.PGRepo.ListUploadBatches(ctx.Request.Context(), 20)
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items, "batches": batches})
}

// DeleteUploadBatch godoc
// @Summary      [RICEF 7] Hapus riwayat upload batch berserta data transaksi terkait
// @Tags         Finance - Supplier Invoice
// @Produce      json
// @Param        id   path      int  true  "Batch ID"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/supplier-invoices/batches/{id} [delete]
func (c *FinanceController) DeleteUploadBatch(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := strconv.ParseInt(ctx.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "invalid batch id"})
		return
	}
	if err := c.Svc.PGRepo.DeleteUploadBatch(ctx.Request.Context(), id); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Upload and its data deleted"})
}

// EnqueueSupplierInvoice godoc
// @Summary      [RICEF 7] Masukkan satu baris invoice reimbursement ke antrean tracking
// @Tags         Finance - Supplier Invoice
// @Produce      json
// @Param        id   path      int  true  "Reimbursement Request ID"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/supplier-invoices/{id}/enqueue [post]
func (c *FinanceController) EnqueueSupplierInvoice(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := strconv.ParseInt(ctx.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "invalid invoice id"})
		return
	}
	if err := c.Svc.EnqueueSupplierInvoice(ctx.Request.Context(), id); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Supplier invoice queued"})
}

// UpdateSupplierInvoice godoc
// @Summary      [RICEF 7] Edit data invoice reimbursement & opsional langsung retry ke SAP
// @Tags         Finance - Supplier Invoice
// @Accept       json
// @Produce      json
// @Param        id   path      int                               true  "Reimbursement Request ID"
// @Param        body body      service.UpdateSupplierInvoiceInput true "Perubahan data invoice"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/supplier-invoices/{id} [put]
func (c *FinanceController) UpdateSupplierInvoice(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := strconv.ParseInt(ctx.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "invalid invoice id"})
		return
	}
	var req service.UpdateSupplierInvoiceInput
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	sapDocNo, err := c.Svc.UpdateSupplierInvoice(ctx.Request.Context(), id, req)
	if err != nil {
		if req.RetryNow && !errors.Is(err, repository.ErrNotFound) && !errors.Is(err, repository.ErrAlreadyPosted) {
			var vErr *service.ValidationError
			if !errors.As(err, &vErr) {
				ctx.JSON(http.StatusUnprocessableEntity, gin.H{
					"status":  "error",
					"message": err.Error(),
				})
				return
			}
		}
		respondFinanceError(ctx, err)
		return
	}
	msg := "Supplier invoice updated and queued again"
	if req.RetryNow {
		msg = "Supplier invoice updated and posted to SAP"
		if sapDocNo != "" {
			msg += fmt.Sprintf(" (document %s)", sapDocNo)
		}
	}
	ctx.JSON(http.StatusOK, gin.H{
		"status":          "success",
		"message":         msg,
		"sap_document_no": sapDocNo,
	})
}

// DeleteSupplierInvoice godoc
// @Summary      [RICEF 7] Hapus satu baris invoice reimbursement berserta antrean trackingnya
// @Tags         Finance - Supplier Invoice
// @Produce      json
// @Param        id   path      int  true  "Reimbursement Request ID"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/supplier-invoices/{id} [delete]
func (c *FinanceController) DeleteSupplierInvoice(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := strconv.ParseInt(ctx.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "invalid invoice id"})
		return
	}
	if err := c.Svc.DeleteSupplierInvoice(ctx.Request.Context(), id); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Supplier invoice deleted"})
}

// RetrySupplierInvoice godoc
// @Summary      [RICEF 7] Kirim ulang (retry) invoice reimbursement ke SAP secara langsung
// @Tags         Finance - Supplier Invoice
// @Produce      json
// @Param        id   path      int  true  "Reimbursement Request ID"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/supplier-invoices/{id}/retry [post]
func (c *FinanceController) RetrySupplierInvoice(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := strconv.ParseInt(ctx.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "invalid invoice id"})
		return
	}
	sapDocNo, err := c.Svc.RetrySupplierInvoice(ctx.Request.Context(), id)
	if err != nil {
		ctx.JSON(http.StatusUnprocessableEntity, gin.H{
			"status":  "error",
			"message": err.Error(),
		})
		return
	}
	msg := "Supplier invoice posted to SAP"
	if sapDocNo != "" {
		msg += fmt.Sprintf(" (document %s)", sapDocNo)
	}
	ctx.JSON(http.StatusOK, gin.H{
		"status":          "success",
		"message":         msg,
		"sap_document_no": sapDocNo,
	})
}

// ListMasterOffsettingAccounts godoc
// @Summary      [RICEF 8] Master data offsetting account untuk lookup
// @Tags         Finance - Asset
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/assets/offsetting-accounts [get]
func (c *FinanceController) ListMasterOffsettingAccounts(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	items, err := c.Svc.PGRepo.ListMasterOffsettingAccounts(ctx.Request.Context())
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items})
}

// CreateMasterOffsettingAccount godoc
// @Summary      [RICEF 8] Tambah / update master data offsetting account
// @Tags         Finance - Asset
// @Accept       json
// @Produce      json
// @Router       /finance/assets/offsetting-accounts [post]
func (c *FinanceController) CreateMasterOffsettingAccount(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req model.MasterOffsettingAccount
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "invalid payload: " + err.Error()})
		return
	}
	if err := c.Svc.PGRepo.CreateMasterOffsettingAccount(ctx.Request.Context(), req); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "offsetting account saved"})
}

// UpdateMasterOffsettingAccount godoc
// @Summary      [RICEF 8] Edit master data offsetting account
// @Tags         Finance - Asset
// @Accept       json
// @Produce      json
// @Router       /finance/assets/offsetting-accounts/{account_no} [put]
func (c *FinanceController) UpdateMasterOffsettingAccount(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	oldAcctNo := ctx.Param("account_no")
	var req model.MasterOffsettingAccount
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "invalid payload: " + err.Error()})
		return
	}
	if err := c.Svc.PGRepo.UpdateMasterOffsettingAccount(ctx.Request.Context(), oldAcctNo, req); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "offsetting account updated"})
}

// DeleteMasterOffsettingAccount godoc
// @Summary      [RICEF 8] Hapus master data offsetting account
// @Tags         Finance - Asset
// @Produce      json
// @Router       /finance/assets/offsetting-accounts/{account_no} [delete]
func (c *FinanceController) DeleteMasterOffsettingAccount(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	acctNo := ctx.Param("account_no")
	if err := c.Svc.PGRepo.DeleteMasterOffsettingAccount(ctx.Request.Context(), acctNo); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "offsetting account deleted"})
}

// ListReimbursementMappings godoc
// @Summary      [RICEF 7] Mapping kebijakan reimbursement -> GL & budget code
// @Tags         Finance - Supplier Invoice
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/reimbursement-mappings [get]
func (c *FinanceController) ListReimbursementMappings(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	items, err := c.Svc.PGRepo.ListReimbursementMappings(ctx.Request.Context())
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items})
}

// ListValuationClassGLMappings godoc
// @Summary      [DJ-MM-ENH-ZME003] Daftar mapping Valuation Class -> Akun GL & Cost Center
// @Tags         Finance - Journal
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/valuation-class-mappings [get]
func (c *FinanceController) ListValuationClassGLMappings(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	items, err := c.Svc.PGRepo.GetAllValuationClassGLMappings(ctx.Request.Context())
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items})
}

// SaveValuationClassGLMapping godoc
// @Summary      [DJ-MM-ENH-ZME003] Simpan mapping Valuation Class -> Akun GL & Cost Center
// @Tags         Finance - Journal
// @Accept       json
// @Produce      json
// @Param        payload  body  model.ValuationClassGLMapping  true  "Mapping Valuation Class"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/valuation-class-mappings [post]
func (c *FinanceController) SaveValuationClassGLMapping(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var m model.ValuationClassGLMapping
	if err := ctx.ShouldBindJSON(&m); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if err := c.Svc.PGRepo.UpsertValuationClassGLMapping(ctx.Request.Context(), m); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Valuation class mapping saved"})
}

// SaveReimbursementMapping godoc
// @Summary      [RICEF 7] Simpan mapping kebijakan reimbursement
// @Description  Insert / update berdasarkan nama kebijakan + CIP flag
// @Tags         Finance - Supplier Invoice
// @Accept       json
// @Produce      json
// @Param        payload  body  model.ReimbursementGLMapping  true  "Mapping"
// @Success      200  {object}  map[string]interface{}
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/reimbursement-mappings [post]
func (c *FinanceController) SaveReimbursementMapping(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	m := model.ReimbursementGLMapping{IsActive: true}
	if err := ctx.ShouldBindJSON(&m); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	flag, ok := model.NormalizeCIPFlag(m.CIPFlag)
	m.PolicyName, m.GLAccount, m.BudgetCode = strings.TrimSpace(m.PolicyName), strings.TrimSpace(m.GLAccount), strings.TrimSpace(m.BudgetCode)
	if !ok || m.PolicyName == "" || m.GLAccount == "" || m.BudgetCode == "" {
		respondFinanceError(ctx, &service.ValidationError{Messages: []string{"policy_name, cip_flag (CIP / Non CIP), gl_account and budget_code are required"}})
		return
	}
	m.CIPFlag = flag
	if err := c.Svc.PGRepo.SaveReimbursementMapping(ctx.Request.Context(), m); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success"})
}

// UpdateReimbursementMapping godoc
// @Summary      [RICEF 7] Edit mapping kebijakan reimbursement berdasarkan ID
// @Tags         Finance - Supplier Invoice
// @Accept       json
// @Produce      json
// @Param        id       path  int                           true  "ID mapping"
// @Param        payload  body  model.ReimbursementGLMapping  true  "Mapping"
// @Success      200      {object}  map[string]interface{}
// @Router       /finance/reimbursement-mappings/{id} [put]
func (c *FinanceController) UpdateReimbursementMapping(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := strconv.Atoi(ctx.Param("id"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid id"})
		return
	}
	m := model.ReimbursementGLMapping{IsActive: true}
	if err := ctx.ShouldBindJSON(&m); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	flag, ok := model.NormalizeCIPFlag(m.CIPFlag)
	m.PolicyName, m.GLAccount, m.BudgetCode = strings.TrimSpace(m.PolicyName), strings.TrimSpace(m.GLAccount), strings.TrimSpace(m.BudgetCode)
	if !ok || m.PolicyName == "" || m.GLAccount == "" || m.BudgetCode == "" {
		respondFinanceError(ctx, &service.ValidationError{Messages: []string{"policy_name, cip_flag (CIP / Non CIP), gl_account and budget_code are required"}})
		return
	}
	m.CIPFlag = flag
	if err := c.Svc.PGRepo.UpdateReimbursementMapping(ctx.Request.Context(), id, m); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "mapping updated"})
}

// DeleteReimbursementMapping godoc
// @Summary      [RICEF 7] Hapus mapping kebijakan reimbursement
// @Tags         Finance - Supplier Invoice
// @Param        id  path  int  true  "ID mapping"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/reimbursement-mappings/{id} [delete]
func (c *FinanceController) DeleteReimbursementMapping(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := strconv.Atoi(ctx.Param("id"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid id"})
		return
	}
	if err := c.Svc.PGRepo.DeleteReimbursementMapping(ctx.Request.Context(), id); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success"})
}

// ListEmployeeVendors godoc
// @Summary      [RICEF 7] Daftar vendor karyawan (CIP / Non CIP)
// @Tags         Finance - Supplier Invoice
// @Produce      json
// @Param        q  query  string  false  "Cari kode / deskripsi"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/employee-vendors [get]
func (c *FinanceController) ListEmployeeVendors(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	items, err := c.Svc.PGRepo.ListEmployeeVendors(ctx.Request.Context(), ctx.Query("q"), queryInt(ctx, "limit", 1000))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items})
}

// SaveEmployeeVendor godoc
// @Summary      [RICEF 7] Simpan satu vendor karyawan
// @Tags         Finance - Supplier Invoice
// @Accept       json
// @Produce      json
// @Param        payload  body  model.EmployeeVendorMapping  true  "Vendor karyawan"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/employee-vendors [post]
func (c *FinanceController) SaveEmployeeVendor(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	m := model.EmployeeVendorMapping{IsActive: true}
	if err := ctx.ShouldBindJSON(&m); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	flag, ok := model.NormalizeCIPFlag(m.CIPFlag)
	m.VendorCode = strings.TrimSpace(m.VendorCode)
	if !ok || m.VendorCode == "" {
		respondFinanceError(ctx, &service.ValidationError{Messages: []string{"vendor_code and cip_flag (CIP / Non CIP) are required"}})
		return
	}
	m.CIPFlag = flag
	if _, err := c.Svc.PGRepo.UpsertEmployeeVendors(ctx.Request.Context(), []model.EmployeeVendorMapping{m}); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success"})
}

// ImportEmployeeVendors godoc
// @Summary      [RICEF 7] Import vendor karyawan dari .xlsx / .csv
// @Description  Kolom: Vendor Code, CIP atau "Comment (CIP/Non CIP)", opsional Description. Satu baris salah = tidak ada yang disimpan.
// @Tags         Finance - Supplier Invoice
// @Accept       multipart/form-data
// @Produce      json
// @Param        file  formData  file  true  "File .xlsx / .csv"
// @Success      200  {object}  map[string]interface{}
// @Failure      422  {object}  map[string]interface{}
// @Router       /finance/employee-vendors/import [post]
func (c *FinanceController) ImportEmployeeVendors(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, maxUploadBytes+1<<20)
	fh, err := ctx.FormFile("file")
	if err != nil || fh.Size > maxUploadBytes {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "field 'file' must contain an .xlsx or .csv file (max 10 MB)"})
		return
	}
	f, err := fh.Open()
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUploadBytes))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	n, rowErrs, err := c.Svc.ImportEmployeeVendors(ctx.Request.Context(), fh.Filename, data)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	if len(rowErrs) > 0 {
		ctx.JSON(http.StatusUnprocessableEntity, gin.H{"status": "rejected", "errors": rowErrs})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "imported": n})
}

// DeleteEmployeeVendor godoc
// @Summary      [RICEF 7] Hapus vendor karyawan
// @Tags         Finance - Supplier Invoice
// @Param        code  path  string  true  "Vendor code"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/employee-vendors/{code} [delete]
func (c *FinanceController) DeleteEmployeeVendor(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	if err := c.Svc.PGRepo.DeleteEmployeeVendor(ctx.Request.Context(), ctx.Param("code")); err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success"})
}

// SyncVendorMaster godoc
// @Summary      [Outbound Vendor] Tarik data master vendor dari SAP API_BUSINESS_PARTNER sekarang
// @Tags         Finance - Supplier Invoice
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/vendor-master/sync-sap [post]
func (c *FinanceController) SyncVendorMaster(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	res := c.Svc.SyncVendorMasterFromSAP(ctx.Request.Context())
	if res.Error != "" {
		ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": res.Error, "data": res})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": fmt.Sprintf("Synced %d vendor(s) from SAP (%d new or updated)", res.Fetched, res.Upserted),
		"data":    res,
	})
}

// ===================== SAP -> Maximo (dbo.mxinvoice) =====================

type maximoExportRequest struct {
	DryRun     bool     `json:"dry_run" example:"true"`
	Limit      int      `json:"limit" example:"50"`
	Types      []string `json:"types" example:"INVOICE,JOURNAL"`
	DocKeys    []string `json:"doc_keys,omitempty"`
	DocNumbers []string `json:"doc_numbers,omitempty"`
	Replace    bool     `json:"replace,omitempty"`
}

// ExportToMaximo godoc
// @Summary      Tulis invoice & jurnal SAP ke Maximo (dbo.mxinvoice)
// @Description  dry_run=true hanya menampilkan baris yang akan ditulis. Tanpa dry_run, setiap baris ditulis ke dbo.mxinvoice. Bila replace=true, data lama dokumen tersebut di Maximo di-replace.
// @Tags         Finance - SAP to Maximo
// @Accept       json
// @Produce      json
// @Param        payload  body  maximoExportRequest  true  "Opsi"
// @Success      200  {object}  service.MaximoExportResult
// @Router       /finance/maximo/export [post]
func (c *FinanceController) ExportToMaximo(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req maximoExportRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	res, err := c.Svc.ExportToMaximo(ctx.Request.Context(), service.MaximoExportOptions{
		DryRun:     req.DryRun,
		Limit:      req.Limit,
		Types:      req.Types,
		DocKeys:    req.DocKeys,
		DocNumbers: req.DocNumbers,
		Replace:    req.Replace,
	})
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	status := http.StatusOK
	if res.Failed > 0 {
		status = http.StatusMultiStatus
	}
	ctx.JSON(status, res)
}

// ListMaximoExports godoc
// @Summary      Riwayat tulis ke Maximo
// @Tags         Finance - SAP to Maximo
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/maximo/exports [get]
func (c *FinanceController) ListMaximoExports(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	items, err := c.Svc.PGRepo.ListMaximoExports(ctx.Request.Context(), queryInt(ctx, "limit", 200))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items, "writer_configured": c.Svc.MaximoWriter != nil})
}

// ===================== RICEF 8 =====================

// ListAssetAcquisitions godoc
// @Summary      [RICEF 8] Daftar parking jurnal aset
// @Tags         Finance - Asset
// @Produce      json
// @Param        status  query  string  false  "PARKED / APPROVED / POSTED / FAILED / REJECTED"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/assets/acquisitions [get]
func (c *FinanceController) ListAssetAcquisitions(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	items, err := c.Svc.PGRepo.ListAssetAcquisitions(ctx.Request.Context(), ctx.Query("status"), queryInt(ctx, "limit", 200))
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items})
}

// ExportAssetAcquisitions mengekspor tabel parking aset beserta Document Number & Reference ke file Excel (.xlsx).
func (c *FinanceController) ExportAssetAcquisitions(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	data, filename, err := c.Svc.ExportAssetAcquisitionsExcel(ctx.Request.Context())
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	ctx.Data(http.StatusOK, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", data)
}

// FixedAssetMasterTemplate menghasilkan file .xlsx template Asset Master Data (RICEF 9).
func (c *FinanceController) FixedAssetMasterTemplate(ctx *gin.Context) {
	data, err := service.FixedAssetMasterTemplateXLSX()
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.Header("Content-Disposition", `attachment; filename="Template_Asset_Master_Data_RICEF9.xlsx"`)
	ctx.Data(http.StatusOK, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", data)
}

// UploadFixedAssetMasters membaca Excel Asset Master Data (RICEF 9) lalu POST CreateMasterFixedAsset ke SAP.
func (c *FinanceController) UploadFixedAssetMasters(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, maxUploadBytes+1<<20)
	fh, err := ctx.FormFile("file")
	if err != nil || fh.Size > maxUploadBytes {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "field 'file' must contain an .xlsx or .csv file (max 10 MB)"})
		return
	}
	f, err := fh.Open()
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUploadBytes))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	res, err := c.Svc.UploadAndPostFixedAssetMasters(ctx.Request.Context(), fh.Filename, data)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	if len(res.Errors) > 0 {
		ctx.JSON(http.StatusUnprocessableEntity, gin.H{"status": "rejected", "errors": res.Errors, "data": res})
		return
	}
	status := http.StatusOK
	if res.Failed > 0 && res.Created == 0 {
		status = http.StatusBadGateway
	} else if res.Failed > 0 {
		status = http.StatusMultiStatus
	}
	ctx.JSON(status, gin.H{"status": "success", "data": res})
}

// AssetAcquisitionTemplate menghasilkan file .xlsx template parking RICEF 8.
func (c *FinanceController) AssetAcquisitionTemplate(ctx *gin.Context) {
	data, err := service.AssetAcquisitionTemplateXLSX()
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.Header("Content-Disposition", `attachment; filename="Template_Parking_Asset_RICEF8.xlsx"`)
	ctx.Data(http.StatusOK, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", data)
}

// UploadAssetAcquisitions membaca Excel parking RICEF 8 dan menyimpan seluruh baris berstatus PARKED.
func (c *FinanceController) UploadAssetAcquisitions(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, maxUploadBytes+1<<20)
	fh, err := ctx.FormFile("file")
	if err != nil || fh.Size > maxUploadBytes {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "field 'file' must contain an .xlsx or .csv file (max 10 MB)"})
		return
	}
	f, err := fh.Open()
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUploadBytes))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	by := strings.TrimSpace(ctx.Query("uploaded_by"))
	if by == "" {
		by = strings.TrimSpace(ctx.PostForm("uploaded_by"))
	}
	res, err := c.Svc.UploadAssetAcquisitions(ctx.Request.Context(), fh.Filename, by, data)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	if len(res.Errors) > 0 {
		ctx.JSON(http.StatusUnprocessableEntity, gin.H{"status": "rejected", "errors": res.Errors, "data": res})
		return
	}
	ctx.JSON(http.StatusCreated, gin.H{"status": "success", "data": res})
}

// GetAssetAcquisition godoc
// @Summary      [RICEF 8] Detail parking jurnal aset
// @Tags         Finance - Asset
// @Produce      json
// @Param        id  path  string  true  "ID parking"
// @Success      200  {object}  model.AssetAcquisition
// @Router       /finance/assets/acquisitions/{id} [get]
func (c *FinanceController) GetAssetAcquisition(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := uuid.Parse(ctx.Param("id"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid id"})
		return
	}
	a, err := c.Svc.PGRepo.GetAssetAcquisition(ctx.Request.Context(), id)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, a)
}

// ParkAssetAcquisition godoc
// @Summary      [RICEF 8] Parking jurnal pengakuan aset
// @Tags         Finance - Asset
// @Accept       json
// @Produce      json
// @Param        payload  body  model.AssetAcquisitionRequest  true  "Parking aset"
// @Success      201  {object}  model.AssetAcquisition
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/assets/acquisitions [post]
func (c *FinanceController) ParkAssetAcquisition(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	var req model.AssetAcquisitionRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	a, err := c.Svc.ParkAssetAcquisition(ctx.Request.Context(), req)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, a)
}

// ApproveAssetAcquisition godoc
// @Summary      [RICEF 8] Approve parking aset dan antre posting ke SAP
// @Description  Approver wajib berbeda dari pembuat parking (maker-checker)
// @Tags         Finance - Asset
// @Accept       json
// @Produce      json
// @Param        id       path  string                 true  "ID parking"
// @Param        payload  body  model.ApprovalRequest  true  "Approver"
// @Success      200  {object}  model.AssetAcquisition
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/assets/acquisitions/{id}/approve [post]
func (c *FinanceController) ApproveAssetAcquisition(ctx *gin.Context) {
	c.assetTransition(ctx, "approve")
}

// EditAssetAcquisitionRequest adalah data parking aset yang diubah; edited_by diisi Panel dengan user sesi.
type EditAssetAcquisitionRequest struct {
	model.AssetAcquisitionRequest
	By string `json:"by" example:"finance02"`
}

// EditAssetAcquisition godoc
// @Summary      [RICEF 8] Edit parking aset (PARKED/FAILED); Print Form wajib dicetak ulang sebelum Approve
// @Tags         Finance - Asset
// @Accept       json
// @Produce      json
// @Param        id       path  string                       true  "ID parking"
// @Param        payload  body  EditAssetAcquisitionRequest  true  "Data parking baru dan pengubah (by)"
// @Success      200  {object}  model.AssetAcquisition
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/assets/acquisitions/{id} [put]
func (c *FinanceController) EditAssetAcquisition(ctx *gin.Context) {
	if !c.ready(ctx) {
		return
	}
	id, err := uuid.Parse(ctx.Param("id"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid id"})
		return
	}
	var req EditAssetAcquisitionRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	a, err := c.Svc.EditAssetAcquisition(ctx.Request.Context(), id, req.AssetAcquisitionRequest, req.By)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, a)
}

// PrintAssetAcquisition godoc
// @Summary      [RICEF 8/11] Catat Print Form parking aset (syarat Approve/Reject)
// @Tags         Finance - Asset
// @Accept       json
// @Produce      json
// @Param        id       path  string                 true  "ID parking"
// @Param        payload  body  model.ApprovalRequest  true  "Pencetak (by)"
// @Success      200  {object}  model.AssetAcquisition
// @Router       /finance/assets/acquisitions/{id}/print [post]
func (c *FinanceController) PrintAssetAcquisition(ctx *gin.Context) {
	c.assetTransition(ctx, "print")
}

// RejectAssetAcquisition godoc
// @Summary      [RICEF 8] Tolak parking aset
// @Tags         Finance - Asset
// @Accept       json
// @Produce      json
// @Param        id       path  string                 true  "ID parking"
// @Param        payload  body  model.ApprovalRequest  true  "Penolak dan alasan"
// @Success      200  {object}  model.AssetAcquisition
// @Failure      422  {object}  ValidationErrorResponse
// @Router       /finance/assets/acquisitions/{id}/reject [post]
func (c *FinanceController) RejectAssetAcquisition(ctx *gin.Context) {
	c.assetTransition(ctx, "reject")
}

func (c *FinanceController) assetTransition(ctx *gin.Context, mode string) {
	if !c.ready(ctx) {
		return
	}
	id, err := uuid.Parse(ctx.Param("id"))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid id"})
		return
	}
	var req model.ApprovalRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	var a *model.AssetAcquisition
	if mode == "print" {
		a, err = c.Svc.PrintAssetAcquisition(ctx.Request.Context(), id, req.By)
	} else if mode == "approve" {
		a, err = c.Svc.ApproveAssetAcquisition(ctx.Request.Context(), id, req.By)
	} else {
		a, err = c.Svc.RejectAssetAcquisition(ctx.Request.Context(), id, req.By, req.Reason)
	}
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, a)
}

// ===================== Scheduler per modul =====================

type moduleScheduleRequest struct {
	Mode            string `json:"mode" example:"AUTO"`                        // AUTO / MANUAL / REALTIME
	IntervalMinutes int    `json:"interval_minutes,omitempty" example:"60"`    // legacy interval (menit)
	ScheduleType    string `json:"schedule_type,omitempty" example:"INTERVAL"` // INTERVAL / DAILY / WEEKLY / MONTHLY / CRON
	IntervalValue   int    `json:"interval_value,omitempty" example:"30"`      // angka interval (dipakai saat INTERVAL)
	IntervalUnit    string `json:"interval_unit,omitempty" example:"SECONDS"`  // SECONDS / MINUTES / HOURS / DAYS / WEEKS / MONTHS
	RunTime         string `json:"run_time,omitempty" example:"08:00:00"`      // HH:MM atau HH:MM:SS (DAILY/WEEKLY/MONTHLY)
	WeeklyDays      string `json:"weekly_days,omitempty" example:"1,3,5"`      // 0=Sun..6=Sat
	MonthlyDays     string `json:"monthly_days,omitempty" example:"1,15,L"`    // 1..31 atau L
	CronExpr        string `json:"cron_expr,omitempty" example:"*/15 * * * * *"`
	BatchLimit      int    `json:"batch_limit,omitempty" example:"5"` // khusus modul ber-batch (mis. MAXIMO_PULL); 0 = tidak diubah
	UpdatedBy       string `json:"updated_by" example:"admin"`
}

func (c *FinanceController) schedulerReady(ctx *gin.Context) bool {
	if c.Scheduler == nil || c.Svc == nil || c.Svc.PGRepo == nil || c.Svc.PGRepo.Pool == nil {
		ctx.JSON(http.StatusServiceUnavailable, ErrorResponse{Error: "module scheduler is not ready (PostgreSQL not connected)"})
		return false
	}
	return true
}

// ListModuleSchedules godoc
// @Summary      Daftar modul integrasi + mode (otomatis/manual), interval & status terakhir
// @Tags         Scheduler
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/scheduler/modules [get]
func (c *FinanceController) ListModuleSchedules(ctx *gin.Context) {
	if !c.schedulerReady(ctx) {
		return
	}
	list, err := c.Scheduler.List(ctx.Request.Context())
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": list, "server_time": time.Now()})
}

// UpdateModuleSchedule godoc
// @Summary      Ubah mode (AUTO/MANUAL/REALTIME) & jadwal dinamis satu modul integrasi
// @Tags         Scheduler
// @Accept       json
// @Produce      json
// @Param        code  path  string                 true  "Kode modul, mis. PUSH_PO, GL_PULL"
// @Param        body  body  moduleScheduleRequest  true  "Pengaturan"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/scheduler/modules/{code} [put]
func (c *FinanceController) UpdateModuleSchedule(ctx *gin.Context) {
	if !c.schedulerReady(ctx) {
		return
	}
	var req moduleScheduleRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid JSON body"})
		return
	}
	m, err := c.Scheduler.UpdateSchedule(ctx.Request.Context(), ctx.Param("code"), service.UpdateScheduleRequest{
		Mode:            req.Mode,
		IntervalMinutes: req.IntervalMinutes,
		ScheduleType:    req.ScheduleType,
		IntervalValue:   req.IntervalValue,
		IntervalUnit:    req.IntervalUnit,
		RunTime:         req.RunTime,
		WeeklyDays:      req.WeeklyDays,
		MonthlyDays:     req.MonthlyDays,
		CronExpr:        req.CronExpr,
		BatchLimit:      req.BatchLimit,
		UpdatedBy:       req.UpdatedBy,
	})
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": c.Scheduler.ModuleName(m.Code) + " saved", "data": m})
}

func parseRunModuleTransIDs(raw json.RawMessage, list []int64) ([]int64, error) {
	if len(list) > 0 {
		out := make([]int64, 0, len(list))
		seen := make(map[int64]bool, len(list))
		for _, id := range list {
			if id <= 0 {
				return nil, &service.ValidationError{Messages: []string{fmt.Sprintf("transid tidak valid: %d (harus > 0)", id)}}
			}
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		return out, nil
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var asStr string
	if err := json.Unmarshal(raw, &asStr); err == nil {
		return service.ParseTransIDsInput(asStr)
	}
	var asNum int64
	if err := json.Unmarshal(raw, &asNum); err == nil {
		if asNum <= 0 {
			return nil, &service.ValidationError{Messages: []string{fmt.Sprintf("transid tidak valid: %d (harus > 0)", asNum)}}
		}
		return []int64{asNum}, nil
	}
	var asArr []int64
	if err := json.Unmarshal(raw, &asArr); err == nil {
		return parseRunModuleTransIDs(nil, asArr)
	}
	return nil, &service.ValidationError{Messages: []string{"transid harus berupa angka atau teks pisah koma (contoh: 1021477 atau 1021477,1021478)"}}
}

// RunModuleNow godoc
// @Summary      Jalankan satu modul integrasi sekarang (manual), apa pun mode-nya
// @Tags         Scheduler
// @Produce      json
// @Param        code  path  string  true  "Kode modul"
// @Success      200  {object}  map[string]interface{}
// @Router       /finance/scheduler/modules/{code}/run [post]
func (c *FinanceController) RunModuleNow(ctx *gin.Context) {
	if !c.schedulerReady(ctx) {
		return
	}
	var body struct {
		UpdatedBy string          `json:"updated_by"`
		TransID   json.RawMessage `json:"transid"`
		TransIDs  []int64         `json:"transids"`
	}
	_ = ctx.ShouldBindJSON(&body)
	transIDs, err := parseRunModuleTransIDs(body.TransID, body.TransIDs)
	if err != nil {
		respondFinanceError(ctx, err)
		return
	}
	if len(transIDs) == 0 {
		if q := ctx.Query("transid"); q != "" {
			if transIDs, err = service.ParseTransIDsInput(q); err != nil {
				respondFinanceError(ctx, err)
				return
			}
		}
	}
	msg, err := c.Scheduler.RunNowWithOptions(ctx.Request.Context(), ctx.Param("code"), body.UpdatedBy, service.RunModuleOptions{
		TransIDs: transIDs,
	})
	if err != nil {
		var vErr *service.ValidationError
		if errors.As(err, &vErr) || errors.Is(err, repository.ErrNotFound) {
			respondFinanceError(ctx, err)
			return
		}
		ctx.JSON(http.StatusBadGateway, ErrorResponse{Error: err.Error()})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": msg})
}
